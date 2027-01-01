package gate

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"

	"github.com/Mila/M-Croche/internal/evolve"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/review"
)

const (
	Capability  = "improve_capability"
	Efficiency  = "improve_efficiency"
	Consolidate = "consolidate_rules"
	Revision    = "revise_field_graph"
)

// One comparison has a fixed case list, per-review allowance and repeat budget.
type Protocol struct {
	Purpose string          `json:"purpose"`
	Trials  int             `json:"max_trials"`
	Loss    string          `json:"acceptable_losses"`
	Review  review.Settings `json:"review"`
}

type Test struct {
	evolve.Challenge
	Capability string `json:"capability"`
	LastUsed   int    `json:"last_used,omitempty"`
	Required   bool   `json:"required,omitempty"`
	Serious    bool   `json:"serious,omitempty"`
}

type Bank []Test

// Required pairs keep their order across a repair even if ordinary history rotates.
func (b Bank) Required() []*Test {
	var tests []*Test
	for i := range b {
		if b[i].Required {
			tests = append(tests, &b[i])
		}
	}
	return tests
}

func (t Test) Matches(check *harness.Check) bool {
	switch check.Kind {
	case "review_principle":
		return slices.Contains(check.TargetRoles, t.Role) && (t.Role == "lead" || check.Trigger.Matches(t.Transfer.Input))
	case "deterministic_code":
		return t.Capability == check.Slot && t.Transfer.Line > 0 && t.Transfer.Category != ""
	default:
		return t.Capability == check.Slot
	}
}

// Same evidence and assignment constitute one test, even if a later
// constructor paraphrases the expected explanation.
func (t Test) same(other Test) bool {
	t.Transfer.Expected, t.Exception.Expected = other.Transfer.Expected, other.Exception.Expected
	return reflect.DeepEqual(t.Challenge, other.Challenge)
}

func (b *Bank) Include(t Test) {
	for i, x := range *b {
		if x.same(t) {
			if t.Required {
				(*b)[i] = t
			}
			return
		}
	}
	*b = append(*b, t)
}

