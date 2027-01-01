package review

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
)

func reviewClient(t *testing.T, handler http.HandlerFunc) *llm.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

const validMap = `{"claims":[{"depends_on":[],"independent_support":[],"focused_question":"Which control?","statement":"Claim","claim_type":"other","priority_targets":["results"],"load_bearing_premises":["premise"]}],"central_question":"Does it work?","contributions":["Result"]}`

func TestStreamingPanelOrder(t *testing.T) {
	started := make(chan struct{})
	var checked atomic.Int32
	roles := []string{"Literature", "Proof", "Code-Forensics", "Methodology (Claim 1)"}
	lines := []string{"First claim", "Second claim", "Third claim", "Fourth claim"}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Effort   string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		system := req.Messages[0].Content
		answer := validMap
		if system == mapPrompt {
			if req.Effort != "medium" {
				t.Error("claim map effort", req.Effort)
			}
		} else {
			if req.Effort != "high" {
				t.Error("panel effort", req.Effort)
			}
			if system == synthesisPrompt {
				if checked.Load() != int32(len(lines)) || !strings.Contains(req.Messages[1].Content, `"id":"F2"`) || !strings.Contains(req.Messages[1].Content, `"id":"Q2"`) {
					t.Error("synthesis ran before final findings and clarity IDs")
				}
				answer = validSynthesis
			} else if strings.HasPrefix(system, challenge) || strings.HasPrefix(system, critic) {
				_, tail, _ := strings.Cut(req.Messages[1].Content, "\nCandidate ")
				var f harness.Finding
				if err := json.NewDecoder(strings.NewReader(tail)).Decode(&f); err != nil {
					t.Error(err)
					return
				}
				if checked.Add(1) == 1 {
					if f.Claim != lines[2] {
						t.Error("first verifier did not receive first completed specialist")
					}
					close(started)
				}
				outcome := "unresolved"
				if f.Claim == lines[1] || f.Claim == lines[3] {
					outcome = "clarity"
				}
				answer = fmt.Sprintf(`{"outcome":%q,"impact":"substantive","reason":%q}`, outcome, f.Claim)
			} else {
				i := 0
				for j, role := range roles {
					if strings.HasPrefix(system, strings.Fields(role)[0]+" reviewer") {
						i = j
					}
				}
				if i != 2 {
					select {
					case <-started:
					case <-r.Context().Done():
						return
					case <-time.After(3 * time.Second):
						t.Error("verification waited for all specialists")
					}
				}
				item := fmt.Sprintf(`{"category":%q,"claim":%q,"line_refs":[%d],"severity":"major","evidence_type":"quote","status":"verified","evidence":"gap"}`, []string{"citation", "math", "code_align", "methodology"}[i], lines[i], i+1)
				if i == 1 {
					item += `,{"category":"code_align","claim":"Third claim","line_refs":[3],"severity":"major","evidence_type":"quote","status":"verified","evidence":"gap"}`
				}
				answer = `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[` + item + `]}`
			}
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"prompt_tokens":1}}`, answer)
	})
	client.Effort = "high"
	a, traces, err := Run(t.Context(), client, paper.Bundle{Lines: lines}, harness.Version{}, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := 2 + len(roles) + len(lines)
	if checked.Load() != int32(len(lines)) || len(traces) != wantCalls || a.Online.Calls != wantCalls || a.Online.Prompt != wantCalls || len(a.Verification) != len(lines) {
		t.Fatal(checked.Load(), len(traces), a.Online, a.Verification)
	}
	for i, line := range lines {
		if traces[i+1].Specialist != roles[i] || !strings.Contains(traces[i+1+len(roles)].Messages[1].Content, `"claim":"`+line+`"`) || a.Verification[i].Claim != line {
			t.Fatal("submission order", i, a.Verification)
		}
	}
	if len(a.Friction) != 2 || len(a.Findings) != 2 || len(a.Clarity) != 2 {
		t.Fatal(a)
	}
	for i := range 2 {
		if a.Friction[i].Summary != lines[i*2] || a.Findings[i].Claim != lines[i*2] || a.Clarity[i].Claim != lines[i*2+1] {
			t.Fatal(a)
		}
	}
	pinned, err := NewPanel("claimmap=mapper@high", "auto", "low")
	if err != nil || pinned.member("ClaimMap", client).Effort != "high" || pinned.member("ClaimMap", client).Model() != "mapper" {
		t.Fatal(pinned, err)
	}
}

type providerTransport func(*http.Request) (*http.Response, error)

func (f providerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConcurrentGroundAndMap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	g, err := graph.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := paper.Bundle{Date: "2024-01-01", Lines: []string{"Claim"}}
	for i := range 6 {
		p.References = append(p.References, paper.Reference{Title: fmt.Sprintf("Reference %d", i)})
	}
	var entered atomic.Int32
	ready := make(chan struct{})
	mapping := make(chan struct{})
	old := http.DefaultClient
	defer func() { http.DefaultClient = old }()
	http.DefaultClient = &http.Client{Transport: providerTransport(func(r *http.Request) (*http.Response, error) {
		body := "{}"
		if title := r.URL.Query().Get("query.bibliographic"); title != "" {
			if entered.Add(1) == 3 {
				close(ready)
			}
			select {
			case <-mapping:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			body = fmt.Sprintf(`{"message":{"items":[{"DOI":"source","title":[%q],"published":{"date-parts":[[2023]]}}]}}`, title)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		answer := `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[]}`
		if req.Messages[0].Content == mapPrompt {
			select {
			case <-ready:
				close(mapping)
			case <-ctx.Done():
				return
			}
			answer = validMap
		} else if req.Messages[0].Content == synthesisPrompt {
			answer = validSynthesis
		} else if entered.Load() != 6 || strings.Contains(req.Messages[1].Content, "Reference 5") {
			t.Error("grounding incomplete or unanchored titles leaked into dossier")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	})
	a, _, err := Run(ctx, client, p, harness.Version{}, g, Options{})
	if err != nil || a.Grounding.Matches["crossref"] != 6 {
		t.Fatal(err, a.Grounding)
	}
}

func TestClaimAuditors(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	claims := ClaimMap{
		{[]int{}, []string{}, "Question one", "first statement", "theoretical_bound", []string{"first premise"}, []string{"first target"}},
		{[]int{1}, []string{}, "Question two", "second statement", "efficiency_claim", []string{"second premise"}, []string{"second target"}},
		{[]int{}, []string{}, "Question three", "third statement", "data_protocol", []string{"third premise"}, []string{"third target"}},
	}
	p := paper.Bundle{Venue: "venue", Rules: []string{"criteria"}, Lines: []string{"first anchor", "second anchor", "third anchor"}}
	var v harness.Version
	for _, claim := range claims {
		v.Checks = append(v.Checks, harness.Check{CheckManifest: harness.CheckManifest{
			ID: claim.Type, Kind: "review_principle", Status: "active", TargetRoles: []string{"methodology"},
			Trigger: harness.Trigger{Venue: p.Venue, ClaimTypes: []string{claim.Type}}, Instruction: "inspect " + claim.Type,
		}})
	}
	inactive := v.Checks[0]
	inactive.ID, inactive.Status, inactive.Instruction = "inactive", "retired", "inactive principle"
	v.Checks = append(v.Checks, inactive, harness.Check{CheckManifest: harness.CheckManifest{
		ID: "anchor-rule", Kind: "llm_rule", Status: "active",
		Trigger: harness.Trigger{Pattern: "(?i)anchor"}, Instruction: "check textual anchor rule",
	}})
	mapping, _ := json.Marshal(map[string]any{"claims": claims, "central_question": "Does it work?", "contributions": []string{"Result"}})
	var entered, checked atomic.Int32
	ready, streaming := make(chan struct{}), make(chan struct{})
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Messages []llm.Message
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		system, data := req.Messages[0].Content, req.Messages[1].Content
		answer := `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[]}`
		switch {
		case system == mapPrompt:
			answer = string(mapping)
		case strings.HasPrefix(system, "Methodology reviewer"):
			if req.Model != "auditor" || !strings.Contains(system, VenueCriteria(p.Venue, p.Rules)) || !strings.Contains(system, "methodology, experimental_design, assumption") || strings.Contains(system, "inactive principle") || !strings.Contains(system, "check textual anchor rule") {
				t.Error("incorrect auditor routing", req.Model, system)
			}
			var id int
			_, assignment, _ := strings.Cut(data, "Assigned Claim ")
			if _, err := fmt.Sscanf(assignment, "%d:", &id); err != nil || id < 1 || id > len(claims) {
				t.Error("missing assignment", data)
				return
			}
			for j, claim := range claims {
				raw, _ := json.Marshal(claim)
				if strings.Contains(system, claim.Question) || strings.Contains(system, "inspect "+claim.Type) != (j+1 == id) || strings.Contains(data, string(raw)) != (j+1 == id) {
					t.Error("misrouted claim or principle", id, claim.Type)
				}
			}
			if entered.Add(1) == int32(len(claims)) {
				close(ready)
			}
			// The last claim can finish only after all auditors have started.
			// Earlier claims can finish only after its critic has started.
			wait := streaming
			if id == len(claims) {
				wait = ready
			}
			select {
			case <-wait:
			case <-ctx.Done():
				return
			}
			answer = fmt.Sprintf(`{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[{"category":"assumption","claim_id":%d,"line_refs":[%d],"claim":%q,"severity":"major","evidence_type":"quote","evidence":"candidate %d","status":"verified"}]}`, id, id, p.Lines[id-1], id)
		case strings.HasPrefix(system, critic):
			if len(req.Messages) == 2 {
				if checked.Add(1) == 1 {
					if !strings.Contains(data, "candidate 3") {
						t.Error("wrong first critic")
					}
					close(streaming)
				}
				if strings.Contains(data, "candidate 2") {
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"read","type":"function","function":{"name":"read_lines","arguments":"{}"}}]}}]}`)
					return
				}
			}
			switch {
			case strings.Contains(data, "candidate 3"):
				answer = `{"outcome":"disproved","reason":"addressed"}`
			case strings.Contains(data, "candidate 2"):
				answer = `{"outcome":"verified","impact":"fatal","reason":"remaining","remaining_failure":"threat","claim_id":2,"unaddressed":true}`
			default:
				answer = `{"outcome":"unresolved","impact":"substantive","reason":"inconclusive"}`
			}
		case system == synthesisPrompt:
			var evidence synthesisInput
			if err := json.Unmarshal([]byte(data), &evidence); err != nil {
				t.Error(err)
				return
			}
			f, u := evidence.Fatal, evidence.Unresolved
			if req.Model != "editor" || len(req.Tools) == 0 || len(f) != 1 || f[0].ID != "F1" || f[0].Core != 2 || f[0].Evidence != "remaining threat" || len(u) != 1 || u[0].ID != "F2" || u[0].Core != 1 || strings.Contains(data, "candidate 3") {
				t.Error("incorrect synthesis input", req.Model, data)
			}
			answer = strings.Replace(majorSynthesis, `"The premise is unsupported.","cited_ids":["Claim 1"]`, `"The premise is unsupported.","cited_ids":["F1"]`, 1)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	})
	members, err := NewPanel("methodology=auditor,synthesis=editor@high", "auto", "low")
	if err != nil {
		t.Fatal(err)
	}
	a, traces, err := Run(ctx, client, p, v, nil, Options{Panel: members})
	if err != nil {
		t.Fatal(err)
	}
	if entered.Load() != 3 || checked.Load() != 3 || len(traces) != 5+2*len(claims) || a.Synthesis.Rationales[0].CitedIDs[0] != "F1" {
		t.Fatal(entered.Load(), checked.Load(), len(traces), a.Synthesis)
	}
	for i := range claims {
		if traces[4+i].Specialist != fmt.Sprintf("Methodology (Claim %d)", i+1) || traces[4+len(claims)+i].Specialist != "Anti-Nitpick Critic" || a.Verification[i].Claim != p.Lines[i] {
			t.Error("unstable claim order", i, a.Verification)
		}
	}
	if tr := traces[len(traces)-1]; tr.Specialist != "Synthesis" || tr.Model != "editor" || tr.Effort != "high" || tr.Usage.Calls != 1 {
		t.Fatal("synthesis routing", tr)
	}
}

