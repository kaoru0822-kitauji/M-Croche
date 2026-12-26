package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

func TestSkepticalVerification(t *testing.T) {
	p := paper.Bundle{Lines: []string{"The treatment improved accuracy.", "Appendix", "Ablation results are reported here."}, Sections: []paper.Section{{Title: "Appendix", Start: 2, End: 3}}}
	s := session{p: p}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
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
		answer := fmt.Sprintf(`{"outcome":%q,"reason":"Appendix L3"}`, outcome)
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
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
	f.Claim = "fabricated"
	a.Findings = append(a.Findings, f)
	f.Lines = []int{4}
	a.Findings = append(a.Findings, f)
	f.CheckID = "builtin"
	f.Lines = []int{1}
	a.Findings = append(a.Findings, f)
	var traces []Trace
	if err := s.verify(t.Context(), client, &a, &traces, s.brief()); err != nil {
		t.Fatal(err)
	}
	if len(a.Findings) != 2 || a.Findings[0].Status != "unresolved" || a.Findings[1].CheckID != "builtin" || len(a.Clarity) != 1 || a.Clarity[0].Evidence != "Appendix L3" || len(traces) != 3 || a.Online.Calls != 6 || len(a.Verification) != 5 || a.Verification[0].Outcome != "disproved" {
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
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"calc","type":"function","function":{"name":"run_python","arguments":"{\"code\":\"print(3+4)\"}"}}]}}]}`)
			return
		}
		if req.Messages[3].Content != "7\n" {
			t.Error("missing computation")
		}
		answer := `{"findings":[{"category":"math","line_refs":[1],"claim":"3+4=6","severity":"major","evidence":"sum is seven","evidence_type":"code_rerun","status":"verified"}]}`
		if strings.Contains(req.Messages[0].Content, "skeptical verifier") {
			answer = `{"outcome":"verified","reason":"The recomputation contradicts line 1."}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	s := session{p: paper.Bundle{Lines: []string{"3+4=6"}}, python: true}
	a, _, err := s.specialist(t.Context(), client, "Proof", s.brief())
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
	var inFlight, maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		inFlight.Add(-1)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"outcome\":\"unresolved\",\"reason\":\"checked\"}"}}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	lines := make([]string, 6)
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
	if len(a.Findings) != 6 || len(traces) != 6 || maxInFlight.Load() < 2 || maxInFlight.Load() > verifierConcurrency {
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
	d.adjudicate(f, claims, 1, false, false)
	if d.Outcome != "unresolved" || d.Track != L1 {
		t.Fatal(d)
	}
	d.Outcome = "verified"
	d.adjudicate(f, claims, 1, true, true)
	if d.Outcome != "unresolved" {
		t.Fatal("accepted unchecked theorem")
	}
	d.Outcome, d.Fidelity = "verified", "equivalent"
	d.adjudicate(f, claims, 1, true, true)
	if d.Outcome != "verified" {
		t.Fatal(d)
	}
	f.Category, f.Counterexample = "experimental_design", false
	for _, test := range []struct {
		core        int
		unaddressed bool
		want        string
	}{{0, true, "disproved"}, {2, true, "disproved"}, {1, false, "disproved"}, {1, true, "verified"}} {
		d = Decision{Outcome: "verified", Core: test.core, Unaddressed: test.unaddressed}
		d.adjudicate(f, claims, 1, false, false)
		if d.Track != L2 || d.Outcome != test.want {
			t.Fatal(test, d)
		}
	}
}
