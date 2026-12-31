package review

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
)

func (s session) verify(ctx context.Context, client *llm.Client, a *Artifact, traces *[]Trace, brief string) error {
	v, err := s.newVerifier(ctx, client, a.Claims, brief)
	if err != nil {
		return err
	}
	v.submit(a.Findings)
	return v.finish(a, traces)
}

func TestSkepticalVerification(t *testing.T) {
	p := paper.Bundle{Lines: []string{"The treatment improved accuracy.", "Appendix", "Ablation results are reported here."}, Sections: []paper.Section{{Title: "Appendix", Start: 2, End: 3}}}
	p.Lines = append(p.Lines, make([]string, 15)...)
	p.Lines = append(p.Lines, "unrelated appendix")
	s := session{p: p}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(req.Messages[1].Content, "unrelated appendix") {
			t.Error("verifier received full manuscript")
		}
		if len(req.Messages) == 2 {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call","type":"function","function":{"name":"search_text","arguments":"{\"q\":\"ablation\"}"}}]}}]}`)
			return
		}
		if !strings.Contains(req.Messages[3].Content, "3: Ablation") {
			t.Error("missing appendix")
		}
		outcome := "disproved"
		if strings.Contains(req.Messages[1].Content, "uncertain effect") {
			outcome = "unresolved"
		}
		if strings.Contains(req.Messages[1].Content, "obscure convention") {
			outcome = "clarity"
		}
		impact := ""
		if outcome == "unresolved" {
			impact = "substantive"
		}
		answer := fmt.Sprintf(`{"outcome":%q,"impact":%q,"reason":"Appendix L3"}`, outcome, impact)
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	f := harness.Finding{Claim: "improved  accuracy", Status: "verified", Category: "math", Lines: []int{1}, Evidence: "no ablation"}
	a := Artifact{Findings: []harness.Finding{f}}
	f.Evidence = "uncertain effect"
	a.Findings = append(a.Findings, f)
	f.Evidence = "obscure convention"
	a.Findings = append(a.Findings, f)
	f.Impact = "fatal"
	a.Findings = append(a.Findings, f)
	f.Claim = "fabricated"
	a.Findings = append(a.Findings, f)
	f.Lines = []int{4}
	a.Findings = append(a.Findings, f)
	f.CheckID = "builtin"
	f.Claim, f.Lines = "Appendix", []int{2}
	a.Findings = append(a.Findings, f)
	f.Status = "refuted"
	a.Findings = append(a.Findings, f)
	var traces []Trace
	if err := s.verify(t.Context(), client, &a, &traces, a.evidence(s.brief())); err != nil {
		t.Fatal(err)
	}
	if len(a.Findings) != 2 || a.Findings[0].Impact != "" || a.Findings[0].Evidence != "Appendix L3" || a.Findings[0].Status != "unresolved" || a.Findings[1].CheckID != "builtin" || len(a.Clarity) != 1 || a.Clarity[0].Evidence != "Appendix L3" || a.Clarity[0].Impact != "" || len(traces) != 4 || a.Online.Calls != 8 || len(a.Verification) != 6 || a.Verification[0].Outcome != "disproved" {
		t.Fatal(a, traces)
	}
}

func TestPythonAndNavigation(t *testing.T) {
	s := session{files: map[string]string{"code/calc.py": "result=4", "table.tsv": "x\n3"}, p: paper.Bundle{Lines: []string{"Title", strings.Repeat("A", 9000), "End note"}, Sections: []paper.Section{{Title: "Appendix", Start: 3, End: 3}}}}
	var call llm.Call
	call.Function.Name = "read_section"
	call.Function.Arguments = `{"title":"Appendix"}`
	text, _, err := s.tool(t.Context(), call)
	if err != nil || text != "3: End note\n" || strings.Contains(s.brief(), strings.Repeat("A", 4000)) {
		t.Fatal(err, text)
	}
	call.Function.Name = "run_python"
	call.Function.Arguments = `{"code":"import sys;sys.path.insert(0,'code');import calc;print(calc.result+int(open('table.tsv').readlines()[1]))"}`
	if _, _, err := s.tool(t.Context(), call); err == nil {
		t.Fatal("literature executed Python")
	}
	s.python = true
	text, _, err = s.tool(t.Context(), call)
	if err != nil || text != "7\n" {
		t.Fatal(text, err)
	}
}

func TestExecutedDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Messages) == 2 {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"calc","type":"function","function":{"name":"run_python","arguments":"{\"code\":\"assert 3+4==7\"}"}}]}}]}`)
			return
		}
		if req.Messages[3].Content != "" {
			t.Error("missing computation")
		}
		answer := `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[{"category":"math","line_refs":[1],"claim":"3+4=6","severity":"major","evidence":"sum is seven","evidence_type":"code_rerun","status":"verified"}]}`
		if strings.Contains(req.Messages[0].Content, "skeptical verifier") {
			answer = `{"outcome":"verified","impact":"substantive","remaining_failure":"The reported total is unsupported.","reason":"The recomputation contradicts line 1."}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	s := session{p: paper.Bundle{Lines: []string{"3+4=6"}}, python: true}
	a, _, err := s.specialist(t.Context(), client, "Proof", s.brief(), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	var traces []Trace
	if err := s.verify(t.Context(), client, &a, &traces, s.brief()); err != nil {
		t.Fatal(err)
	}
	if len(a.Findings) != 1 || a.Findings[0].EvidenceType != "code_rerun" || a.Findings[0].Status != "verified" || len(a.Friction) != 1 || a.Friction[0].Kind != "expensive_discovery" {
		t.Fatal(a)
	}
}

func TestAnchoredPDFLineWrapAndSuperscript(t *testing.T) {
	lines := []string{
		"step-specific memory tokens during decoding. Given a token",
		"budget k in K+ (e.g., {4, 8, 16}), we select the first k latent",
		"(s)",
		"vectors from the chosen memory set, denoted Z1:k .",
		"Backbone architectures. Tab. A3 summarizes the key hyper-",
		"parameters of the two backbone MLLMs",
		"used in our main experiments.",
	}
	// Floating superscript on line 3 plus wrap onto line 1.
	f1 := harness.Finding{
		Lines: []int{2, 4},
		Claim: "Given a token budget k in K+ (e.g., {4, 8, 16}), we select the first k latent vectors from the chosen memory set, denoted Z1:k .",
	}
	if !anchored(f1, lines) {
		t.Fatal("expected floating superscript + line wrap to anchor")
	}
	// Hyphenated wrap + trailing line 7 outside cited [5, 6].
	f2 := harness.Finding{
		Lines: []int{5, 6},
		Claim: "Backbone architectures. Tab. A3 summarizes the key hyperparameters of the two backbone MLLMs used in our main experiments.",
	}
	if !anchored(f2, lines) {
		t.Fatal("expected hyphenated multi-line wrap to anchor")
	}
	// Fabricated or out-of-bounds claims must still be rejected.
	if anchored(harness.Finding{Lines: []int{2}, Claim: "fabricated theorem statement"}, lines) {
		t.Fatal("accepted fabricated claim")
	}
	if anchored(harness.Finding{Lines: []int{99}, Claim: "Given a token"}, lines) {
		t.Fatal("accepted out-of-bounds line")
	}
}

func TestVerifierBoundedConcurrency(t *testing.T) {
	t.Setenv("MCROCHE_VERIFIER_CONCURRENCY", "")
	ready := make(chan struct{})
	var inFlight, maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur == 12 {
			select {
			case <-ready:
			default:
				close(ready)
			}
		}
		select {
		case <-ready:
		case <-time.After(3 * time.Second):
			t.Error("expected 12 concurrent verifiers")
		}
		inFlight.Add(-1)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"outcome\":\"unresolved\",\"impact\":\"substantive\",\"reason\":\"checked\"}"}}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	lines := make([]string, 15)
	var findings []harness.Finding
	for i := range lines {
		lines[i] = fmt.Sprintf("Claim number %d", i+1)
		findings = append(findings, harness.Finding{Claim: lines[i], Status: "verified", Category: "math", Lines: []int{i + 1}, Evidence: "e"})
	}
	s := session{p: paper.Bundle{Lines: lines}}
	a := Artifact{Findings: findings}
	var traces []Trace
	if err := s.verify(t.Context(), client, &a, &traces, s.brief()); err != nil {
		t.Fatal(err)
	}
	if len(a.Findings) != len(lines) || len(traces) != len(lines) || maxInFlight.Load() != 12 {
		t.Fatalf("unexpected concurrency result: findings=%d traces=%d maxInFlight=%d", len(a.Findings), len(traces), maxInFlight.Load())
	}
	for i, f := range a.Findings {
		if f.Claim != lines[i] {
			t.Fatalf("order lost at %d: %q", i, f.Claim)
		}
	}
}

func TestVerificationTracks(t *testing.T) {
	claims := ClaimMap{{Statement: "signal generalizes"}}
	f := harness.Finding{Category: "math", Status: "verified", Counterexample: true}
	d := Decision{Outcome: "verified"}
	d.adjudicate(f, claims, 1, true, false, false)
	if d.Outcome != "unresolved" || d.Track != L1 {
		t.Fatal(d)
	}
	d.Outcome = "verified"
	d.adjudicate(f, claims, 1, true, true, true)
	if d.Outcome != "verified" {
		t.Fatal("exploratory Lean run affected non-Lean evidence")
	}
	f.EvidenceType = "lean"
	d.adjudicate(f, claims, 1, true, true, true)
	if d.Outcome != "unresolved" {
		t.Fatal("accepted unchecked theorem")
	}
	d.Outcome, d.Fidelity = "verified", "equivalent"
	d.adjudicate(f, claims, 1, true, true, true)
	if d.Outcome != "verified" {
		t.Fatal(d)
	}
	d = Decision{Outcome: "verified", Unaddressed: true}
	d.adjudicate(harness.Finding{Category: "methodology", Core: 1}, claims, 1, true, false, false)
	if d.Outcome != "verified" || d.Core != 1 {
		t.Fatal(d)
	}
	f.EvidenceType = "quote"
	f.Category, f.Counterexample = "experimental_design", false
	for _, test := range []struct {
		core        int
		unaddressed bool
		want        string
	}{{0, true, "disproved"}, {2, true, "disproved"}, {1, false, "disproved"}, {1, true, "verified"}} {
		d = Decision{Outcome: "verified", Core: test.core, Unaddressed: test.unaddressed}
		d.adjudicate(f, claims, 1, true, false, false)
		if d.Track != L2 || d.Outcome != test.want {
			t.Fatal(test, d)
		}
	}
}

func TestAnchoredForwardSpan(t *testing.T) {
	lines := []string{"An estimate using", "paired measure-", "ments of sensor3", "and the (a , b )", "coordinates in group3-8B", "was 4.5 units."}
	claim := "An estimate using paired measurements of sensor3 and the (a, b) coordinates in group38B was 4.5 units."
	f := harness.Finding{Claim: claim, Lines: []int{1}}
	if !anchored(f, lines) {
		t.Fatal("starting line should anchor entire wrapped quote")
	}
	f.Lines = []int{5}
	if !anchored(f, lines) {
		t.Fatal("quote starts before cited line")
	}
	f.Lines = []int{1}
	lines[4] = "coordinates in group38B"
	f.Claim = strings.ReplaceAll(claim, "group38B", "group3-8B")
	if !anchored(f, lines) {
		t.Fatal("elided hyphen in source")
	}
	if !anchored(harness.Finding{Claim: "optimization", Lines: []int{1}}, []string{"opti\u00admization"}) {
		t.Fatal("soft hyphen should be ignored during anchoring")
	}
	for _, bad := range []string{strings.ReplaceAll(claim, "4.5", "45"), strings.ReplaceAll(claim, "paired", "independent"), strings.ReplaceAll(claim, "sensor3", "sensor"), "group38B was 4.5 units."} {
		f.Claim = bad
		if anchored(f, lines) {
			t.Errorf("accepted %q", bad)
		}
	}
	f.Claim = claim
	f.Lines = []int{1, 7}
	if anchored(f, lines) {
		t.Fatal("accepted mixed valid and invalid references")
	}
}

func TestIndependentConfirmation(t *testing.T) {
	for _, tc := range []struct {
		category, evidence       string
		python, witness, needRun bool
	}{
		{"citation", "code_rerun", false, true, false},
		{"novelty", "quote", false, true, false},
		{"code_align", "quote", true, true, false},
		{"code_align", "code_rerun", true, false, true},
		{"math", "quote", true, false, false},
		{"numeric", "quote", true, true, true},
		{"experimental_design", "quote", true, true, false},
	} {
		f := harness.Finding{Category: tc.category, Status: "unresolved", EvidenceType: tc.evidence}
		for _, steps := range []int{0, 1} {
			d := Decision{Outcome: "verified", Counterexample: tc.witness, Core: 1, Unaddressed: true}
			d.adjudicate(f, ClaimMap{{}}, steps, tc.python, false, false)
			if (d.Outcome == "verified") != (steps > 0 && !tc.needRun) || strings.Contains(d.Reason, "Missing independent execution") != (steps > 0 && tc.needRun) {
				t.Fatal(tc, d)
			}
		}
	}
}

func TestVerifiedImpactMerge(t *testing.T) {
	s := session{p: paper.Bundle{Lines: []string{"The estimate uses all observations."}}}
	a := Artifact{Claims: ClaimMap{{Statement: "Estimate"}}, Findings: []harness.Finding{
		{Category: "math", Claim: "estimate uses all", Lines: []int{1}},
		{Category: "numeric", Claim: "uses all observations", Lines: []int{1}},
	}}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Messages) == 2 {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"read","type":"function","function":{"name":"read_lines","arguments":"{}"}}]}}]}`)
			return
		}
		impact := "localized_fixable"
		if strings.Contains(req.Messages[1].Content, `"category":"numeric"`) {
			impact = "fatal"
			if len(req.Messages) == 4 {
				impact = "unknown"
			}
		}
		remaining := ""
		if impact == "fatal" {
			remaining = "The estimate cannot be recovered."
		}
		answer := fmt.Sprintf(`{"outcome":"verified","reason":"checked","remaining_failure":%q,"claim_id":1,"impact":%q}`, remaining, impact)
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	})
	var traces []Trace
	if err := s.verify(t.Context(), client, &a, &traces, s.brief()); err != nil {
		t.Fatal(err)
	}
	if len(a.Verification) != 2 || a.Verification[0].Impact != "localized_fixable" || a.Verification[1].Impact != "fatal" || a.Online.Calls != 5 {
		t.Fatal(a.Verification, a.Online)
	}
	if len(a.Findings) != 1 || a.Findings[0].Impact != "fatal" || a.Findings[0].Severity != "major" || a.Findings[0].Category != "numeric" || a.Findings[0].Core != 1 {
		t.Fatal(a.Findings)
	}
}