func TestPartialPanelFailure(t *testing.T) {
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		system := req.Messages[0].Content
		answer := `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[]}`
		switch {
		case system == mapPrompt:
			answer = validMap
		case system == synthesisPrompt:
			if data := req.Messages[1].Content; !strings.Contains(data, `"failed_checks":1`) || !strings.Contains(data, `"unresolved_concerns":[]`) || strings.Contains(data, "bad request") {
				t.Error("reviewer failure passed as a scientific concern", data)
			}
			var in synthesisInput
			if err := json.Unmarshal([]byte(req.Messages[1].Content), &in); err != nil {
				t.Error(err)
				return
			}
			if len(in.Coverage) != 4 || in.Coverage[0].Status != "completed" || in.Coverage[2].Status != "failed" || in.Coverage[3].Status != "partial" || len(in.Support) != 1 || in.Support[0].ID != "S1" || in.Support[0].Reviewer != "Methodology (Claim 1)" {
				t.Error("lost coverage or checked control", in.Coverage, in.Support)
			}
			answer = strings.Replace(validSynthesis, `"Claim 1"`, `"S1"`, 1)
		case strings.HasPrefix(system, "Methodology reviewer"):
			answer = `{"findings":[],"support":[{"claim_id":1,"kind":"specialist_check","line":1,"quote":"anchor","check":"matched budget control","result":"equal compute","scope":"reported runs"}],"coverage":[{"status":"partial","check":"control checked, training not rerun"}]}`
		case strings.HasPrefix(system, "Proof reviewer"):
			answer = `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[{"claim":"anchor","severity":"major","line_refs":[1],"category":"math","evidence_type":"quote","status":"verified","evidence":"unchecked"}]}`
		case strings.HasPrefix(system, "Code-Forensics reviewer"), strings.HasPrefix(system, challenge):
			http.Error(w, "bad request", 400)
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	})
	a, traces, err := Run(t.Context(), client, paper.Bundle{Lines: []string{"anchor"}}, harness.Version{}, nil, Options{})
	if err != nil || a.Synthesis.Rationales[0].CitedIDs[0] != "S1" || len(traces) != 7 || len(a.Findings) != 1 || a.Findings[0].Status != "unresolved" || !strings.Contains(a.Findings[0].Evidence, "bad request") || a.Friction[0].Kind != "specialist_failure" || a.Friction[1].Kind != "verification_failure" {
		t.Fatal(err, a.Friction, a.Findings, len(traces))
	}
}

