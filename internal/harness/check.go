package harness

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/sandbox"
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

// A rule flags matching lines directly or joins CSV rows across two groups.
type Rule struct {
	ID       string  `json:"id"`
	Category string  `json:"category"`
	Trigger  Trigger `json:"trigger"`
	Key      string  `json:"key_column,omitempty"`
	Group    string  `json:"group_column,omitempty"`
	Left     string  `json:"left,omitempty"`
	Right    string  `json:"right,omitempty"`
}
type Case struct {
	Line  string `json:"line"`
	CSV   string `json:"csv,omitempty"`
	Venue string `json:"venue,omitempty"`
}
type Pack struct {
	Positive Case `json:"positive"`
	Hard     Case `json:"hard_negative"`
	Clean    Case `json:"clean_negative"`
}
type Check struct {
	Rule
	Timeout int  `json:"timeout_sec"`
	Tests   Pack `json:"tests"`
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

func (c Check) Validate() error {
	if !regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`).MatchString(c.ID) || !ValidCategory(c.Category) || c.Timeout < 1 || c.Timeout > 10 || c.Trigger.Pattern == "" {
		return errors.New("invalid check metadata or trigger")
	}
	patterns := []string{c.Trigger.Pattern}
	if c.Key != "" || c.Group != "" || c.Left != "" || c.Right != "" {
		patterns = append(patterns, c.Key, c.Group, c.Left, c.Right)
	}
	for _, s := range patterns {
		if _, err := regexp.Compile(s); err != nil || s == "" {
			return errors.New("invalid or incomplete check expressions")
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
	if c.Trigger.line(in) == 0 {
		return Output{}, nil
	}
	return c.Execute(ctx, in)
}

// Execute also runs the trigger inside the subprocess for synthetic cases.
func (c Check) Execute(ctx context.Context, in Input) (Output, error) {
	data, err := json.Marshal(in)
	if err != nil {
		return Output{}, err
	}
	rule, err := json.Marshal(c.Rule)
	if err != nil {
		return Output{}, err
	}
	b, err := sandbox.Run(ctx, string(rule), data, time.Duration(c.Timeout)*time.Second)
	if err != nil {
		return Output{Triggered: true}, err
	}
	var out Output
	if err := json.Unmarshal(b, &out); err != nil {
		return out, err
	}
	if out.Error != "" {
		return out, errors.New(out.Error)
	}
	return out, nil
}

func Plugin(arg string, r io.Reader, w io.Writer) error {
	c := Check{Timeout: 1}
	if err := json.Unmarshal([]byte(arg), &c.Rule); err != nil {
		return err
	}
	if err := c.Validate(); err != nil {
		return err
	}
	var in Input
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return err
	}
	n := c.Trigger.line(in)
	out := Output{Triggered: n > 0, Findings: []Finding{}}
	if n > 0 {
		evidence := in.Lines[n-1]
		if c.Key != "" {
			var err error
			evidence, err = c.overlap(in.Attachments)
			if err != nil {
				out.Error = err.Error()
			}
		}
		if evidence != "" {
			out.Findings = append(out.Findings, Finding{Category: c.Category, Severity: "major", Lines: []int{n}, Claim: in.Lines[n-1], EvidenceType: "check_plugin", Evidence: evidence, Status: "verified", CheckID: c.ID})
		}
	}
	return json.NewEncoder(w).Encode(out)
}

func (r Rule) overlap(files []paper.Attachment) (string, error) {
	key, group := regexp.MustCompile(r.Key), regexp.MustCompile(r.Group)
	left, right := regexp.MustCompile(r.Left), regexp.MustCompile(r.Right)
	for _, file := range files {
		if !strings.HasSuffix(strings.ToLower(file.Name), ".csv") {
			continue
		}
		rows, err := csv.NewReader(strings.NewReader(file.Text)).ReadAll()
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			continue
		}
		k, g := -1, -1
		for i, h := range rows[0] {
			if key.MatchString(h) {
				k = i
			}
			if group.MatchString(h) {
				g = i
			}
		}
		if k < 0 || g < 0 || k == g {
			continue
		}
		seen := map[string]string{}
		for _, row := range rows[1:] {
			id, part := strings.TrimSpace(row[k]), strings.TrimSpace(row[g])
			if id == "" || left.MatchString(part) == right.MatchString(part) {
				continue
			}
			if old, ok := seen[id]; ok && left.MatchString(old) != left.MatchString(part) {
				return fmt.Sprintf("%s: %s %q occurs in both %s and %s", file.Name, rows[0][k], id, old, part), nil
			}
			seen[id] = part
		}
	}
	return "", nil
}