func TestVerifierBudgetAndLocalizedSeverity(t *testing.T) {
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Tools json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Tools) > 0 {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"read","type":"function","function":{"name":"read_lines","arguments":"{}"}}]}}]}`)
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, `{"outcome":"verified","reason":"Local typo","impact":"localized_fixable"}`)
	})
	s := session{p: paper.Bundle{Lines: []string{"Claim"}}}
	a := Artifact{Findings: []harness.Finding{{Category: "math", Claim: "Claim", Lines: []int{1}, Severity: "major", Status: "verified"}}}
	var traces []Trace
	if err := s.verify(t.Context(), client, &a, &traces, s.brief()); err != nil {
		t.Fatal(err)
	}
	if a.Online.Calls != 11 || len(a.Findings) != 1 || a.Findings[0].Impact != "localized_fixable" || a.Findings[0].Severity != "minor" {
		t.Fatal(a.Online, a.Findings)
	}
}

func TestPluginAnomalyRequiresVerification(t *testing.T) {
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, `{"outcome":"disproved","impact":"n/a","reason":"Synthetic data as described."}`)
	})
	s := session{p: paper.Bundle{Lines: []string{"Simulated draws."}}}
	a := Artifact{Claims: ClaimMap{{}, {}}, Findings: []harness.Finding{{Category: "numeric", CheckID: "plugin", Core: 2, Claim: "Simulated draws.", Lines: []int{1}, Status: "unresolved", Impact: "substantive"}}}
	var traces []Trace
	if err := s.verify(t.Context(), client, &a, &traces, ""); err != nil {
		t.Fatal(err)
	}
	if len(a.Findings) != 0 || a.verificationSummary().ByClaim[2]["disproved"] != 1 || a.Verification[0].Impact != "" {
		t.Fatal(a)
	}
}

func TestMaterialImpactRequiresRemainingFailure(t *testing.T) {
	var d Decision
	if err := d.parse(`{"outcome":"verified","reason":"A correction restores the calculation.","impact":"fatal"}`); err == nil || !strings.Contains(err.Error(), "remaining_failure") {
		t.Fatal(d, err)
	}
	if err := d.parse(`{"outcome":"verified","reason":"Observed mismatch.","remaining_failure":"No independent measurement supports the result.","impact":"substantive"}`); err != nil || d.Reason != "Observed mismatch. No independent measurement supports the result." {
		t.Fatal(d, err)
	}
}

func TestEvidenceIntegrityVerdict(t *testing.T) {
	for _, rule := range []string{
		"fatal if and only if ALL three", "primary test qualifies independently", "central contribution", "appendix comparisons", "at most substantive",
		"Primary evidence demonstrates failure", "another subset, protocol", "clarity or unresolved",
		"Still fails after local corrections", "constructed witnesses",
	} {
		if !strings.Contains(verdict, rule) {
			t.Errorf("missing impact boundary %q", rule)
		}
	}
}

func TestCrossTrackReconciliation(t *testing.T) {
	numeric := harness.Finding{Category: "numeric", Core: 1, Lines: []int{1}, Claim: "reported mean value"}
	design := numeric
	design.Category, design.Claim = "methodology", "the reported mean value includes repeated samples from every group"
	assumption := design
	assumption.Category = "assumption"
	for _, outcome := range []string{"unresolved", "clarity"} {
		for _, order := range [][]harness.Finding{{numeric, design, assumption}, {design, assumption, numeric}} {
			base := Artifact{Claims: ClaimMap{{}}}
			a := base.withSpecialists([]Artifact{{Findings: order}})
			if len(a.Findings) != 2 {
				t.Fatal(a.Findings)
			}
			pool, err := newJudgmentPool(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			v := verifier{pool: pool, results: map[string]*verification{
				candidateKey(numeric): {d: Decision{Outcome: outcome, Reason: "limited measurement"}},
				candidateKey(design):  {d: Decision{Outcome: "verified", Impact: "substantive", Reason: "confounded estimate"}},
			}}
			var traces []Trace
			if err := v.finish(&a, &traces); err != nil {
				t.Fatal(err)
			}
			if len(a.Verification) != 2 || len(a.Findings) != 1 || a.Findings[0].Track != L2 || a.Findings[0].Impact != "substantive" || len(a.Clarity) != 0 || len(a.Friction) != 1 || a.Friction[0].Kind != "panel_disagreement" {
				t.Fatal(a)
			}
			if outcome == "clarity" {
				in := session{}.synthesisInput(&a)
				evidence := in.Substantive[0].Evidence
				if !strings.Contains(evidence, "confounded estimate") || !strings.Contains(evidence, "limited measurement") {
					t.Fatal(evidence)
				}
			}
		}
	}
}
