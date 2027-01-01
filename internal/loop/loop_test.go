package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	v0 "github.com/Mila/M-Croche/checks/v0"
	"github.com/Mila/M-Croche/internal/evolve"
	"github.com/Mila/M-Croche/internal/gate"
	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

func TestResume(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 7 {
			cancel()
			return
		}
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		answer := `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[],"claims":[{"depends_on":[],"independent_support":[],"focused_question":"Which control?","statement":"Claim","claim_type":"other","priority_targets":["test"],"load_bearing_premises":["premise"]}],"central_question":"Does it work?","contributions":["Result"]}`
		if req.Messages[0].Content == evolve.Prompt {
			answer = `{"kind":"none"}`
		} else if strings.Contains(req.Messages[0].Content, "cited_ids") {
			answer = `{"basis":"The assigned control was checked.","unassessed_claims":[],"verdict":{"summary":"Review","taste":"Limited support","scores":{"soundness":2,"presentation":3,"originality":2,"significance":2,"overall":4,"confidence":3,"recommendation":"Weak Reject"},"rationales":[{"reason":"Evidence is limited","cited_ids":["Claim 1"]}]}}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":11}}`, answer)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	pin := map[string]any{"endpoint": server.URL, "key_env": "MCROCHE_API_KEY", "input_usd_per_million": 2, "output_usd_per_million": 10}
	if err := store.JSON(filepath.Join(os.Getenv("HOME"), ".config", "m-croche", "endpoints.json"), map[string]any{"test": pin}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg := Config{Root: root, Block: 2, Reviewer: client, Evolver: client, Offline: true}
	budget := review.Budget{Cost: 3, Seconds: 60, Concurrent: 4}
	budget.Rounds.Proof, budget.Rounds.Methodology, budget.Rounds.Verifier = 1, 1, 1
	cfg.Review.Settings = review.Settings{FieldGraph: true, Budget: &budget}
	papers := []paper.Bundle{{ID: "first", Date: "2024-01-01"}, {ID: "second", Date: "2024-01-01"}}
	if err := Run(ctx, cfg, papers); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interrupt: %v", err)
	}
	path := filepath.Join(root, "state.json")
	var before State
	if err := store.Read(path, &before); err != nil || len(before.Completed) != 1 || before.Completed[0] != "first" {
		t.Fatalf("checkpoint: %+v %v", before, err)
	}
	if err := os.WriteFile(path+".tmp", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	interrupted := calls.Load()
	for _, flag := range []string{"--budget", "--l3-field-graph"} {
		changed := cfg
		if flag == "--budget" {
			other := budget
			other.Rounds.Synthesis++
			changed.Review.Budget = &other
		} else {
			changed.Review.FieldGraph = false
		}
		streamErr := Run(t.Context(), changed, papers)
		_, frozenErr := freeze(t.Context(), changed, papers[0], harness.Version{Name: before.Active}, nil, ReviewPath(root, 0, papers[0].ID))
		for _, err := range []error{streamErr, frozenErr} {
			if err == nil || !strings.Contains(err.Error(), flag) || !strings.Contains(err.Error(), "--out") {
				t.Fatalf("expected %s mismatch, got %v", flag, err)
			}
		}
	}
	if err := Run(t.Context(), cfg, papers); err != nil {
		t.Fatal(err)
	}
	// Simulate a second crash with a durable review and an older checkpoint.
	if err := store.JSON(path, before); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cfg, papers); err != nil {
		t.Fatal(err)
	}
	var after State
	if err := store.Read(path, &after); err != nil {
		t.Fatal(err)
	}
	if len(after.Memory) != 2 || len(after.Pending) != 0 || after.Offline.Calls != 0 || calls.Load() != interrupted+6 || after.Online.Prompt != 132 || len(after.Completed) != 2 {
		t.Fatalf("replayed work: %d calls %+v", calls.Load(), after)
	}
}

