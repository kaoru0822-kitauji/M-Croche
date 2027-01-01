package evolve

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

func TestCompleteExperience(t *testing.T) {
	p := paper.Bundle{ID: "privatepaper", Title: "Private title", Authors: []string{"Ada Wong"}, Institutions: []string{"University of Alpine"}, Attachments: []paper.Attachment{{Name: "raw.csv", Text: "patient_code,cohort_name\n123,X987"}}}
	a := review.Artifact{Claims: review.ClaimMap{{Statement: "No change in controls", Type: "data_protocol"}}, PriorIDs: []string{"external-id"}, Verification: []review.Decision{
		{Core: 1, Claim: "privatepaper Ada Wong external-id", Question: "Is there leakage?", Outcome: "disproved", Reason: "No. Returning users are intended. Only future visits are held out."},
		{Core: 1, Claim: "Private title, University of Alpine, raw.csv, cohort_name", Outcome: "unresolved", Reason: "No independent primary evidence check. CSV NaN p-value F1 ≤ 0.41. labels: reject"},
	}, Friction: []review.Friction{{Kind: "unresolved_concern", Summary: "unsupported allegation"}}}
	x := Lessons(a, p)
	b, _ := json.Marshal(x)
	for _, secret := range []string{"privatepaper", "Ada Wong", "external-id", "Private title", "University of Alpine", "raw.csv", "cohort_name", "reject", "unsupported allegation"} {
		if strings.Contains(string(b), secret) {
			t.Fatal(string(b))
		}
	}
	if len(x) != 2 || x[0].Investigation != "Is there leakage?" || x[0].Evidence != a.Verification[0].Reason || x[0].Resolution != "disproved" || !strings.Contains(x[1].Evidence, "No independent primary evidence check. CSV NaN p-value F1 ≤ 0.41.") {
		t.Fatal(x)
	}
}

func TestActiveContracts(t *testing.T) {
	active := harness.Check{CheckManifest: harness.CheckManifest{ID: "align", Kind: "review_principle", Status: "active", Slot: "code_align", Instruction: "Compare assumptions. Author: private", Trigger: harness.Trigger{Pattern: "private"}, Tests: harness.Pack{Positive: harness.Input{Lines: []string{"private"}}}}, Files: map[string]string{"run.py": "private"}}
	retired := active
	retired.Status, retired.ID = "retired", "private"
	f := NewFeedback(harness.Version{Checks: []harness.Check{active, retired}}, nil)
	b, err := json.Marshal(f)
	if err != nil || strings.Contains(string(b), "private") || f.Capacity != 3 || len(f.Active) != 1 || f.Active[0].ID != "align" || !strings.Contains(f.Active[0].Instruction, "Compare assumptions.") {
		t.Fatal(string(b), err)
	}
}

