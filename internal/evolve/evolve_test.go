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

func TestSanitize(t *testing.T) {
	p := paper.Bundle{ID: "privatepaper", Attachments: []paper.Attachment{{Text: "feature,cohort_name\nplatinum,X987"}}}
	got := Sanitize([]review.Friction{
		{Kind: "expensive_discovery", Category: "numeric", Summary: "paper-431 by Jane Doe (University of Somewhere), /tmp/private.tsv, privatepaper 2027-01-01 feature platinum cohort_name X987 'raw' column customid. reported ratio exceeds upper bound. labels: reject"},
		{Kind: "tool_failure", Category: "verification", Summary: "unknown attachment"},
		{Kind: "secret", Category: "numeric"},
	}, p)
	if len(got) != 2 || !strings.Contains(got[0].Summary, "ratio exceeds upper bound") || got[1].Category != "verification" || got[1].Kind != "tool_failure" || got[1].Summary != "unknown attachment" {
		t.Fatal(got)
	}
	for _, literal := range strings.Fields("431 Jane Doe University Somewhere tmp private 2027 feature platinum cohort_name X987 raw customid reject") {
		if strings.Contains(got[0].Summary, literal) {
			t.Fatal(got)
		}
	}
}

func TestTechnicalTerms(t *testing.T) {
	got := Sanitize([]review.Friction{{Kind: "panel_disagreement", Category: "numeric", Summary: "CSV NaN p-value F1 /var/secret.csv alice_id 2020-04-03 0.41 Ada Wong ada wong university of alpine author: redacted"}}, paper.Bundle{Authors: []string{"Ada Wong"}, Institutions: []string{"University of Alpine"}})
	if len(got) != 1 || got[0].Summary != "csv nan p-value f1" {
		t.Fatal(got)
	}
}

func TestActiveContracts(t *testing.T) {
	active := harness.Check{CheckManifest: harness.CheckManifest{ID: "align", Kind: "review_principle", Status: "active", Slot: "code_align", Instruction: "Compare assumptions. Author: private", Trigger: harness.Trigger{Pattern: "private"}, Tests: harness.Pack{Positive: harness.Input{Lines: []string{"private"}}}}, Files: map[string]string{"run.py": "private"}}
	retired := active
	retired.Status, retired.ID = "retired", "private"
	f := NewFeedback(harness.Version{Checks: []harness.Check{active, retired}}, nil, nil)
	b, err := json.Marshal(f)
	if err != nil || strings.Contains(string(b), "private") || f.Capacity != 3 || len(f.Active) != 1 || f.Active[0] != (Contract{"align", "review_principle", "code_align", "Compare assumptions."}) {
		t.Fatal(string(b), err)
	}
}

func TestIndependentTransferDiagnosis(t *testing.T) {
	p := paper.Bundle{ID: "privatepaper"}
	a := review.Artifact{Support: []review.Support{{Kind: "independent_confirmation", Check: "checked time order", Scope: "one cohort"}}, Coverage: []review.Coverage{{Status: "partial", Check: "remaining cohorts unavailable"}}, Verification: []review.Decision{{Outcome: "disproved", Reason: "privatepaper predicts later visits for known patients"}, {Outcome: "failed", Reason: "permission denied"}}}
	lessons := Lessons(a, p)
	if len(lessons) != 4 || lessons[0].Kind != "independent_confirmation" || lessons[1].Kind != "coverage_partial" || lessons[2].Kind != "disproved" || lessons[3].Kind != "failed" {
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
	bank, err := Construct(t.Context(), c, lessons, &usage)
	if err != nil || bank.Exception.Expected != "valid longitudinal design" {
		t.Fatal(bank, err)
	}
	if _, _, err := Propose(t.Context(), c, map[string]string{"evolver": Prompt}, Feedback{Events: lessons}, "repair the scope"); err != nil {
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
	if !strings.Contains(core[0].Summary, "sole recovery proof fails") || !strings.Contains(aux[0].Summary, "independent proof of recovery") {
		t.Fatal(core, aux)
	}
	for _, lesson := range append(core, aux...) {
		for _, term := range []string{"blindstudy", "private", "reject", "score", "labels"} {
			if strings.Contains(lesson.Summary, term) {
				t.Fatal(lesson)
			}
		}
		for _, term := range []string{"proof verified", "operator is singular", "provisional synthesis"} {
			if !strings.Contains(lesson.Summary, term) {
				t.Fatal(lesson)
			}
		}
	}
}
func TestMemoryPreservesExceptions(t *testing.T) {
	var memory Memory
	valid := review.Friction{Kind: "disproved", Category: "data_split", Summary: "returning users are the intended population"}
	failed := review.Friction{Kind: "proposal_outcome", Category: "data_split", Summary: "requiring disjoint users changes the question"}
	memory.Retain(valid, failed)
	for i := range 50 {
		e := review.Friction{Kind: "unresolved", Category: "data_split", Summary: fmt.Sprintf("overlap in cohort %d", i)}
		memory.Retain(e, e)
	}
	related := memory.Related([]review.Friction{{Kind: "capability_gap", Category: "data_split"}})
	if len(memory) > harness.AnchorCount || len(related) != 3 || !slices.Contains(related, valid) || !slices.Contains(related, failed) {
		t.Fatal(memory, related)
	}
}
