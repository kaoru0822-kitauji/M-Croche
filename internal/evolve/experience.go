package evolve

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

// The reports retain the full record. Keep a small working set by subject,
// evicting repeated kinds before the only example of a different outcome.
type Memory []review.Friction

func (m *Memory) Retain(events ...review.Friction) {
	for _, e := range events {
		if slices.Contains(*m, e) {
			continue
		}
		counts := map[string]int{}
		total := 0
		for _, old := range *m {
			if old.Category == e.Category {
				counts[old.Kind]++
				total++
			}
		}
		if total >= harness.AnchorCount {
			counts[e.Kind]++
			drop := -1
			for i, old := range *m {
				if old.Category == e.Category && (drop < 0 || counts[old.Kind] > counts[(*m)[drop].Kind]) {
					drop = i
				}
			}
			*m = slices.Delete(*m, drop, drop+1)
		}
		*m = append(*m, e)
	}
}

func (m Memory) Related(events []review.Friction) []review.Friction {
	var history []review.Friction
	seen := map[string]bool{}
	for i := len(m) - 1; i >= 0 && len(history) < harness.AnchorCount; i-- {
		e := m[i]
		if seen[e.Kind] || slices.Contains(events, e) {
			continue
		}
		if slices.ContainsFunc(events, func(d review.Friction) bool {
			return d.Category == e.Category || e.Category == "verification" && e.Kind != "proposal_outcome"
		}) {
			history = append(history, e)
			seen[e.Kind] = true
		}
	}
	return history
}

// Keep a short extract from each part of the inference. The full account
// remains in the frozen review, including the exact citation paths.
func opening(text string) string {
	first, _, _ := strings.Cut(text, ". ")
	first, _, _ = strings.Cut(first, "\n")
	return first
}

func Lessons(a review.Artifact, p paper.Bundle) []review.Friction {
	events := slices.Clone(a.Friction)
	evidence := map[string]string{}
	for i, v := range a.Claims {
		evidence[fmt.Sprintf("Claim %d", i+1)] = opening(v.Statement)
	}
	claim := func(id int) string { return evidence[fmt.Sprintf("Claim %d", id)] }
	add := func(kind, category string, parts ...string) {
		events = append(events, review.Friction{Kind: kind, Category: category, Summary: strings.Join(parts, " ")})
	}
	for _, v := range slices.Concat(a.Support, a.Observations) {
		source := strings.Join([]string{strings.ToLower(v.Reviewer), claim(v.Claim), v.Check, v.Result, v.Scope, opening(v.Assessment)}, " ")
		evidence[v.ID] = strings.ReplaceAll(v.Kind, "_", " ") + " " + source
		add(v.Kind, "", source)
	}
	for _, v := range a.Coverage {
		add("coverage_"+v.Status, "", v.Check)
	}
	for _, v := range a.Verification {
		switch v.Outcome {
		case "disproved", "failed", "unresolved":
			add(v.Outcome, "", opening(v.Claim), opening(v.Reason))
		}
	}
	for _, v := range a.Findings {
		source := strings.Join([]string{strings.ToLower(v.Reviewer), v.Status, opening(v.Claim), opening(v.Evidence), "concerning", claim(v.Core)}, " ")
		evidence[v.ID] = source
		if v.Counterexample && v.Status == "verified" {
			add("counterexample", v.Category, source)
		}
		if a.Synthesis == nil {
			continue
		}
		for _, c := range a.Synthesis.Consequences {
			if c.Finding == v.ID {
				evidence[v.ID] += " provisional synthesis loses support " + c.Lost.Reason + " survives " + c.Survives.Reason
				add("l3_inference", v.Category, evidence[v.ID])
			}
		}
	}
	if a.Synthesis != nil {
		for _, r := range a.Synthesis.Rationales {
			for _, id := range r.CitedIDs {
				if len(a.Uses[id]) > 0 && evidence[id] != "" {
					add("l3_inference", "", "provisional synthesis cited", evidence[id], "inferred", opening(r.Reason), "basis", opening(a.Basis))
					break
				}
			}
		}
	}
	if x := a.Change; x != nil {
		parts := []string{"provisional synthesis suggests", x.Reason}
		for _, id := range x.CitedIDs {
			parts = append(parts, evidence[id])
		}
		add(x.Kind, x.Category, parts...)
	}
	var memory Memory
	memory.Retain(Sanitize(events, p)...)
	return memory
}

// A case belongs to the evaluator of proposals. The reviewer sees only Input.
type Case struct {
	Title    string        `json:"title,omitempty"`
	Response string        `json:"response,omitempty"`
	Concern  string        `json:"concern,omitempty"`
	Input    harness.Input `json:"input"`
	Expected string        `json:"expected"`
	Category string        `json:"category,omitempty"`
	Line     int           `json:"line,omitempty"`
}
type Challenge struct {
	Sources   []graph.Node `json:"sources,omitempty"`
	Date      string       `json:"as_of,omitempty"`
	Role      string       `json:"role"`
	Transfer  Case         `json:"transfer"`
	Exception Case         `json:"exception"`
}

var construct = `Independently construct a withheld scientific test from this sanitized diagnosis. Do not infer what a particular reviewer would say. Choose the role whose actual duties include the decisive check. Test judgment_correction on matched evidence at l3, or rebuttal when the judgment depends on an author response. ` + review.RoleBrief() + ` Use a new field and experimental vocabulary. Pair a real defect with a close valid exception. Supply enough evidence for an independent reader. Specify the expected reasoning, precise defect and supporting observations, what survives and how the interpretation should change. For both use the same relevant claim type from: ` + review.ClaimTypes + `. For executable checks include the synthetic data as attachments and identify the defect's category and 1-based line. Return only JSON {"role":"...","transfer":{"input":{"paper_lines":["..."],"claim_types":["..."],"attachments":[{"name":"...","text":"..."}]},"expected":"...","category":"...","line":1},"exception":{"input":{...},"expected":"..."}}. For literature include a synthetic as_of date (YYYY-MM-DD) and sources array of dated records with id, title, pub_date and text shared by the two manuscripts. Include the common search topic in the manuscript titles. For rebuttal include concern and response alongside input on each side. No local paths or external tools.`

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