func TestEvaluatorIsolation(t *testing.T) {
	output, err := exec.Command("go", "list", "-deps", "../review", "../evolve", "../gate").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if strings.Contains(string(output), "github.com/Mila/M-Croche/internal/eval\n") {
		t.Fatal("agent depends on evaluator")
	}
}

func TestResumeBetweenUpdates(t *testing.T) {
	root := t.TempDir()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(403)
			return
		}
		if n >= 5 {
			body, err := io.ReadAll(r.Body)
			if err != nil || strings.Contains(string(body), "TypeError: invalid argument") || !strings.Contains(string(body), "targeted=failed") {
				t.Errorf("unexpected disclosure or missing summary in repair request %d: %v", n, err)
			}
		}
		checks, err := v0.Checks()
		if err != nil {
			t.Error(err)
			return
		}
		seed := checks[0]
		body, err := json.Marshal(seed.CheckManifest)
		if err != nil {
			t.Error(err)
			return
		}
		content := string(body)
		switch n {
		case 3:
			content = `{"lines":["raise TypeError('invalid argument')"]}`
		case 4:
			pair, _ := json.Marshal(gate.Contrasts()[0].Challenge)
			content = string(pair)
		case 6:
			source, err := json.Marshal(map[string][]string{"lines": strings.Split(strings.TrimSpace(seed.Files["run.py"]), "\n")})
			if err != nil {
				t.Error(err)
				return
			}
			content = string(source)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}],"usage":{"cost":0.25}}`, content)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Root: root, Block: 1, Reviewer: client, Evolver: client}
	a := review.Artifact{ID: "x", Version: "v0", Online: llm.Usage{Calls: 1}, Edge: &graph.Edge{ID: "unknown"}, Change: &review.Change{Kind: "capability_gap", Category: "math", Rationale: review.Rationale{Reason: "check omitted proof assumptions"}}, Friction: []review.Friction{{Kind: "tool_failure", Category: "verification", Summary: "missing evidence"}, {Kind: "unresolved_concern", Category: "math", Summary: "missing proof"}}}
	if err := store.JSON(ReviewPath(root, 0, "x"), a); err != nil {
		t.Fatal(err)
	}
	papers := []paper.Bundle{{ID: "x", Date: "2025-02-01"}}
	if err := Run(t.Context(), cfg, papers); err == nil {
		t.Fatal("expected interruption in second update")
	}
	var state State
	path := filepath.Join(root, "state.json")
	if err := store.Read(path, &state); err != nil || state.Round != 1 || len(state.Pending) != 1 {
		t.Fatalf("lost checkpoint %+v %v", state, err)
	}
	var feedback evolve.Feedback
	if err := store.Read(filepath.Join(root, "evolve", "round-1", "sanitized_input.json"), &feedback); err != nil || len(feedback.Events) != 0 {
		t.Fatal("unrelated friction in edge round", err)
	}
	if err := Run(t.Context(), cfg, papers); err != nil {
		t.Fatal(err)
	}
	var generated proposal
	if err := store.Read(filepath.Join(root, "evolve", "round-2", "proposal.json"), &generated); err != nil || generated.Check == nil || generated.Check.Kind != "deterministic_code" || !strings.Contains(generated.Check.Files["run.py"], "TypeError") {
		t.Fatal("expected executable plugin", err)
	}
	if err := store.Read(path, &state); err != nil || len(state.Memory) < 2 || state.Round != 2 || len(state.Pending) != 0 || state.Offline.USD != 1.25 || state.Online.Calls != 1 {
		t.Fatalf("resumed %+v %v", state, err)
	}
}

func TestRejectedMaintenanceSurvivesResume(t *testing.T) {
	root := t.TempDir()
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	v := harness.Version{Name: "v0"}
	s := State{Active: v.Name, Block: 1, Ledger: map[string]harness.Stats{}}
	for _, c := range checks {
		if c.ID == "paperconan" || c.ID == "rngdetect" {
			c.RequiredLines = 1000 // Narrowing would now skip the positive case.
			v.Checks = append(v.Checks, c)
			s.Ledger[c.ID] = harness.Stats{Triggers: 2}
		}
	}
	if err := v.Publish(root, s.Ledger); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{1, 2, 2} {
		if err := s.flush(t.Context(), Config{Root: root}, nil, ""); err != nil {
			t.Fatal(err)
		}
		s = State{}
		if err := store.Read(filepath.Join(root, "state.json"), &s); err != nil {
			t.Fatal(err)
		}
		if s.Active != "v0" || s.Round != want || len(s.RejectedMaintenance) != want {
			t.Fatalf("expected %d distinct rejections, got %+v", want, s)
		}
	}
}

func TestToolFailureWaitsForScientificDiagnostic(t *testing.T) {
	root := t.TempDir()
	cfg := Config{Root: root, Block: 1, Evolver: &llm.Client{}}
	a := review.Artifact{ID: "x", Version: "v0", Friction: []review.Friction{{Kind: "tool_failure", Category: "verification", Summary: "unavailable attachment"}}}
	if err := store.JSON(ReviewPath(root, 0, a.ID), a); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cfg, []paper.Bundle{{ID: a.ID}}); err != nil {
		t.Fatal(err)
	}
	var s State
	if err := store.Read(filepath.Join(root, "state.json"), &s); err != nil {
		t.Fatal(err)
	}
	if s.Round != 0 || len(s.Pending) != 0 || len(s.Memory) != 1 || s.Memory[0] != a.Friction[0] {
		t.Fatal(s)
	}
	s.Pending = append(s.Pending, review.Friction{Kind: "judgment_correction", Category: "citation"})
	if !s.ready() {
		t.Fatal("mixed block never becomes actionable")
	}
}

func TestRepairMissingDevelopmentCase(t *testing.T) {
	original := harness.Pack{Positive: harness.Input{Lines: []string{"error"}}, Hard: harness.Input{Lines: []string{"legitimate exception"}}}
	repair := harness.Pack{Hard: harness.Input{Lines: []string{"easier alternative"}}, Clean: harness.Input{Lines: []string{"unrelated study"}}}
	got := developmentCases(original, repair)
	original.Clean = repair.Clean
	if !reflect.DeepEqual(got, original) {
		t.Fatal(got)
	}
}

func TestFastRuleRepair(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var answer string
		switch n {
		case 2:
			pair, _ := json.Marshal(gate.Contrasts()[0].Challenge)
			answer = string(pair)
		case 1, 3:
			if n == 3 && (!strings.Contains(string(raw), "targeted=failed") || !strings.Contains(string(raw), "proof-scope") || strings.Contains(string(raw), "calibration experiment")) {
				t.Error("missing repair detail")
			}
			answer = `{"id":"proof-scope","kind":"llm_rule","status":"active","instruction":"Compare proof assumptions with the statement.","trigger":{"pattern":"other"},"timeout_sec":5,"tests":{"positive":{"paper_lines":["proof assumes an unstated bound"]},"hard_negative":{"paper_lines":["proof uses an explicit bound"]},"clean_negative":{"paper_lines":["descriptive study"]}}}`
		default:
			t.Errorf("extra call %d", n)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":0.01}}`, answer)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	a := review.Artifact{ID: "x", Version: "v0", Change: &review.Change{Kind: "capability_gap", Category: "math", Rationale: review.Rationale{Reason: "check the proof scope"}}, Friction: []review.Friction{{Kind: "expensive_discovery", Category: "math", Summary: "proof uses unstated assumption"}}}
	if err := store.JSON(ReviewPath(root, 0, a.ID), a); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), Config{Root: root, Block: 1, Reviewer: client, Evolver: client}, []paper.Bundle{{ID: a.ID}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "evolve", "round-1")
	var original proposal
	for retry, d := range []string{dir, filepath.Join(dir, "repair")} {
		var result gate.Result
		var p proposal
		if err := store.Read(filepath.Join(d, "gate.json"), &result); err != nil {
			t.Fatal(err)
		}
		if err := store.Read(filepath.Join(d, "proposal.json"), &p); err != nil {
			t.Fatal(err)
		}
		if result.Adopted || result.Retry != retry || result.Targeted != "failed" {
			t.Fatal(result)
		}
		if retry == 0 {
			original = p
		} else if !reflect.DeepEqual(original.Panel, p.Panel) || !reflect.DeepEqual(original.Plan, p.Plan) || !reflect.DeepEqual(original.Check.Tests, p.Check.Tests) {
			t.Fatal("repair changed panel")
		}
	}
	var state State
	if err := store.Read(filepath.Join(root, "state.json"), &state); err != nil || state.Round != 1 || len(state.Bank) != 1 || calls.Load() != 3 || state.Active != "v0" {
		t.Fatal(err, calls.Load(), state)
	}
}

