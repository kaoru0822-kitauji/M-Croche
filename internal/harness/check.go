package harness

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/sandbox"
	"github.com/Mila/Holmes/internal/store"
)

type Finding struct {
	ID           string `json:"id"`
	Category     string `json:"category"`
	Severity     string `json:"severity"`
	Lines        []int  `json:"line_refs"`
	Claim        string `json:"claim"`
	EvidenceType string `json:"evidence_type"`
	Evidence     string `json:"evidence"`
	Status       string `json:"status"`
	CheckID      string `json:"check_id,omitempty"`
}

func ValidCategory(category string) bool {
	switch category {
	case "math", "numeric", "citation", "data_split", "code_align", "novelty":
		return true
	}
	return false
}

type Trigger struct {
	Pattern string `json:"pattern"`
	Suffix  string `json:"suffix,omitempty"`
	Venue   string `json:"venue,omitempty"`
}

type Input struct {
	Lines       []string           `json:"paper_lines"`
	Attachments []paper.Attachment `json:"attachments"`
	CodeDir     string             `json:"code_dir"`
	Venue       string             `json:"venue"`
}
type Output struct {
	Triggered bool      `json:"triggered"`
	Findings  []Finding `json:"findings"`
	Error     string    `json:"error"`
}

type CheckManifest struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Status     string   `json:"status"`
	Trigger    Trigger  `json:"trigger"`
	Entrypoint []string `json:"entrypoint"`
	Timeout    int      `json:"timeout_sec"`
	Tests      Pack     `json:"tests"`
}

type Pack struct {
	Positive Input `json:"positive"`
	Hard     Input `json:"hard_negative"`
	Clean    Input `json:"clean_negative"`
}

type Check struct {
	CheckManifest `json:"manifest"`
	Files         map[string]string `json:"files"`
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func (c Check) Validate() error {
	if !idPattern.MatchString(c.ID) || !slices.Contains([]string{"deterministic_code", "llm_rule"}, c.Kind) || !slices.Contains([]string{"active", "demoted", "retired"}, c.Status) || c.Timeout < 1 || c.Timeout > 10 {
		return errors.New("invalid check metadata")
	}
	if c.Trigger == (Trigger{}) {
		return errors.New("missing trigger")
	}
	if _, err := regexp.Compile(c.Trigger.Pattern); err != nil {
		return errors.New("invalid trigger expression")
	}
	for name := range c.Files {
		if !fs.ValidPath(name) || filepath.Base(name) != name || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") || name == "manifest.json" {
			return errors.New("invalid plugin filename")
		}
	}
	if len(c.Entrypoint) == 0 {
		return errors.New("missing entrypoint")
	}
	// The program must be a bundled executable or a named interpreter
	// followed by a bundled script. No shell evaluation of model arguments.
	program := c.Entrypoint[0]
	if strings.HasPrefix(program, "./") {
		if strings.TrimSpace(c.Files[program[2:]]) == "" {
			return errors.New("missing executable")
		}
	} else if filepath.Base(program) != program || len(c.Entrypoint) < 2 || strings.TrimSpace(c.Files[c.Entrypoint[1]]) == "" {
		return errors.New("missing plugin script")
	}
	return nil
}

func ReadCheck(fsys fs.FS, dir string) (Check, error) {
	c := Check{Files: map[string]string{}}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return c, err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return c, errors.New("invalid plugin file")
		}
		b, err := fs.ReadFile(fsys, dir+"/"+entry.Name())
		if err != nil {
			return c, err
		}
		if entry.Name() == "manifest.json" {
			if err := json.Unmarshal(b, &c.CheckManifest); err != nil {
				return c, err
			}
		} else {
			c.Files[entry.Name()] = string(b)
		}
	}
	if c.ID != dir {
		return c, errors.New("plugin directory must match id")
	}
	return c, c.Validate()
}

func (c Check) publish(parent string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	dir := filepath.Join(parent, c.ID)
	if err := store.JSON(filepath.Join(dir, "manifest.json"), c.CheckManifest); err != nil {
		return err
	}
	for name, body := range c.Files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0500); err != nil {
			return err
		}
	}
	return nil
}

func (t Trigger) line(in Input) int {
	if t.Venue != "" && t.Venue != in.Venue {
		return 0
	}
	if t.Suffix != "" {
		found := false
		for _, a := range in.Attachments {
			if strings.HasSuffix(strings.ToLower(a.Name), strings.ToLower(t.Suffix)) {
				found = true
				break
			}
		}
		if !found {
			return 0
		}
	}
	re := regexp.MustCompile(t.Pattern)
	for i, s := range in.Lines {
		if re.MatchString(s) {
			return i + 1
		}
	}
	return 0
}

func (c Check) Run(ctx context.Context, in Input) (Output, error) {
	if c.Status != "active" || c.Kind != "deterministic_code" || c.Trigger.line(in) == 0 {
		return Output{}, nil
	}
	fail := Output{Triggered: true}
	data, err := json.Marshal(in)
	if err != nil {
		return fail, err
	}
	b, err := sandbox.Run(ctx, c.Entrypoint, c.Files, data, time.Duration(c.Timeout)*time.Second)
	if err != nil {
		return fail, err
	}
	var out Output
	if err := json.Unmarshal(b, &out); err != nil {
		return fail, errors.New("invalid plugin JSON")
	}
	if out.Error != "" {
		return fail, errors.New(out.Error)
	}
	if out.Findings == nil || (!out.Triggered && len(out.Findings) > 0) {
		return fail, errors.New("invalid plugin output")
	}
	for i := range out.Findings {
		f := &out.Findings[i]
		f.CheckID = c.ID
		f.EvidenceType = "check_plugin"
		if err := f.Validate(len(in.Lines)); err != nil {
			return fail, err
		}
	}
	return out, nil
}
func (f Finding) Validate(n int) error {
	if f.Claim == "" || f.Evidence == "" || f.EvidenceType == "" || len(f.Lines) == 0 ||
		!ValidCategory(f.Category) ||
		!slices.Contains([]string{"major", "minor"}, f.Severity) ||
		!slices.Contains([]string{"verified", "refuted", "unresolved"}, f.Status) {
		return errors.New("invalid finding")
	}
	for _, l := range f.Lines {
		if l < 1 || l > n {
			return errors.New("invalid manuscript anchor")
		}
	}
	return nil
}
