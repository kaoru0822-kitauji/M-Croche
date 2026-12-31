package gate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/review"
)

type Proposal struct {
	Plan   Protocol       `json:"comparison"`
	Panel  []Test         `json:"panel,omitempty"`
	Models review.Panel   `json:"-"`
	Prompt string         `json:"prompt,omitempty"`
	Tests  *harness.Pack  `json:"tests,omitempty"`
	Check  *harness.Check `json:"check,omitempty"`
	Edge   *graph.Edge    `json:"edge,omitempty"`
}

type Result struct {
	Decision     string    `json:"decision"`
	Trials       []Trial   `json:"trials,omitempty"`
	Activation   string    `json:"activation,omitempty"`
	CleanPaper   string    `json:"clean_paper,omitempty"`
	RebuttalPair string    `json:"rebuttal_pair,omitempty"`
	Pairs        []Pair    `json:"pairs,omitempty"`
	Anchors      int       `json:"anchors,omitempty"`
	Candidate    string    `json:"candidate_version"`
	Parent       string    `json:"parent_version"`
	Identity     string    `json:"identity"`
	Targeted     string    `json:"targeted"`
	TargetedGain *bool     `json:"targeted_gain,omitempty"`
	Regression   string    `json:"regression"`
	Adopted      bool      `json:"adopted"`
	Retry        int       `json:"retry_count"`
	Details      []string  `json:"details"`
	Offline      llm.Usage `json:"offline_usage"`
	GateSeconds  float64   `json:"gate_seconds"`
}

func suite(ctx context.Context, c harness.Check, tests harness.Pack) ([]string, bool) {
	if err := c.Validate(); err != nil {
		return []string{err.Error()}, false
	}
	if c.Kind != "deterministic_code" || c.Status != "active" {
		return []string{"expected active deterministic check"}, false
	}
	activated := false
	failures := []string{}
	for i, in := range []harness.Input{tests.Positive, tests.Hard, tests.Clean} {
		name := []string{"positive", "hard_negative", "clean_negative"}[i]
		if len(in.Lines) == 0 || in.CodeDir != "" {
			failures = append(failures, name+": invalid synthetic input")
			continue
		}
		out, err := c.Run(ctx, in)
		if i == 0 {
			activated = err == nil && out.Triggered
		}
		for _, f := range out.Findings {
			if f.Status == "refuted" || strings.TrimSpace(f.Evidence) == "" || !slices.ContainsFunc(f.Lines, func(n int) bool { return strings.Contains(in.Lines[n-1], f.Claim) }) {
				failures = append(failures, name+": invalid defect or source location")
			}
		}
		if err != nil || (len(out.Findings) > 0) != (i == 0) {
			failures = append(failures, fmt.Sprintf("%s %s: findings=%d error=%v", c.ID, name, len(out.Findings), err))
		}
	}
	return failures, activated
}

// Verify reports unit checks. Adoption still requires a comparison.
func Verify(ctx context.Context, v harness.Version, p Proposal, g *graph.Graph, date string) Result {
	r, err := Evaluate(ctx, v, p, g, date, nil, 0, false)
	if err != nil {
		r.Adopted = false
		r.Regression = "inconclusive"
		r.Details = append(r.Details, err.Error())
	}
	return r
}

