package evolve

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

type Contract struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Slot        string   `json:"slot"`
	Instruction string   `json:"instruction"`
	Applies     string   `json:"applies,omitempty"`
	Exception   string   `json:"exception,omitempty"`
	Withhold    string   `json:"withhold,omitempty"`
	Roles       []string `json:"target_roles,omitempty"`
	Claims      []string `json:"claim_types,omitempty"`
}

type Feedback struct {
	Events   Memory                   `json:"current"`
	History  Memory                   `json:"earlier_experience,omitempty"`
	Active   []Contract               `json:"active_checks"`
	Capacity int                      `json:"slot_capacity"`
	Ledger   map[string]harness.Stats `json:"check_ledger"`
	Target   string                   `json:"target,omitempty"`
	// Only the gate receives original source IDs and verbatim passages.
	edges map[string]graph.Edge
}

func NewFeedback(v harness.Version, ledger map[string]harness.Stats) Feedback {
	f := Feedback{Ledger: ledger, Capacity: harness.SlotCapacity, edges: map[string]graph.Edge{}}
	clean := redact(paper.Bundle{})
	for _, c := range v.Checks {
		if c.Status == "active" {
			f.Active = append(f.Active, Contract{
				ID: c.ID, Kind: c.Kind, Slot: c.Slot, Roles: c.TargetRoles, Claims: c.Trigger.ClaimTypes,
				Instruction: clean(c.Instruction), Applies: clean(c.Applies), Exception: clean(c.Exception), Withhold: clean(c.Withhold),
			})
		}
	}
	return f
}

func (f *Feedback) relation(p paper.Bundle, source string, e graph.Edge) {
	ref := fmt.Sprintf("relation-%d", len(f.edges)+1)
	f.edges[ref] = e
	f.Events.add(redact(p, e.From, e.To), Experience{Source: source, Reference: ref, Category: "prior_work_novelty", Observation: e.FromClaim + " / " + e.ToClaim, Investigation: e.Assumption, Resolution: e.Relation, Consequence: e.Scope, Evidence: p.Date + " " + e.FromQuote + " / " + e.SourceDate + " " + e.Quote})
}

func (f *Feedback) Review(a review.Artifact, p paper.Bundle, g *graph.Graph) {
	f.Events = append(f.Events, Lessons(a, p)...)
	if f.Target == "harness" {
		return
	}
	view := g.Query(p.Date, "")
	dates := map[string]string{}
	for _, node := range view.Nodes {
		dates[node.ID] = node.PubDate
	}
	for i, v := range a.Comparisons {
		source := "historian"
		if v.KnowledgeGap {
			source += " (proposed gap)"
		}
		f.relation(p, source, graph.Edge{FromClaim: a.Claims[v.Claim-1].Statement, ToClaim: v.PriorClaim, Scope: v.Scope, FromQuote: v.SubmissionQuote, ID: fmt.Sprintf("%s-%d", p.ID, i+1), From: p.ID, To: v.Source, Relation: v.Relation, Assumption: v.Reason, Quote: v.Quote, SourceDate: dates[v.Source]})
	}
	for _, e := range view.Edges {
		if slices.Contains(a.PriorIDs, e.From) || slices.Contains(a.PriorIDs, e.To) {
			p.Date = dates[e.From]
			f.relation(p, "active graph", e)
		}
	}
}

func (f *Feedback) Expert(events []review.Friction, overturned []string, revision *graph.Edge, ids []string) {
	if revision != nil {
		ids = slices.Concat(ids, []string{revision.From, revision.To})
		f.relation(paper.Bundle{}, "independent expert", *revision)
	}
	clean := redact(paper.Bundle{}, ids...)
	for _, v := range events {
		f.Events.add(clean, Experience{Source: "independent expert", Category: v.Category, Observation: v.Summary, Resolution: "expert_correction"})
	}
	for _, id := range overturned {
		f.Events = append(f.Events, Experience{Source: "independent expert", Observation: id, Resolution: "overturned"})
	}
}

// Select whole checks. Different outcomes for the same check travel
// together, even when only one of them brought the check into scope.
func (f *Feedback) Select(memory *Memory, limit int) error {
	current := f.Events
	history := slices.Clone(*memory)
	memory.Retain(current...)
	f.Events = nil
	header, err := json.Marshal(f)
	if err != nil {
		return err
	}
	limit -= len(header)
	type check struct{ observation, investigation string }
	groups := map[check]Memory{}
	var keys []check
	for _, e := range current {
		key := check{e.Observation, e.Investigation}
		if _, ok := groups[key]; !ok {
			keys = append(keys, key)
		}
		if !slices.Contains(groups[key], e) {
			groups[key] = append(groups[key], e)
		}
	}
	// A relevant counterexample is part of the evidence for the current check.
	counts := map[string]int{}
	for i := len(keys) - 1; i >= 0; i-- {
		group := groups[keys[i]]
		kind := group[0].Resolution
		if counts[kind] >= harness.AnchorCount {
			continue
		}
		related := history.Related(group)
		related = slices.DeleteFunc(related, func(e Experience) bool { return slices.Contains(f.History, e) })
		raw, err := json.Marshal(slices.Concat(group, related))
		if err != nil {
			return err
		}
		if len(raw) > limit {
			continue
		}
		f.Events = append(f.Events, group...)
		f.History = append(f.History, related...)
		limit -= len(raw)
		counts[kind]++
	}
	return nil
}
