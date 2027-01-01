package harness

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/sandbox"
	"github.com/Mila/M-Croche/internal/store"
)

func ClaimType(t string) bool {
	switch t {
	case "theoretical_bound", "efficiency_claim", "ablation_claim", "empirical_sota", "prior_work_novelty", "data_protocol", "other":
		return true
	}
	return false
}

type Finding struct {
	Reviewer       string `json:"reviewer,omitempty"`
	Track          string `json:"track,omitempty"`
	Core           int    `json:"claim_id,omitempty"`
	Counterexample bool   `json:"counterexample,omitempty"`
	Question       string `json:"question,omitempty"`
	ID             string `json:"id"`
	Category       string `json:"category"`
	Severity       string `json:"severity"`
	Impact         string `json:"impact,omitempty"`
	Lines          []int  `json:"line_refs"`
	Claim          string `json:"claim"`
	EvidenceType   string `json:"evidence_type"`
	Evidence       string `json:"evidence"`
	Status         string `json:"status"`
	CheckID        string `json:"check_id,omitempty"`
}

// ImpactRank orders the optional impact tiers and returns -1 for invalid values.
func ImpactRank(impact string) int {
	return slices.Index([]string{"", "localized_fixable", "substantive", "fatal"}, impact)
}

func ValidCategory(category string) bool {
	switch category {
	case "math", "numeric", "citation", "data_split", "code_align", "novelty", "methodology", "assumption", "experimental_design":
		return true
	}
	return false
}

type Trigger struct {
	ClaimTypes []string `json:"claim_types,omitempty"`
	MinLines   int      `json:"min_attachment_lines,omitempty"`
	Pattern    string   `json:"pattern"`
	Suffix     string   `json:"suffix,omitempty"`
	Venue      string   `json:"venue,omitempty"`
}

type Input struct {
	ClaimTypes   []string          `json:"claim_types,omitempty"`
	Bibliography []paper.Reference `json:"bibliography,omitempty"`

	References  []graph.Node       `json:"references,omitempty"`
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
	Purpose       string   `json:"purpose,omitempty"`
	Diagnosis     string   `json:"diagnosis,omitempty"`
	Applies       string   `json:"applies,omitempty"`
	Withhold      string   `json:"withhold,omitempty"`
	Exception     string   `json:"exception,omitempty"`
	Slot          string   `json:"slot,omitempty"`
	TargetRoles   []string `json:"target_roles,omitempty"`
	Replaces      []string `json:"replaces,omitempty"`
	RequiredLines int      `json:"required_attachment_lines,omitempty"`
	Instruction   string   `json:"instruction,omitempty"`
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	Status        string   `json:"status"`
	Trigger       Trigger  `json:"trigger"`
	Entrypoint    []string `json:"entrypoint"`
	Timeout       int      `json:"timeout_sec"`
	Tests         Pack     `json:"tests"`
}

type Pack struct {
	Positive Input `json:"positive"`
	Hard     Input `json:"hard_negative"`
	Clean    Input `json:"clean_negative"`
}

type Check struct {
	CheckManifest `json:"manifest"`
	Files         map[string]string `json:"files,omitempty"`
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func (c Check) Validate() error {
	if !idPattern.MatchString(c.ID) || !slices.Contains([]string{"deterministic_code", "llm_rule", "review_principle"}, c.Kind) || !slices.Contains([]string{"active", "demoted", "retired"}, c.Status) || c.Kind == "deterministic_code" && (c.Timeout < 1 || c.Timeout > 10) {
		return errors.New("invalid check metadata")
	}
	if c.Slot != "" && !slices.Contains([]string{"proof_assumption", "methodology_design", "code_align", "prior_work_baseline", "rebuttal_defense"}, c.Slot) {
		return errors.New("invalid semantic slot")
	}
	if c.Kind == "review_principle" {
		if c.Slot == "" || len(c.Trigger.ClaimTypes) == 0 || len(c.TargetRoles) == 0 || c.Trigger.Pattern != "" || c.Trigger.Suffix != "" {
			return errors.New("principle requires slot, claim types and roles")
		}
		rebuttal := slices.Contains(c.Trigger.ClaimTypes, "rebuttal_claim")
		if rebuttal != (c.Slot == "rebuttal_defense") || rebuttal && len(c.Trigger.ClaimTypes) != 1 {
			return errors.New("rebuttal principles belong in rebuttal_defense")
		}
		for _, t := range c.Trigger.ClaimTypes {
			if !ClaimType(t) && t != "rebuttal_claim" {
				return errors.New("unknown claim type")
			}
		}
		for _, role := range c.TargetRoles {
			if !slices.Contains([]string{"methodology", "proof", "code", "literature", "rebuttal", "lead", "l3"}, role) || rebuttal != (role == "rebuttal") {
				return errors.New("invalid target role")
			}
			if (role == "lead" || role == "l3") && (strings.TrimSpace(c.Applies) == "" || strings.TrimSpace(c.Withhold) == "" || strings.TrimSpace(c.Exception) == "") {
				return errors.New("whole-paper principles require applicability, withholding conditions and an exception")
			}
			if c.Trigger.Venue != "" && role != "methodology" && role != "rebuttal" {
				return errors.New("venue-specific principles require methodology or rebuttal")
			}
		}
	} else if len(c.Trigger.ClaimTypes) > 0 || len(c.TargetRoles) > 0 {
		return errors.New("claim routing requires a principle")
	} else if c.Trigger.Pattern == "" && c.Trigger.Suffix == "" && c.Trigger.Venue == "" {
		return errors.New("missing trigger")
	}
	if _, err := regexp.Compile(c.Trigger.Pattern); err != nil {
		return errors.New("invalid trigger expression")
	}
	if c.Kind == "llm_rule" || c.Kind == "review_principle" {
		if strings.TrimSpace(c.Instruction) == "" || len(c.Files) > 0 || len(c.Entrypoint) > 0 {
			return errors.New("expected instruction only")
		}
		return nil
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

func lineCount(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

func (t Trigger) Matches(in Input) bool {
	if t.Venue != "" && t.Venue != in.Venue {
		return false
	}
	if len(t.ClaimTypes) > 0 {
		return slices.ContainsFunc(t.ClaimTypes, func(t string) bool { return slices.Contains(in.ClaimTypes, t) })
	}
	if t.Suffix != "" {
		found := false
		for _, a := range in.Attachments {
			if strings.HasSuffix(strings.ToLower(a.Name), strings.ToLower(t.Suffix)) && lineCount(a.Text) >= t.MinLines {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	re := regexp.MustCompile(t.Pattern)
	for _, s := range in.Lines {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func (c Check) Run(ctx context.Context, in Input) (Output, error) {
	if c.Status != "active" || c.Kind != "deterministic_code" || !c.Trigger.Matches(in) {
		return Output{}, nil
	}
	fail := Output{Triggered: true}
	files := c.Files
	if in.CodeDir != "" {
		code, err := sandbox.Inspect(in.CodeDir)
		if err != nil {
			return fail, err
		}
		files = maps.Clone(c.Files)
		for name, text := range code {
			files[filepath.Join("code", name)] = text
		}
		in.CodeDir = "code"
	}
	data, err := json.Marshal(in)
	if err != nil {
		return fail, err
	}
	b, err := sandbox.Run(ctx, c.Entrypoint, files, data, time.Duration(c.Timeout)*time.Second)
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
		!ValidCategory(f.Category) || ImpactRank(f.Impact) < 0 ||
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
