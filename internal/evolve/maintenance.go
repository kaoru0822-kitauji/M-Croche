package evolve

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/review"
)

// Maintenance limits each block to one edit. Narrow only to a prerequisite
// declared by the plugin, never to a threshold inferred from a paper.
func Maintenance(v harness.Version, ledger map[string]harness.Stats, rejected map[string]bool) *harness.Check {
	for _, c := range v.Checks {
		if c.Status != "active" {
			continue
		}
		s := ledger[c.ID]
		switch {
		case c.Kind == "review_principle" && (s.FalseAlarms > 0 || s.Triggers == 0 && s.Skipped >= harness.AnchorCount):
			c.Status = "retired"
			c.Replaces = nil
		case s.FalseAlarms > 0 && s.FalseAlarms >= s.Hits:
			c.Status = "retired"
			c.Replaces = nil
		case c.Kind == "deterministic_code" && s.Errors >= 2 && s.Errors == s.Triggers:
			c.Status = "demoted"
		case c.Kind == "deterministic_code" && s.Triggers >= 2 && s.Hits == 0 && c.Trigger.Suffix != "" && c.RequiredLines > c.Trigger.MinLines:
			c.Trigger.MinLines = c.RequiredLines
		default:
			continue
		}
		if !rejected[v.Next(c).Digest()] {
			return &c
		}
	}
	return nil
}

type Contract struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Slot        string `json:"slot"`
	Instruction string `json:"instruction"`
}

type Experience struct {
	Paper    string            `json:"paper_id,omitempty"`
	Events   []review.Friction `json:"events,omitempty"`
	Rejected string            `json:"rejected,omitempty"`
}

type Feedback struct {
	History  []review.Friction        `json:"earlier_experience,omitempty"`
	Active   []Contract               `json:"active_checks"`
	Capacity int                      `json:"slot_capacity,omitempty"`
	Events   []review.Friction        `json:"friction"`
	Ledger   map[string]harness.Stats `json:"check_ledger"`
}

// Project only the reusable contract. Examples, source, and triggers
// can contain manuscript text and are deliberately outside feedback.
func NewFeedback(v harness.Version, events []review.Friction, ledger map[string]harness.Stats) Feedback {
	f := Feedback{Events: events, Ledger: ledger, Capacity: harness.SlotCapacity}
	for _, c := range v.Checks {
		if c.Status == "active" {
			f.Active = append(f.Active, Contract{c.ID, c.Kind, c.Slot, stripLiterals(c.Instruction)})
		}
	}
	return f
}

// Expert fixtures provide the examples independently of the model writing
// the instruction. They never enter the rule generation prompt.
func Rule(ctx context.Context, c *llm.Client, feedback Feedback, tests harness.Pack, repair string) (harness.Check, llm.Usage, error) {
	var cost llm.Usage
	data, err := json.Marshal(feedback)
	if err != nil {
		return harness.Check{}, cost, err
	}
	if len(tests.Positive.ClaimTypes) > 0 {
		msg, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: `Translate this expert correction into a transferable review principle. Identify the evidence to inspect, competing explanations and the criterion for a material concern. Return JSON {"id":"lowercase-hyphenated-name","slot":"one of proof_assumption, methodology_design, code_align, prior_work_baseline, rebuttal_defense","target_roles":["one or more of proof, methodology, code, literature, rebuttal, lead, l3"],"applies":"mechanism and scope","exception":"valid exception","withhold":"missing evidence","instruction":"concise evidence test"}. Use the rebuttal role for response adjudication. Consult active_checks and slot_capacity. To consolidate existing principles, preserve their contracts and include their same-slot IDs in replaces.`}, {Role: "user", Content: string(data) + repair}}, nil, &cost)
		if err != nil {
			return harness.Check{}, cost, err
		}
		var rule struct {
			ID, Instruction, Slot, Applies, Exception, Withhold string
			Replaces                                            []string
			Roles                                               []string `json:"target_roles"`
		}
		if err := llm.Decode(msg.Content, &rule); err != nil {
			return harness.Check{}, cost, err
		}
		return harness.Check{CheckManifest: harness.CheckManifest{ID: rule.ID, Applies: rule.Applies, Exception: rule.Exception, Withhold: rule.Withhold, Slot: rule.Slot, Replaces: rule.Replaces, TargetRoles: rule.Roles, Kind: "review_principle", Status: "active", Instruction: rule.Instruction, Trigger: harness.Trigger{ClaimTypes: tests.Positive.ClaimTypes, Venue: tests.Positive.Venue}, Timeout: 10, Tests: tests}}, cost, nil
	}
	msg, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: `Turn the expert's technical correction into a concise, transferable evidence-checking instruction. Do not name papers or make editorial decisions. Scope trigger.pattern tightly to the context where the correction applies. Avoid generic terms or stems such as result, correct or verif that also match unrelated claims. Return JSON {"id":"lowercase-hyphenated-name","pattern":"case-insensitive Go regular expression specific to the correction","instruction":"one actionable verification rule"}.`}, {Role: "user", Content: string(data) + repair}}, nil, &cost)
	if err != nil {
		return harness.Check{}, cost, err
	}
	var rule struct{ ID, Pattern, Instruction string }
	if err := llm.Decode(msg.Content, &rule); err != nil || strings.TrimSpace(rule.Instruction) == "" {
		return harness.Check{}, cost, errors.New("invalid audit rule")
	}
	return harness.Check{CheckManifest: harness.CheckManifest{ID: rule.ID, Kind: "llm_rule", Status: "active", Instruction: rule.Instruction, Trigger: harness.Trigger{Pattern: rule.Pattern}, Timeout: 10, Tests: tests}}, cost, nil
}
