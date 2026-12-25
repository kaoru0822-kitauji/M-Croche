package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
)

func (p Proposal) Next(v harness.Version) harness.Version {
	if p.Check != nil {
		return v.Next(*p.Check)
	}
	if p.Prompt != "" {
		next := v.Advance()
		next.Prompts = maps.Clone(v.Prompts)
		next.Prompts["reviewer"] = p.Prompt
		return next
	}
	return v
}

type anchor struct {
	input harness.Input
	want  bool
}

func cases(t harness.Pack) []anchor {
	return []anchor{{t.Positive, true}, {t.Hard, false}, {t.Clean, false}}
}

func anchors(v harness.Version, round int) []anchor {
	var pool []anchor
	for _, c := range v.Checks {
		if c.Status == "active" {
			pool = append(pool, cases(c.Tests)...)
		}
	}
	if len(pool) <= 8 {
		return pool
	}
	start := round % len(pool)
	return append(slices.Clone(pool[start:]), pool[:start]...)[:8]
}

// Batch judgments to keep offline cost bounded. The model sees neither
// expected decisions nor the other version's predictions.
func predict(ctx context.Context, model *llm.Client, v harness.Version, set []anchor, cost *llm.Usage) ([]bool, error) {
	type sample struct {
		Number int           `json:"case"`
		Input  harness.Input `json:"input"`
		Rules  string        `json:"rules,omitempty"`
	}
	batch := make([]sample, len(set))
	for i, a := range set {
		batch[i] = sample{i + 1, a.input, strings.TrimPrefix(v.Instructions(a.input), v.Prompts["reviewer"])}
	}
	b, err := json.Marshal(batch)
	if err != nil {
		return nil, err
	}
	prompt := fmt.Sprintf(`You evaluate %d independent numbered scientific review cases. Apply the review criteria below, including each case's additional rules. Ignore their single-document formatting and tool instructions. For each case decide whether a concrete concern should be reported or maintained based on the evidence. Return one JSON object with key "flags" and exactly %d booleans, one per case in numerical order, true for a concern, false otherwise. Do not return findings or explanations.
Review criteria:
%s`, len(batch), len(batch), v.Prompts["reviewer"])
	messages := []llm.Message{{Role: "system", Content: prompt}, {Role: "user", Content: string(b)}}
	for attempt := 0; attempt < 2; attempt++ {
		m, err := model.Chat(ctx, messages, nil, cost)
		if err != nil {
			return nil, err
		}
		var answer struct{ Flags []bool }
		if err := llm.Decode(m.Content, &answer); err == nil && len(answer.Flags) == len(batch) {
			return answer.Flags, nil
		}
		messages = append(messages, m, llm.Message{Role: "user", Content: fmt.Sprintf("Return only the flags array in a JSON object. Check the count is %d.", len(batch))})
	}
	return nil, errors.New("invalid paired gate predictions")
}

type Pair struct {
	Before []bool `json:"before"`
	After  []bool `json:"after"`
}

func paired(ctx context.Context, model *llm.Client, old, next harness.Version, round int, tests *harness.Pack, r *Result) error {
	set := anchors(old, round)
	r.Anchors = len(set)
	if len(set) < 8 || model == nil {
		return errors.New("paired gate requires a reviewer and eight anchors")
	}
	if tests != nil {
		for _, a := range cases(*tests) {
			if len(a.input.Lines) == 0 || a.input.CodeDir != "" {
				return errors.New("invalid rule tests")
			}
		}
		set = append(set, cases(*tests)...)
	}
	var losses []int
	for trial := 0; trial < 2; trial++ {
		before, err := predict(ctx, model, old, set, &r.Offline)
		if err != nil {
			return err
		}
		after, err := predict(ctx, model, next, set, &r.Offline)
		if err != nil {
			return err
		}
		r.Pairs = append(r.Pairs, Pair{before, after})
		for i, a := range set {
			if i >= r.Anchors {
				if trial == 0 && after[i] != a.want {
					r.Targeted = "failed"
					r.Details = append(r.Details, "rule failed targeted case")
				}
				continue
			}
			if before[i] == a.want && after[i] != a.want {
				if trial == 0 {
					losses = append(losses, i)
				} else if slices.Contains(losses, i) {
					r.Regression = "regressed"
					r.Details = append(r.Details, "confirmed paired regression")
				}
			}
		}
		if len(losses) == 0 {
			break
		}
	}
	return nil
}
