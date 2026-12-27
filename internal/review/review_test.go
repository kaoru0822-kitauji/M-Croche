package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

func TestPanelDisagreement(t *testing.T) {
	a := Artifact{}
	f := harness.Finding{Category: "math", Claim: "Consistency", Lines: []int{3, 4}, Status: "verified"}
	merge(&a, f)
	f.Lines = []int{4}
	f.Claim = "same claim paraphrased"
	merge(&a, f)
	f.Status = "refuted"
	merge(&a, f)
	if len(a.Findings) != 1 || a.Findings[0].Status != "verified" || len(a.Friction) != 1 || a.Friction[0].Kind != "panel_disagreement" {
		t.Fatal(a)
	}
}

func TestMergeDistinctCategories(t *testing.T) {
	var a Artifact
	f := harness.Finding{Category: "math", Claim: "Reported estimate", Lines: []int{2}, Status: "unresolved"}
	merge(&a, f)
	f.Category = "code_align"
	f.Status, f.EvidenceType = "verified", "code_rerun"
	merge(&a, f)
	if len(a.Findings) != 2 || len(a.Friction) != 0 || a.Findings[1].Category != "code_align" {
		t.Fatal(a)
	}
	f.Lines = []int{7}
	f.Status, f.EvidenceType = "unresolved", "quote"
	merge(&a, f)
	f.Category = "math"
	f.Status, f.CheckID = "verified", "numeric-check"
	merge(&a, f)
	if len(a.Findings) != 2 || len(a.Friction) != 2 || a.Findings[0].CheckID != f.CheckID || a.Findings[1].EvidenceType != "code_rerun" || a.Findings[1].Status != "verified" {
		t.Fatal(a)
	}
}

func TestSpecialistToolTurns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Messages[0].Content == mapPrompt {
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, `{"claims":[{"statement":"Claim","claim_type":"other","priority_targets":["evidence"],"load_bearing_premises":["one","two"]}]}`)
			return
		}
		if strings.HasPrefix(req.Messages[0].Content, challenge) {
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, `{"outcome":"disproved","reason":"Appendix addresses claim"}`)
			return
		}
		n := len(req.Messages)
		if n <= 2*SpecialistRounds {
			if !strings.Contains(string(req.Tools), "query_graph") || !strings.Contains(string(req.Tools), "search_text") {
				t.Error("missing read-only tools")
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"%d","type":"function","function":{"name":"search_text","arguments":"{\"q\":\"claim\"}"}}]}}]}`, n)
			return
		}
		if n != 2*SpecialistRounds+3 || len(req.Tools) != 0 {
			t.Error("expected final JSON-only turn")
		}
		answer := `{"findings":[]}`
		if strings.HasPrefix(req.Messages[0].Content, "Proof reviewer") {
			answer = `{"findings":[{"category":"math","severity":"major","line_refs":[1],"claim":"Claim","evidence_type":"quote","evidence":"possible gap","status":"verified"}]}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	version := harness.Version{Checks: []harness.Check{
		{CheckManifest: harness.CheckManifest{ID: "matched-rule", Kind: "llm_rule", Status: "active", Instruction: "Check claims.", Trigger: harness.Trigger{Pattern: "(?i)claim"}, Timeout: 5}},
		{CheckManifest: harness.CheckManifest{ID: "skipped-rule", Kind: "llm_rule", Status: "active", Instruction: "Check proofs.", Trigger: harness.Trigger{Pattern: "(?i)theorem"}, Timeout: 5}},
	}}
	lines := make([]string, 16)
	lines[0], lines[15] = "Claim", "late evidence"
	members, err := NewPanel("verifier=judge@high", "auto", "low")
	if err != nil {
		t.Fatal(err)
	}
	a, traces, err := Run(t.Context(), client, paper.Bundle{Lines: lines}, version, nil, members)
	if err != nil || len(traces) != 6 || len(a.Claims) != 1 || traces[4].Specialist != "Methodology" || !strings.Contains(traces[4].Messages[1].Content, `"load_bearing_premises":["one","two"]`) || len(a.Friction) != 0 {
		t.Fatal(err, a)
	}
	if a.Stats["matched-rule"].Triggers != 1 || a.Stats["matched-rule"].Skipped != 0 || a.Stats["skipped-rule"].Triggers != 0 || a.Stats["skipped-rule"].Skipped != 1 {
		t.Fatalf("unexpected llm_rule stats: %+v", a.Stats)
	}
	if !strings.Contains(traces[1].Messages[0].Content, "citation, novelty") || strings.Contains(traces[1].Messages[0].Content, "experimental_design") {
		t.Fatal("literature assignment overlaps design")
	}
	if tr := traces[5]; tr.Specialist != "Verifier" || tr.Model != "judge" || tr.Effort != "high" {
		t.Fatal("verifier routing", tr.Model, tr.Effort)
	}
	for i, tr := range traces[1:5] {
		if tr.Specialist != []string{"Literature", "Proof", "Code-Forensics", "Methodology"}[i] || strings.Contains(tr.Messages[1].Content, "late evidence") {
			t.Fatal("unexpected role or full text in prompt", tr.Specialist)
		}
		if len(tr.Messages) != 2*SpecialistRounds+4 || tr.Messages[3].Role != "tool" || tr.Messages[5].Content != "1: Claim\n" {
			t.Error(tr)
		}
	}
}

func TestImpactBeforeFindingIDs(t *testing.T) {
	a := Artifact{Claims: ClaimMap{{Statement: "test"}}, Findings: []harness.Finding{
		{Status: "verified", Severity: "minor", Track: L1, CheckID: "format"},
		{Status: "unresolved", Severity: "major", Track: L1},
		{Status: "verified", Severity: "minor", Track: L2, Core: 1},
		{Status: "verified", Severity: "major", Track: L2, Core: 1},
		{Status: "verified", Severity: "major", Track: L1},
	}}
	a.orderFindings()
	a.indexAnchors(paper.Bundle{})
	for i, want := range []Impact{Breaker, Breaker, Concern, Unresolved, Minor} {
		if f := a.Findings[i]; a.Impact(f) != want || f.ID != fmt.Sprintf("F%d", i+1) {
			t.Fatal(a.Findings)
		}
	}
	if a.Findings[0].Track != L2 {
		t.Error("unstable tie")
	}
}
