package evolve

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

// Preserve the direction and limits of the evidence, even on a clean paper.
func Lessons(a review.Artifact, p paper.Bundle) []review.Friction {
	events := slices.Clone(a.Friction)
	add := func(kind, what string) {
		events = append(events, review.Friction{Kind: kind, Category: "methodology", Summary: what})
	}
	for _, v := range slices.Concat(a.Support, a.Observations) {
		add(v.Kind, strings.Join([]string{v.Check, v.Result, v.Scope, v.Assessment}, " "))
	}
	for _, v := range a.Coverage {
		add("coverage_"+v.Status, v.Check)
	}
	for _, v := range a.Verification {
		switch v.Outcome {
		case "disproved", "failed", "unresolved":
			add(v.Outcome, v.Reason)
		}
	}
	for _, v := range a.Findings {
		if v.Counterexample && v.Status == "verified" {
			add("counterexample", v.Evidence)
		}
	}
	return Sanitize(events, p)
}

// A case belongs to the evaluator of proposals. The reviewer sees only Input.
type Case struct {
	Response string        `json:"response,omitempty"`
	Concern  string        `json:"concern,omitempty"`
	Input    harness.Input `json:"input"`
	Expected string        `json:"expected"`
	Category string        `json:"category,omitempty"`
	Line     int           `json:"line,omitempty"`
}
type Challenge struct {
	Role      string `json:"role"`
	Transfer  Case   `json:"transfer"`
	Exception Case   `json:"exception"`
}

const construct = `Independently construct a withheld scientific test from this sanitized diagnosis. Do not infer what a particular reviewer would say. Choose the role responsible (lead, proof, methodology, code, literature, l3 or rebuttal). Use a new field and experimental vocabulary. Pair a real defect with a close valid exception. Supply enough evidence for an independent reader. Specify the expected reasoning, precise defect and supporting observations, what survives and how the interpretation should change. For both use the same relevant claim type from: ` + review.ClaimTypes + `. For executable checks include the synthetic data as attachments and identify the defect's category and 1-based line. Return only JSON {"role":"...","transfer":{"input":{"paper_lines":["..."],"claim_types":["..."],"attachments":[{"name":"...","text":"..."}]},"expected":"...","category":"...","line":1},"exception":{"input":{...},"expected":"..."}}. For rebuttal include concern and response alongside input on each side. No local paths or external tools.`

func Construct(ctx context.Context, c *llm.Client, diagnosis []review.Friction, usage *llm.Usage) (Challenge, error) {
	var pair Challenge
	raw, err := json.Marshal(diagnosis)
	if err != nil {
		return pair, err
	}
	reply, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: construct}, {Role: "user", Content: string(raw)}}, nil, usage)
	if err != nil {
		return pair, err
	}
	if err := llm.Decode(reply.Content, &pair); err != nil {
		return pair, err
	}
	if !slices.Contains([]string{"lead", "l3", "proof", "methodology", "code", "literature", "rebuttal"}, pair.Role) {
		return pair, fmt.Errorf("invalid test role")
	}
	for _, item := range []Case{pair.Transfer, pair.Exception} {
		if pair.Role != "rebuttal" && (len(item.Input.ClaimTypes) == 0 || !harness.ClaimType(item.Input.ClaimTypes[0])) {
			return pair, fmt.Errorf("missing or invalid test claim type")
		}
		if strings.TrimSpace(item.Expected) == "" || len(item.Input.Lines) == 0 || item.Input.CodeDir != "" {
			return pair, fmt.Errorf("incomplete independent case")
		}
	}
	return pair, nil
}