func TestGraphRepairCheckpoint(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		n := calls.Add(1)
		malformed := `{"mechanisms":[{"line":1,"summary":"contrast"}]`
		if n%2 == 0 && req.Messages[1].Content != malformed {
			t.Error("repair must receive only the malformed response")
		}
		if n == 4 {
			malformed += "}"
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":0.25}}`, malformed)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Reviewer: c, Root: t.TempDir(), Block: 1, GraphOnly: true, Offline: true}
	papers := []paper.Bundle{{ID: "example", Date: "2024-06-01", Lines: []string{"paired contrast"}}}
	frozen := review.Artifact{ID: "example", Version: "v0", Online: llm.Usage{Calls: 1}}
	if err := store.JSON(ReviewPath(cfg.Root, 0, frozen.ID), frozen); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		err := Run(t.Context(), cfg, papers)
		if attempt == 1 && (err == nil || !strings.Contains(err.Error(), "after one repair")) || attempt == 2 && err != nil {
			t.Fatal(err)
		}
		var s State
		if err := store.Read(filepath.Join(cfg.Root, "state.json"), &s); err != nil {
			t.Fatal(err)
		}
		if s.Offline.Calls != 2*attempt || s.Offline.USD != float64(attempt)*0.5 || len(s.Completed) != attempt-1 || s.Online.Calls != attempt-1 {
			t.Fatal(s)
		}
	}
	g, err := graph.Open(filepath.Join(cfg.Root, "graph"))
	if err != nil {
		t.Fatal(err)
	}
	if got := g.Query("2024-06-02", "").Nodes; len(got) != 1 || len(got[0].Mechanisms) != 1 || got[0].Mechanisms[0].Quote != papers[0].Lines[0] {
		t.Fatal(got)
	}
}