func TestRepairFinalToolCall(t *testing.T) {
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch len(req.Messages) {
		case 2:
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, `{"reason":"test","outcome":"verified"}`)
		case 4:
			if !strings.Contains(req.Messages[3].Content, "impact") || !strings.Contains(req.Messages[3].Content, "Finish now") {
				t.Error(req.Messages)
			}
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"late"}]}}]}`)
		case 6:
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, `{"reason":"cleared","outcome":"disproved","impact":"none"}`)
		default:
			t.Error(req.Messages)
		}
	})
	s := session{rounds: 1}
	var d Decision
	_, steps, _, err := s.ask(t.Context(), client, "review", "input", &Artifact{}, d.parse)
	if err != nil || steps != 0 || d.Outcome != "disproved" || d.Impact != "" {
		t.Fatal(err, d)
	}
}

func TestSharedReviewBudget(t *testing.T) {
	var calls atomic.Int32
	var stall atomic.Bool
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		calls.Add(1)
		answer, cost := `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[]}`, 0.16
		switch req.Messages[0].Content {
		case mapPrompt:
			answer, cost = validMap, 0.02
		case synthesisPrompt:
			if !strings.Contains(req.Messages[1].Content, "incomplete_checks") || !strings.Contains(req.Messages[1].Content, "confidence_limit") {
				t.Error("missing budget impact")
			}
			if len(req.Tools) != 0 {
				t.Error("offered tools when only final synthesis fits")
			}
			answer = validSynthesis
			if stall.Load() {
				answer = `{"unassessed_claims":[1],"basis":"The deadline prevented checking the premise.","verdict":null}`
			}
			cost = 0.15
		default:
			if stall.Load() {
				<-r.Context().Done()
				return
			}
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":%f}}`, answer, cost)
	})
	var b Budget
	b.Cost, b.Reserve.Cost, b.Concurrent, b.Seconds = 0.45, 0.20, 4, 30
	b.Rounds.Synthesis = 3
	b.Rounds.Proof, b.Rounds.Verifier, b.Rounds.Methodology = 1, 1, 1
	run := func() (Artifact, error) {
		a, _, err := Run(t.Context(), client, paper.Bundle{Lines: []string{"anchor"}}, harness.Version{}, nil, Options{Settings: Settings{Budget: &b}})
		return a, err
	}
	if _, err := run(); err == nil || calls.Load() != 0 {
		t.Fatal("unpriced dispatch", err)
	}
	dir := filepath.Join(os.Getenv("HOME"), ".config", "m-croche")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf(`{"test":{"endpoint":%q,"key_env":"MCROCHE_API_KEY","input_usd_per_million":2,"output_usd_per_million":10}}`, os.Getenv("MCROCHE_API_BASE"))
	if err := os.WriteFile(filepath.Join(dir, "endpoints.json"), []byte(pin), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	client, err = llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		a, err := run()
		if err != nil || calls.Load() != int32(3*i) || len(a.Incomplete) != 3 || a.Synthesis == nil || a.Online.USD < .329 || a.Online.USD > .331 {
			t.Fatal(err, calls.Load(), a.Incomplete, a.Online)
		}
	}

	// Hold one slot until the work deadline. Queued assignments must never
	// reach the provider. No verdict is possible without an audit.
	stall.Store(true)
	b.Cost, b.Concurrent, b.Seconds, b.Reserve.Seconds = 3, 1, 4, 3
	a, err := run()
	if err == nil || calls.Load() != 9 || len(a.Incomplete) != 4 || a.Synthesis != nil || a.SynthesisError == "" {
		t.Fatal(err, calls.Load(), a.Incomplete)
	}
}