func TestIndependentTransferDiagnosis(t *testing.T) {
	p := paper.Bundle{ID: "privatepaper"}
	a := review.Artifact{Support: []review.Support{{Kind: "independent_confirmation", Check: "checked time order", Scope: "one cohort"}}, Coverage: []review.Coverage{{Status: "partial", Check: "remaining cohorts unavailable"}}, Verification: []review.Decision{{Outcome: "disproved", Reason: "privatepaper predicts later visits for known patients"}, {Outcome: "failed", Reason: "permission denied"}}}
	lessons := Lessons(a, p)
	if len(lessons) != 4 || lessons[0].Resolution != "disproved" || lessons[1].Resolution != "failed" || lessons[2].Resolution != "independent_confirmation" || lessons[3].Resolution != "coverage_partial" {
		t.Fatal(lessons)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		in := req.Messages[1].Content
		if strings.Contains(in, "privatepaper") || !strings.Contains(in, "known patients") {
			t.Error("lost or unsanitized diagnosis")
		}
		answer := `{"role":"methodology","transfer":{"input":{"paper_lines":["shared users, unseen-user target"],"claim_types":["data_protocol"]},"expected":"overlap invalidates transfer"},"exception":{"input":{"paper_lines":["future choices for returning users"],"claim_types":["data_protocol"]},"expected":"valid longitudinal design"}}`
		if req.Messages[0].Content == construct && (strings.Contains(in, "methodology") || !strings.Contains(construct, "Audit mathematical deductions")) {
			t.Error("constructor lacks online proof responsibilities")
		}
		if req.Messages[0].Content != construct {
			if strings.Contains(in, "returning users") || strings.Contains(in, "longitudinal") {
				t.Error("test leaked")
			}
			answer = `{"kind":"none"}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	var usage llm.Usage
	bank, err := Construct(t.Context(), c, lessons[0], nil, nil, &usage)
	if err != nil || bank.Exception.Expected != "valid longitudinal design" {
		t.Fatal(bank, err)
	}
	if _, err := (Feedback{Events: lessons}).Propose(t.Context(), c, harness.Version{Prompts: map[string]string{"evolver": Prompt}}, "repair the scope", &usage); err != nil {
		t.Fatal(err)
	}
}

func TestDependencyLessons(t *testing.T) {
	p := paper.Bundle{ID: "blindstudy", Title: "a private manuscript"}
	a := review.Artifact{Claims: review.ClaimMap{{Statement: "recovery requires an inverse"}}, Findings: []harness.Finding{{ID: "F1", Reviewer: "Proof", Status: "verified", Claim: "lemma assumes invertibility", Core: 1, Evidence: "the operator is singular", Category: "math"}}, Basis: "blindstudy a private manuscript labels: reject. score: 2.", Uses: map[string][]string{"F1": {"rationales/0"}}, Synthesis: &review.Synthesis{Consequences: []review.Consequence{{Finding: "F1", Lost: review.Rationale{Reason: "sole recovery proof fails"}, Survives: review.Rationale{Reason: "only the measurement"}}}, Rationales: []review.Rationale{{Reason: "a necessary premise fails", CitedIDs: []string{"F1"}}}}}
	core := Lessons(a, p)
	a.Synthesis.Consequences[0].Lost.Reason = "only auxiliary extension"
	a.Synthesis.Consequences[0].Survives.Reason = "independent proof of recovery"
	aux := Lessons(a, p)
	if !strings.Contains(core[0].Consequence, "sole recovery proof fails") || !strings.Contains(aux[0].Consequence, "independent proof of recovery") {
		t.Fatal(core, aux)
	}
	if core[0].Evidence != "the operator is singular" || aux[0].Resolution != "verified" {
		t.Fatal(core, aux)
	}
}

func TestMemoryPreservesExceptions(t *testing.T) {
	var memory Memory
	valid := Experience{Resolution: "disproved", Category: "data_split", Observation: "overlap", Evidence: "returning users are the target"}
	other := valid
	other.Evidence = "same user IDs in different namespaces"
	memory.Retain(valid, other)
	for i := range 50 {
		e := Experience{Resolution: "unresolved", Category: "other", Observation: fmt.Sprintf("case %d", i)}
		memory.Retain(e, e)
	}
	related := memory.Related(Memory{{Category: "data_split"}})
	if len(memory) != harness.AnchorCount+2 || !slices.Contains(related, valid) || !slices.Contains(related, other) {
		t.Fatal(memory, related)
	}
}

func TestProvisionalDecision(t *testing.T) {
	p := paper.Bundle{ID: "case-id", Authors: []string{"Ada Wong"}}
	a := review.Artifact{Claims: review.ClaimMap{{Statement: "inference requires the bound"}, {Statement: "extra timing result"}}, Verification: []review.Decision{{Claim: "missing data", Outcome: "unresolved"}}, Basis: "Ada Wong case-id. No bound on variance. labels: negative", Unassessed: []int{1}, SynthesisError: review.ErrWithheld.Error()}
	central := Lessons(a, p)
	a.Basis = "No timing data for the appendix."
	a.Unassessed = []int{2}
	side := Lessons(a, p)
	a.Basis = ""
	a.Unassessed = nil
	a.SynthesisError = "private transport diagnostic"
	failed := Lessons(a, p)
	if central[0] != side[0] || central[0] != failed[0] || central[1].Resolution != "withheld" || !strings.Contains(central[1].Evidence, "No bound") || !strings.Contains(central[1].Consequence, "requires the bound") || !strings.Contains(side[1].Evidence, "timing") || !strings.Contains(side[1].Consequence, "extra timing") || failed[1].Resolution != "synthesis_failed" {
		t.Fatal(central, side, failed)
	}
	const measurement = "overall 95.2% accuracy (95% CI 91.4–97.8) did not replicate in 3/5 cohorts."
	a.Synthesis = &review.Synthesis{Summary: measurement, Scores: review.Scores{Overall: 4, Recommendation: "Weak Reject"}}
	a.SynthesisError = ""
	payload, err := json.Marshal(Feedback{Events: slices.Concat(central, failed, Lessons(a, p))})
	raw := string(payload)
	if err != nil || !strings.Contains(raw, measurement) {
		t.Fatal(err, raw)
	}
	for _, s := range []string{"case-id", "Ada Wong", "negative", "Weak Reject", `"overall"`, "private transport"} {
		if strings.Contains(raw, s) {
			t.Fatal(raw)
		}
	}
}

func TestProposalSelection(t *testing.T) {
	refuted := Experience{Category: "data_protocol", Observation: "overlap", Resolution: "disproved", Evidence: "within-subject target"}
	m := Memory{refuted}
	for i := range harness.AnchorCount {
		m.Retain(Experience{Category: "math", Observation: fmt.Sprint(i), Resolution: "proposal_outcome"})
	}
	check := Experience{Category: "data_protocol", Observation: "linked visits", Investigation: "check time order", Resolution: "specialist_check", Evidence: "held out later visits"}
	f := Feedback{Events: slices.Repeat(Memory{check}, 1000)}
	expert := check
	expert.Source = "independent expert"
	expert.Resolution = "expert_correction"
	expert.Evidence = "some follow-up dates overlap"
	f.Events = append(f.Events, expert)
	if err := f.Select(&m, 2048); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.Events, Memory{check, expert}) || !slices.Equal(f.History, Memory{refuted}) {
		t.Fatal(f)
	}
	tiny := Feedback{Events: Memory{check, expert}}
	if err := tiny.Select(&m, 300); err != nil || len(tiny.Events) != 0 {
		t.Fatal(err, tiny)
	}
}
