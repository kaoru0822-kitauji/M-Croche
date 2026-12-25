package gate

import (
	"context"
	"fmt"
	"time"

	"github.com/Mila/Holmes/internal/graph"
	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

type Proposal struct {
	Check *harness.Check `json:"check,omitempty"`
	Edge  *graph.Edge    `json:"edge,omitempty"`
}

type Result struct {
	Candidate   string    `json:"candidate_version"`
	Parent      string    `json:"parent_version"`
	Identity    string    `json:"identity"`
	Targeted    string    `json:"targeted"`
	Regression  string    `json:"regression"`
	Adopted     bool      `json:"adopted"`
	Retry       int       `json:"retry_count"`
	Details     []string  `json:"details"`
	Offline     llm.Usage `json:"offline_usage"`
	GateSeconds float64   `json:"gate_seconds"`
}

func suite(ctx context.Context, c harness.Check, tests harness.Pack) []string {
	if err := c.Validate(); err != nil {
		return []string{err.Error()}
	}
	failures := []string{}
	for i, t := range []harness.Case{tests.Positive, tests.Hard, tests.Clean} {
		name := []string{"positive", "hard_negative", "clean_negative"}[i]
		in := harness.Input{Lines: []string{t.Line}, Venue: t.Venue}
		if t.CSV != "" {
			in.Attachments = []paper.Attachment{{Name: "sample.csv", Text: t.CSV}}
		}
		out, err := c.Execute(ctx, in)
		missingInput := t.Line == "" || (c.Key != "" && i < 2 && t.CSV == "")
		if err != nil || missingInput || (len(out.Findings) > 0) != (i == 0) {
			failures = append(failures, fmt.Sprintf("%s %s: findings=%d error=%v", c.ID, name, len(out.Findings), err))
		}
	}
	return failures
}

func Verify(ctx context.Context, v harness.Version, p Proposal, g *graph.Graph, date string) Result {
	start := time.Now()
	r := Result{Parent: v.Name, Candidate: v.Name, Identity: "unchanged", Targeted: "passed", Regression: "passed", Details: []string{}}
	next := v
	switch {
	case p.Check != nil && p.Edge == nil:
		next = v.Next(*p.Check)
		r.Candidate = next.Name
		if harness.Digest(v.Checks) != harness.Digest(next.Checks) {
			r.Identity = "changed"
		}
		r.Details = suite(ctx, *p.Check, p.Check.Tests)
	case p.Edge != nil && p.Check == nil:
		if g.Changes(*p.Edge) {
			r.Identity = "changed"
		}
		if !g.Verify(date, *p.Edge) {
			r.Details = append(r.Details, "invalid source, quote or date")
		}
	default:
		r.Details = append(r.Details, "expected exactly one check or edge")
	}
	if len(r.Details) > 0 {
		r.Targeted = "failed"
	}
	// Exercise the candidate implementation against every original contract.
	for i, old := range v.Checks {
		failures := suite(ctx, next.Checks[i], old.Tests)
		if len(failures) > 0 {
			r.Regression = "regressed"
			r.Details = append(r.Details, failures...)
		}
	}
	r.Adopted = r.Identity == "changed" && r.Targeted == "passed" && r.Regression == "passed"
	r.GateSeconds = time.Since(start).Seconds()
	return r
}