func TestSupportScopeAndSource(t *testing.T) {
	s := session{p: paper.Bundle{Lines: []string{"The control used 10 epochs."}}, executions: map[string]execution{
		"calc":          {output: `{"check":"epochs","result":"10","scope":"one seed"}`},
		"unrelated":     {args: `{"code":"print(len(log))"}`, output: `{"check":"rows","result":"10","scope":"one seed"}`},
		"contradiction": {output: `{"check":"epochs","result":"9","scope":"one seed"}`},
	}}
	v := Support{Claim: 1, Line: 1, Quote: "10 epochs", Kind: "observation", Comparison: "The log measures completed epochs for one run.", Execution: "calc", Check: "epochs", Result: "10", Scope: "one seed"}
	check := func(v Support) error {
		return s.validateReport([]Support{v}, []Coverage{{Status: "completed", Check: "epochs"}}, 2, 1)
	}
	records := []Support{v, v, v}
	records[1].Execution, records[1].Check = "unrelated", "rows"
	records[1].Comparison = "Ten rows confirm ten epochs."
	records[2].Execution, records[2].Result = "contradiction", "9"
	records[2].Comparison = "Only nine epochs were completed."
	if err := s.validateReport(records, []Coverage{{Status: "completed", Check: "epochs"}}, 2, 1); err != nil {
		t.Fatal(err)
	}
	a := Artifact{Claims: ClaimMap{{Statement: s.p.Lines[0]}}}.withSpecialists([]Artifact{{Support: records}})
	if len(a.Support) != 0 || len(a.Observations) != 3 {
		t.Fatal("execution provenance alone earned credit", a.Support)
	}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		for _, want := range []string{s.p.Lines[0], records[1].Comparison, "print(len(log))", `\"result\":\"9\"`} {
			if !strings.Contains(req.Messages[1].Content, want) {
				t.Error("missing comparison evidence", want)
			}
		}
		answer := `{"E1":{"reason":"The completed count agrees for this seed.","judgment":"independent_confirmation"},"E2":{"reason":"Multiple rows per epoch are possible.","judgment":"not_comparable"},"E3":{"reason":"The same measure falls short.","judgment":"counterevidence"}}`
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	})
	s.redact = func(text string) string { return text }
	if _, err := s.compareExecutions(t.Context(), client, &a); err != nil {
		t.Fatal(err)
	}
	if len(a.Support) != 1 || a.Support[0].Kind != "independent_confirmation" || a.Support[0].ID != "E1" || a.Support[0].Scope != "one seed" ||
		len(a.Observations) != 2 || a.Observations[0].Kind != "not_comparable" || a.Observations[0].Assessment == "" || a.Observations[1].Kind != "counterevidence" {
		t.Fatal(a.Support, a.Observations)
	}
	for _, id := range []string{"E1", "E2", "E3"} {
		_, err := a.parseSynthesis(strings.Replace(validSynthesis, "Claim 1", id, 1))
		if (err != nil) != (id == "E2") {
			t.Errorf("citation %s: %v", id, err)
		}
	}
	for _, change := range []func(*Support){
		func(v *Support) { v.Kind = "independent_confirmation" }, func(v *Support) { v.Comparison = "" },
		func(v *Support) { v.Claim = 2 }, func(v *Support) { v.Claim = 0 }, func(v *Support) { v.Line = 2 },
		func(v *Support) { v.Quote = "12 epochs" }, func(v *Support) { v.Execution = "unknown" },
		func(v *Support) { v.Execution = "unrelated" }, func(v *Support) { v.Execution = "contradiction" }, func(v *Support) { v.Scope = "all seeds" },
		func(v *Support) { v.Scope = " " }, func(v *Support) { v.Check = "" }, func(v *Support) { v.Result = strings.Repeat("x", 201) },
	} {
		invalid := v
		change(&invalid)
		if check(invalid) == nil {
			t.Errorf("accepted invalid support %+v", invalid)
		}
	}
}