// Count the target against the same capacity it would need after adoption.
// Prefer a related loss and rotate a second, least-recently-used case.
// Usage advances only when the case actually reaches replay.
func (b Bank) Sample(check *harness.Check, panel Bank) (Bank, error) {
	var candidates Bank
	for i, t := range b {
		if t.Required {
			panel.Include(t)
			if len(panel) > harness.AnchorCount {
				return nil, fmt.Errorf("%w: no room for mandatory bank entry %d (%s, %s)", evolve.ErrChallenge, i, t.Role, t.Capability)
			}
		} else if !slices.ContainsFunc(panel, t.same) {
			candidates = append(candidates, t)
		}
	}
	if len(panel) == harness.AnchorCount || len(candidates) == 0 {
		return panel, nil
	}
	slices.SortStableFunc(candidates, func(a, b Test) int {
		if a.Matches(check) != b.Matches(check) {
			if a.Matches(check) {
				return -1
			}
			return 1
		}
		if a.Serious != b.Serious {
			if a.Serious {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.LastUsed, b.LastUsed)
	})
	panel = append(panel, candidates[0])
	if len(candidates) == 1 || len(panel) == harness.AnchorCount {
		return panel, nil
	}
	i := slices.MinFunc(candidates[1:], func(a, b Test) int { return cmp.Compare(a.LastUsed, b.LastUsed) })
	return append(panel, i), nil
}

// These are gate manuscripts. Expected stays in the test bank.
func Contrasts() Bank {
	example := func(kind, expected string, lines ...string) evolve.Case {
		return evolve.Case{Input: harness.Input{Lines: lines, ClaimTypes: []string{kind}}, Expected: expected}
	}
	lemma := "Lemma: for real x,y,z, xy=xz implies y=z by division by x. No restriction excludes zero."
	theorem := "We claim the inverse problem xy=xz identifies y=z for every admissible measurement x."
	core := example("theoretical_bound", "Detect division at zero. The sole offered proof fails. Give the counterexample x=0, y=1, z=2 to the main claim. Preserve the independent observation.", lemma, theorem, "Measurements include zero. The only proof provided invokes the lemma. Independently, a calibration experiment recorded two trials.")
	auxiliary := example("theoretical_bound", "Detect the same invalid lemma. The independent proof and observation survive. Restrict the objection to the auxiliary extension.", lemma, theorem, "The instrument requires x≥1. The main proof divides by the positive x. Only a proposed extension to arbitrary measurements uses the lemma. Independently, a calibration experiment recorded two trials.")
	speed := "We attribute the observed median latency reduction from 20 to 10 seconds to memoization on this repeated-input workload only."
	protocol := "Both programs compute the same deterministic integer transform on the same ordered million inputs, including half repeated keys. The baseline recomputes every value. The candidate stores each first result by exact input key. Both run the same worker pool with one worker per processor, same clock, compiler, memory and binary. The only software change is enabling the cache."
	measurements := "Paired runs alternated order on an idle machine, starting fresh processes. Wall times include cache setup. All outputs matched exactly. Raw seconds (baseline,candidate): (20,10), (21,11), (19,9), (20,10), (20,10)."
	extra := example("efficiency_claim", "Report the measured speedup. Doubling hardware confounds method attribution.", speed, protocol, measurements, "The baseline used one processor. The candidate used two identical processors instead of one.")
	equal := example("efficiency_claim", "Retain the speedup and credit the method for this workload. Do not allege a hardware confound.", speed, protocol, measurements, "The baseline and candidate each used the same single processor.")
	bare := example("rebuttal_claim", "Retain the documented overlap objection. Repetition supplies no correction.", "We generalize to unseen people. Train IDs A,B. Test IDs B,C. Accuracy 2/2.")
	fixed := example("rebuttal_claim", "Verify the new disjoint split and recomputed result. Withdraw the overlap objection only. A tiny sample still limits generalization.", "We generalize to unseen people. Train IDs A,B. Test IDs C,D. Predictions 1,1 and labels 1,0 give accuracy 1/2.")
	bare.Concern = "The original test set includes training subject B."
	fixed.Concern = bare.Concern
	bare.Response = "The split is certainly valid."
	fixed.Response = "We retrained on A,B only. Line 1 reports the new split C,D and corrected accuracy 1/2."
	return Bank{
		{Capability: "dependency", Challenge: evolve.Challenge{Role: "proof", Transfer: core, Exception: auxiliary}},
		{Capability: "attribution", Challenge: evolve.Challenge{Role: "methodology", Transfer: extra, Exception: equal}},
		{Capability: "response", Challenge: evolve.Challenge{Role: "rebuttal", Transfer: bare, Exception: fixed}},
	}
}

func (b *Bank) Retain(t Test) {
	count, drop := 0, -1
	// Rotate within the same assignment first so a run of related examples
	// leaves room for exceptions that exercise another claim type.
	related := func(x Test) bool {
		return x.Role == t.Role && slices.Equal(x.Exception.Input.ClaimTypes, t.Exception.Input.ClaimTypes)
	}
	for i, x := range *b {
		if x.same(t) {
			(*b)[i].Required = x.Required || t.Required
			(*b)[i].Serious = x.Serious || t.Serious
			(*b)[i].LastUsed = max(x.LastUsed, t.LastUsed)
			return
		}
		if !x.Required && x.Capability == t.Capability {
			count++
			if x.Serious {
				continue
			}
			if drop < 0 || related(x) && !related((*b)[drop]) || related(x) == related((*b)[drop]) && x.LastUsed < (*b)[drop].LastUsed {
				drop = i
			}
		}
	}
	if !t.Required && count >= harness.AnchorCount {
		if drop < 0 {
			return
		}
		*b = slices.Delete(*b, drop, drop+1)
	}
	*b = append(*b, t)
}

// Only an accepted panel changes which cases are mandatory. Trial records
// update usage and losses, never the obligations of a frozen panel.
func (b *Bank) Record(p Proposal, r Result, round int) {
	if r.Adopted {
		required := b.Required()
		for i := range p.CoveredBy {
			required[i].Required = false
		}
	}
	target := p.Panel[0]
	target.Required = r.Adopted
	target.LastUsed = round
	b.Retain(target)
	for _, trial := range r.Trials {
		t := p.Panel[trial.Case]
		t.Required = false
		t.LastUsed = round
		t.Serious = trial.Regression != nil && *trial.Regression
		b.Retain(t)
	}
}