func TestFreezeRequiresVerdict(t *testing.T) {
	var audit atomic.Value
	audit.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		answer := `{"support":[],"coverage":[{"status":"completed","check":"checked"}],"findings":[],"claims":[{"depends_on":[],"independent_support":[],"focused_question":"Which control?","statement":"Claim","claim_type":"other","priority_targets":["test"],"load_bearing_premises":["premise"]}],"central_question":"Does it work?","contributions":["Result"]}`
		role := req.Messages[0].Content
		work := audit.Load().(string)
		if strings.HasPrefix(role, "You are the L3 Reviewer") {
			switch work {
			case "":
				answer = `{"title":"invalid"}`
			case "Proof":
				answer = `{"unassessed_claims":[],"basis":"Proof independently verified the only claim.","verdict":{"summary":"A correct proof","taste":"Useful result","scores":{"soundness":4,"presentation":3,"originality":2,"significance":2,"overall":6,"confidence":4,"recommendation":"Weak Accept"},"rationales":[{"reason":"The invariant holds.","cited_ids":["Claim 1"]}]}}`
			default:
				answer = `{"unassessed_claims":[1],"basis":"The check of presentation leaves the invariant untested.","verdict":null}`
			}
		} else if work != "" && !strings.HasPrefix(role, "You are the Lead Reviewer") {
			status, check := "skipped", "No audit"
			if strings.HasPrefix(role, work+" reviewer") {
				status = "completed"
				check = map[string]string{"Literature": "Citation format", "Methodology": "Units in caption", "Proof": "Verified base case and induction step"}[work]
			}
			answer = fmt.Sprintf(`{"findings":[],"support":[],"coverage":[{"status":%q,"check":%q}]}`, status, check)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	p := paper.Bundle{ID: "test", Lines: []string{"Claim"}, HiddenText: []paper.HiddenSpan{{Text: "hidden", Page: 1}}}
	path := ReviewPath(t.TempDir(), 0, p.ID)
	_, err = freeze(t.Context(), Config{Reviewer: c}, p, harness.Version{Name: "v0"}, nil, path)
	if err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial review was frozen", err)
	}
	dir := filepath.Join(filepath.Dir(path), "partial")
	var a review.Artifact
	if err := store.Read(filepath.Join(dir, "review.json"), &a); err != nil || a.SynthesisError == "" || len(a.Findings) != 1 || a.Findings[0].Status != "verified" {
		t.Fatal(a, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var last review.Trace
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || len(lines) != 6 || last.Specialist != "Synthesis" || last.Usage.Calls != 3 {
		t.Fatal(len(lines), last.Usage, err)
	}

	// Both panel-wide and claim-specific work can leave the theorem untouched.
	p.HiddenText = nil
	run := func() (review.Artifact, error) {
		return freeze(t.Context(), Config{Reviewer: c}, p, harness.Version{Name: "v0"}, nil, path)
	}
	for _, role := range []string{"Literature", "Methodology"} {
		audit.Store(role)
		if _, err := run(); err == nil {
			t.Fatal("issued a verdict for", role)
		}
		var partial review.Artifact
		if err := store.Read(filepath.Join(dir, "review.json"), &partial); err != nil || partial.Basis == "" || partial.Synthesis != nil || len(partial.Unassessed) != 1 || partial.Online.Calls != 6 {
			t.Fatal(err, partial)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("saved partial assessment as a checkpoint")
		}
	}
	streamPath := ReviewPath(t.TempDir(), 0, p.ID)
	abstention, err := freeze(t.Context(), Config{Reviewer: c, Stream: true}, p, harness.Version{Name: "v0"}, nil, streamPath)
	if err != nil || abstention.Synthesis != nil || abstention.Basis == "" {
		t.Fatal(err, abstention)
	}
	if _, err := freeze(t.Context(), Config{Reviewer: c}, p, harness.Version{Name: "v0"}, nil, streamPath); !errors.Is(err, review.ErrWithheld) {
		t.Fatal("withheld decision became a verdict", err)
	}
	// A clean proof audit supplies a basis without producing any findings.
	audit.Store("Proof")
	if a, err := freeze(t.Context(), Config{Reviewer: c, Stream: true}, p, harness.Version{Name: "v0"}, nil, streamPath); err != nil || a.Synthesis != nil || a.Basis != abstention.Basis {
		t.Fatal("retried an abstention", err)
	}
	complete, err := run()
	if err != nil || complete.Synthesis == nil || len(complete.Findings) != 0 {
		t.Fatal(err, complete)
	}
	srv.Close()
	if resumed, err := run(); err != nil || resumed.Basis != complete.Basis {
		t.Fatal("failed to reuse completed review", err)
	}
}

func TestDelayedCorrectionAgainstActiveParent(t *testing.T) {
	root := t.TempDir()
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	v := harness.Version{Name: "v0", Checks: checks}
	if err := v.Publish(root, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "correction.json")
	edge := graph.Edge{ID: "unknown"}
	if err := store.JSON(path, AuditInput{Revision: &edge, Events: []review.Friction{{Kind: "expert_correction", Summary: "scope narrower than claimed"}}}); err != nil {
		t.Fatal(err)
	}
	if err := QueueAudit(root, path); err != nil {
		t.Fatal(err)
	}
	// An intervening adoption changes the parent before the delayed audit.
	active := v.Advance()
	active.Prompts = map[string]string{"reviewer": "Inspect shared assumptions."}
	if err := active.Publish(root, nil); err != nil {
		t.Fatal(err)
	}
	s := State{Active: active.Name, AsOf: "2025-04-01"}
	g, err := graph.Open(filepath.Join(root, "graph"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.drain(t.Context(), Config{Root: root}, g); err != nil {
			t.Fatal(err)
		}
	}
	var r gate.Result
	if err := store.Read(filepath.Join(root, "evolve", "round-1", "gate.json"), &r); err != nil || r.Parent != active.Name || r.Adopted || s.Round != 1 || len(s.Memory) != 1 || len(s.Audits) != 1 {
		t.Fatal(err, r, s)
	}
}

func TestMaintenancePanelRoleAlignmentAndEmptyBank(t *testing.T) {
	contrasts := gate.Contrasts()
	proofCase, methCase := contrasts[0], contrasts[1]
	proofCase.Serious = true
	s := State{Bank: gate.Bank{proofCase, methCase}}

	// Active maintenance on a methodology principle must lead with a matching
	// methodology test even when a serious proof case comes first in the bank.
	activeEdit := &harness.Check{CheckManifest: harness.CheckManifest{
		ID:          "speedup-control",
		Kind:        "review_principle",
		Status:      "active",
		Slot:        "methodology_design",
		TargetRoles: []string{"methodology"},
		Trigger:     harness.Trigger{ClaimTypes: []string{"efficiency_claim"}},
	}}
	panel, err := s.maintenancePanel(t.Context(), Config{}, activeEdit, nil, &llm.Usage{})
	if err != nil || len(panel) != 2 || panel[0].Role != "methodology" || panel[1].Role != "proof" {
		t.Fatalf("unexpected active maintenance panel: %+v err=%v", panel, err)
	}

	// Retiring a rule with an empty bank still gets matching contrast cases.
	empty := State{}
	retired := &harness.Check{CheckManifest: harness.CheckManifest{
		ID:          "old-rule",
		Kind:        "review_principle",
		Status:      "retired",
		TargetRoles: []string{"methodology"},
	}}
	panel, err = empty.maintenancePanel(t.Context(), Config{}, retired, nil, &llm.Usage{})
	if err != nil || len(panel) != 1 || panel[0].Role != "methodology" {
		t.Fatalf("unexpected retired maintenance panel: %+v err=%v", panel, err)
	}
}

func TestConstructionSharesProposalBudget(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":0.24}}`, `{"kind":"llm_rule","id":"scope","instruction":"Compare domains."}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_KEY", "test")
	pin := map[string]any{"endpoint": srv.URL, "key_env": "MCROCHE_API_KEY", "input_usd_per_million": 2, "output_usd_per_million": 10}
	if err := store.JSON(filepath.Join(os.Getenv("HOME"), ".config", "m-croche", "endpoints.json"), map[string]any{"test": pin}); err != nil {
		t.Fatal(err)
	}
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	b := review.Budget{Concurrent: 1, Cost: 8, Seconds: 120}
	b.Update.Cost, b.Update.Seconds = .5, 90
	b.Reserve.Cost, b.Reserve.Seconds = .2, 15
	s := State{Settings: review.Settings{Budget: &b}, Pending: []review.Friction{{Kind: "capability_gap", Category: "math", Summary: "verify theorem scope"}}}
	cfg := Config{Root: t.TempDir(), Reviewer: c, Evolver: c}
	if err := s.update(t.Context(), cfg, nil, harness.Version{Name: "v0", Prompts: map[string]string{"evolver": evolve.Prompt}}, "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var r gate.Result
	if err := store.Read(filepath.Join(cfg.Root, "evolve", "round-1", "gate.json"), &r); err != nil || r.Decision != "deferred" || r.Regression != nil || s.Offline.USD != .24 || calls.Load() != 1 {
		t.Fatal(err, r, s.Offline, calls.Load())
	}
}