// The verifier sees the same local gap in both manuscripts. Only L3 sees
// the dependency map alongside the verified finding and its own fresh read.
func TestLemmaReach(t *testing.T) {
	const lemma = "Lemma: divide by x to cancel x."
	const core = "The main theorem uses only the lemma."
	const auxiliary = "The main theorem follows independently by induction. Only the auxiliary bound uses the lemma."
	for _, proof := range []string{core, auxiliary} {
		t.Run(proof, func(t *testing.T) {
			lines := []string{"x can be zero.", lemma, proof, "The experiment measures accuracy."}
			client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Messages []llm.Message }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				system, data := req.Messages[0].Content, req.Messages[1].Content
				answer := `{"findings":[],"coverage":[{"check":"premises","status":"completed"}],"support":[]}`
				switch {
				case system == mapPrompt:
					var m struct {
						Claims        ClaimMap `json:"claims"`
						Question      string   `json:"central_question"`
						Contributions []string `json:"contributions"`
					}
					if !strings.Contains(data, "3: "+proof) {
						t.Error("missing main proof")
					}
					m.Question = "Does the theorem hold?"
					m.Contributions = []string{"theorem", "experiment"}
					for _, name := range []string{"lemma", "main theorem", "auxiliary bound", "experiment"} {
						m.Claims = append(m.Claims, Claim{Statement: name, Type: "other", Targets: []string{"proof"}, Premises: []string{"domain"}, Question: "Check " + name, DependsOn: []int{}, Independent: []string{}})
					}
					if strings.Contains(data, core) {
						m.Claims[1].DependsOn = []int{1}
					} else {
						m.Claims[2].DependsOn = []int{1}
						m.Claims[1].Independent = []string{"L3 induction"}
					}
					raw, _ := json.Marshal(m)
					answer = string(raw)
				case strings.HasPrefix(system, "Proof reviewer"):
					if !strings.Contains(data, "dependent claims") || !strings.Contains(data, "Does the theorem hold?") {
						t.Error("missing whole argument")
					}
					answer = fmt.Sprintf(`{"findings":[{"claim_id":1,"claim":%q,"line_refs":[2],"category":"math","severity":"major","status":"verified","evidence_type":"quote","evidence":"zero allowed"}],"support":[],"coverage":[{"status":"completed","check":"division"}]}`, lemma)
				case strings.HasPrefix(system, challenge), system == synthesisPrompt:
					if len(req.Messages) == 2 {
						fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"read","type":"function","function":{"name":"read_lines","arguments":"{\"start\":1,\"end\":4}"}}]}}]}`)
						return
					}
					read := req.Messages[3].Content
					if !strings.Contains(read, lemma) || !strings.Contains(read, proof) {
						t.Error("missing primary evidence")
					}
					if system != synthesisPrompt {
						answer = `{"outcome":"verified","impact":"substantive","reason":"Division by zero is undefined.","remaining_failure":"The lemma is unsupported."}`
						break
					}
					var in synthesisInput
					if err := json.Unmarshal([]byte(data), &in); err != nil || len(in.Substantive) != 1 || len(in.Claims) != 4 {
						t.Error("missing verification or map", err)
						return
					}
					lost, survives := "auxiliary bound", "main theorem survives by induction"
					if len(in.Claims[1].DependsOn) > 0 && strings.Contains(read, core) {
						lost, survives = "main proof unsupported", "experiment"
					}
					answer = strings.NewReplacer("Bound fails", lost, "Separate evidence", survives, `"Claim 1"`, `"Claim 4"`).Replace(majorSynthesis)
				}
				fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
			})
			a, _, err := Run(t.Context(), client, paper.Bundle{Lines: lines}, harness.Version{}, nil, Options{})
			if err != nil || len(a.Findings) != 1 || a.Findings[0].Status != "verified" || len(a.Synthesis.Consequences) != 1 {
				t.Fatal(err, a.Findings)
			}
			impact := a.Synthesis.Consequences[0]
			if (impact.Lost.Reason == "main proof unsupported") != (proof == core) || (impact.Survives.Reason == "main theorem survives by induction") != (proof == auxiliary) {
				t.Fatal(impact)
			}
		})
	}
}

func TestPlannedReviewPrinciples(t *testing.T) {
	rule := func(role, method string) harness.Check {
		return harness.Check{CheckManifest: harness.CheckManifest{ID: role, Kind: "review_principle", Status: "active", Slot: "methodology_design", Timeout: 5, TargetRoles: []string{role}, Trigger: harness.Trigger{ClaimTypes: []string{"other"}}, Applies: "grouped observations", Exception: "future observations of known units", Withhold: "target population unknown", Instruction: method}}
	}
	v := harness.Version{Checks: []harness.Check{rule("lead", "Map the held-out unit"), rule("l3", "Trace dependent estimates")}}
	for _, c := range v.Checks {
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		sys := req.Messages[0].Content
		var answer string
		switch {
		case strings.HasPrefix(sys, mapPrompt):
			if !strings.Contains(sys, "Map the held-out unit") || strings.Contains(sys, "Trace dependent estimates") {
				t.Error("lead routing")
			}
			answer = `{"plan":[{"role":"methodology","claim_id":1,"check":"compare evaluation units","stop_when":"split identity established"},{"role":"proof","claim_id":0,"check":"inspect premise","stop_when":"induction established"}],` + validMap[1:]
		case strings.HasPrefix(sys, "Methodology reviewer"):
			body := req.Messages[1].Content
			if !strings.Contains(body, "split identity established") || !strings.Contains(body, "compare evaluation units") || strings.Contains(body, "inspect premise") || strings.Contains(sys, "split identity established") || strings.Contains(sys, "compare evaluation units") || strings.Contains(sys, "grouped observations") {
				t.Error("plan routing")
			}
			answer = `{"findings":[],"support":[],"coverage":[{"status":"completed","check":"known units, later visits"}]}`
		case strings.HasPrefix(sys, "Proof reviewer"):
			body := req.Messages[1].Content
			if !strings.Contains(body, "inspect premise") || !strings.Contains(body, "induction established") || strings.Contains(body, "split identity established") || strings.Contains(sys, "inspect premise") || strings.Contains(sys, "induction established") {
				t.Error("paper-wide plan routing")
			}
			answer = `{"findings":[],"support":[],"coverage":[{"status":"completed","check":"premise examined"}]}`
		case strings.HasPrefix(sys, synthesisPrompt):
			if !strings.Contains(sys, "Trace dependent estimates") || !strings.Contains(sys, "future observations of known units") || strings.Contains(sys, "Map the held-out unit") {
				t.Error("L3 routing")
			}
			answer = validSynthesis
		default:
			t.Error("unselected assignment")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	})
	a, _, err := Run(t.Context(), client, paper.Bundle{Lines: []string{"Predict future visits for returning patients"}}, v, nil, Options{})
	if err != nil || len(a.Coverage) != 4 || len(a.Plan) != 2 || a.Online.Calls != 4 {
		t.Fatal(err, a.Coverage)
	}
	if _, _, err := a.Claims.assign(append(a.Plan, a.Plan...)); err == nil {
		t.Error("repeated assignment")
	}
}

func TestCounterfactualReplay(t *testing.T) {
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		sys, data := req.Messages[0].Content, req.Messages[1].Content
		answer := validMap
		switch {
		case sys == mapPrompt:
		case strings.HasPrefix(sys, "Proof reviewer"):
			if len(req.Tools) == 0 {
				t.Error("missing fixed input or tools")
			}
			answer = `{"findings":[],"support":[],"coverage":[{"status":"partial","check":"unchecked"}]}`
			if strings.Contains(sys, "check the base case") {
				answer = `{"findings":[],"support":[{"kind":"specialist_check","claim_id":1,"line":1,"quote":"induction","check":"base case","result":"holds","scope":"nonnegative integers"}],"coverage":[{"status":"completed","check":"induction"}]}`
			}
		case strings.HasPrefix(sys, synthesisPrompt):
			answer = validSynthesis
			if strings.Contains(data, "base case") {
				answer = strings.Replace(answer, "Claim 1", "S1", 1)
			}
		case strings.Contains(sys, " reviewer."):
			answer = `{"findings":[],"support":[],"coverage":[{"status":"completed","check":"reviewed"}]}`
		default:
			t.Error("unexpected role")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	})
	p := paper.Bundle{Lines: []string{"induction"}}
	fixed := Artifact{Question: "constant sample", Claims: ClaimMap{{Statement: "induction", Type: "other"}}, Plan: []Assignment{{Role: "proof", Check: "proof", Stop: "established"}}}
	c := harness.Check{CheckManifest: harness.CheckManifest{ID: "basis", Kind: "review_principle", TargetRoles: []string{"proof"}, Status: "active", Instruction: "check the base case", Trigger: harness.Trigger{ClaimTypes: []string{"other"}}}}
	v := harness.Version{Name: "v0"}
	for _, version := range []harness.Version{v, v.Next(c)} {
		a, tr, err := Replay(t.Context(), client, p, version, nil, Options{}, "panel", fixed)
		if err != nil || len(tr) != 2 || tr[0].Specialist != "Proof" || !strings.Contains(tr[0].Messages[1].Content, "constant sample") || tr[1].Specialist != "Synthesis" || (len(a.Uses["S1"]) == 1) != (version.Name == "v1") {
			t.Fatal(err, a.Uses)
		}
		b, t2, err := Replay(t.Context(), client, p, v, nil, Options{}, "l3", a)
		if err != nil || len(t2) != 1 || b.Online.Calls != 1 || len(b.Support) != len(a.Support) {
			t.Fatal(err, b.Uses)
		}
	}
	_, tr, err := Replay(t.Context(), client, p, v, nil, Options{}, "lead", fixed)
	if err != nil || tr[0].Specialist != "Lead Reviewer" {
		t.Fatal(err)
	}
}

func TestDependencyRepairPath(t *testing.T) {
	claims := ClaimMap{{DependsOn: []int{2}}, {DependsOn: []int{3}}, {DependsOn: []int{2}}}
	if err := claims.dependencies(); err == nil || !strings.Contains(err.Error(), "[2 3 2]") {
		t.Fatal(err)
	}
	claims[2].DependsOn = nil
	if err := claims.dependencies(); err != nil {
		t.Fatal(err)
	}
}

func TestFocusedSpecialistPlan(t *testing.T) {
	claims := ClaimMap{{}, {}}
	plan := []Assignment{{Role: "proof", Claim: 2, Check: "extension", Stop: "counterexample found"}, {Role: "proof", Claim: 1, Check: "main theorem", Stop: "premises checked"}, {Role: "code", Claim: 1, Check: "compute", Stop: "verified"}}
	selected, skipped, err := claims.assign(plan)
	if err != nil || len(selected) != 3 || selected[0].name != "Proof" || selected[0].claimID != 2 || selected[1].claimID != 1 || selected[2].name != "Code-Forensics" || len(skipped) != 3 {
		t.Fatal(selected, skipped, err)
	}
	plan[0].Claim = 3
	if _, _, err := claims.assign(plan); err == nil {
		t.Fatal("unknown claim")
	}
}