func screen(ctx context.Context, v harness.Version, p Proposal, g *graph.Graph, date string, model *llm.Client, round int, ungated bool) (Result, error) {
	start := time.Now()
	r := Result{Parent: v.Name, Candidate: v.Name, Identity: "unchanged", Targeted: "passed", Regression: "passed", Details: []string{}}
	next := p.Next(v)
	r.Candidate = next.Name
	if v.Digest() != next.Digest() {
		r.Identity = "changed"
	}
	valid := true
	needsPair := false
	var target *harness.Pack
	var principle *harness.Check
	if err := next.CheckSlots(); err != nil {
		valid = false
		r.Details = append(r.Details, err.Error())
	}
	switch {
	case p.Check != nil && p.Edge == nil && p.Prompt == "":
		c := *p.Check
		index := slices.IndexFunc(v.Checks, func(old harness.Check) bool { return c.ID == old.ID })
		if err := c.Validate(); err != nil {
			valid = false
			r.Details = append(r.Details, err.Error())
		}
		for _, id := range c.Replaces {
			if id == c.ID || !slices.ContainsFunc(v.Checks, func(old harness.Check) bool {
				return old.ID == id && old.Status == "active" && old.Kind == c.Kind && (c.Kind == "deterministic_code" || c.Kind == "review_principle" && old.Slot == c.Slot)
			}) {
				valid = false
				r.Details = append(r.Details, "invalid merge source")
			}
		}
		if index >= 0 && c.Kind != v.Checks[index].Kind {
			valid = false
			r.Details = append(r.Details, "check kind changed")
		}
		needsPair = c.Kind != "deterministic_code"
		if c.Kind == "review_principle" {
			principle = &c
		}
		if valid && c.Status == "active" {
			r.Activation = "passed"
			if !c.Trigger.Matches(c.Tests.Positive) {
				valid = false
				r.Activation = "failed"
				r.Details = append(r.Details, "candidate does not activate on positive case")
			}
			if principle != nil && !c.Trigger.Matches(c.Tests.Hard) {
				valid = false
				r.Details = append(r.Details, "hard negative must exercise the principle")
			}
		}
		if c.Status != "active" {
			if index < 0 || len(c.Replaces) > 0 {
				valid = false
				r.Details = append(r.Details, "invalid retirement")
			}
		} else if needsPair {
			target = &c.Tests
		} else if valid && !ungated {
			failures, activated := suite(ctx, c, c.Tests)
			if !activated {
				r.Activation = "failed"
			}
			r.Details = append(r.Details, failures...)
		}
	case p.Prompt != "" && p.Check == nil && p.Edge == nil && p.Tests != nil:
		target = p.Tests
		needsPair = true
	case p.Edge != nil && p.Check == nil && p.Prompt == "":
		if g != nil && g.Changes(*p.Edge) {
			r.Identity = "changed"
		}
		if g == nil || !g.Verify(date, *p.Edge) {
			valid = false
			r.Details = append(r.Details, "invalid source, quote or date")
		}
	default:
		valid = false
		r.Details = append(r.Details, "expected one check, prompt or edge")
	}
	if target != nil {
		for _, a := range cases(*target) {
			if strings.TrimSpace(strings.Join(a.input.Lines, " ")) == "" || a.input.CodeDir != "" {
				valid = false
				r.Details = append(r.Details, "rule requires three nonempty synthetic cases without code_dir")
				break
			}
		}
	}
	if len(r.Details) > 0 {
		r.Targeted = "failed"
	}
	if ungated {
		r.Targeted = "skipped"
		r.Regression = "skipped"
		r.Adopted = valid && r.Identity == "changed"
		return r, nil
	}
	// Replacements must retain each merged check's contract. Only explicit
	// retirement of the selected ID removes its old test obligation.
	for _, old := range v.Checks {
		if old.Status != "active" || old.Kind != "deterministic_code" {
			continue
		}
		id := old.ID
		if p.Check != nil {
			if p.Check.ID == id && p.Check.Status != "active" && valid {
				continue
			}
			if slices.Contains(p.Check.Replaces, id) {
				id = p.Check.ID
			}
		}
		i := slices.IndexFunc(next.Checks, func(c harness.Check) bool { return c.ID == id })
		if i < 0 {
			r.Regression = "regressed"
			r.Details = append(r.Details, "missing "+id)
			continue
		}
		failures, _ := suite(ctx, next.Checks[i], old.Tests)
		if len(failures) > 0 {
			r.Regression = "regressed"
			r.Details = append(r.Details, failures...)
		}
	}
	if needsPair && !valid && r.Regression == "passed" {
		r.Regression = "inconclusive"
	}
	if needsPair && valid {
		if err := paired(ctx, model, v, next, round, target, principle, &r); err != nil {
			return r, err
		}
	}
	r.GateSeconds = time.Since(start).Seconds()
	return r, nil
}
