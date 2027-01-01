package gate

import (
	"reflect"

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
	Serious    bool   `json:"serious,omitempty"`
}

type Bank []Test

// Preserve every serious failure and rotate through the remaining contracts
// independently within each capability, including those of retired checks.
func (b Bank) Sample(round int) []Test {
	var panel []Test
	groups := map[string][]Test{}
	var keys []string
	for _, test := range b {
		if test.Serious {
			panel = append(panel, test)
			continue
		}
		if groups[test.Capability] == nil {
			keys = append(keys, test.Capability)
		}
		groups[test.Capability] = append(groups[test.Capability], test)
	}
	for _, key := range keys {
		items := groups[key]
		panel = append(panel, items[round%len(items)])
	}
	return panel
}

// These are gate manuscripts. Only the independent comparison sees Expected.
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
	for i, x := range *b {
		if reflect.DeepEqual(x.Challenge, t.Challenge) {
			if t.Serious {
				(*b)[i].Serious = true
			}
			return
		}
	}
	*b = append(*b, t)
}
