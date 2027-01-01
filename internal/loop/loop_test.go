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
	v, err := harness.Load(root, before.Active)
	if err != nil {
		t.Fatal(err)
	}
	wrong := harness.Version{Name: before.Active}
	if _, err := freeze(t.Context(), cfg, papers[0], wrong, nil, ReviewPath(root, 0, papers[0].ID)); err == nil {
		t.Fatal("reused same version name with different checks")
	}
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
		_, frozenErr := freeze(t.Context(), changed, papers[0], v, nil, ReviewPath(root, 0, papers[0].ID))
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
	if len(after.Memory) == 0 || after.Through != 2 || after.Offline.Calls != 1 || calls.Load() != interrupted+7 || after.Online.Prompt != 132 || len(after.Completed) != 2 {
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

func TestResumeBeforeBlockDecision(t *testing.T) {
	root := t.TempDir()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(403)
			return
		}
		if n == 5 {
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
		seed.Purpose = gate.Capability
		body, err := json.Marshal(evolve.Choice{CheckManifest: seed.CheckManifest, Opportunity: "capability_gap"})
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
	a := review.Artifact{ID: "x", Version: "v0", Online: llm.Usage{Calls: 1}, Friction: []review.Friction{{Kind: "tool_failure", Category: "verification", Summary: "missing evidence"}, {Kind: "unresolved_concern", Category: "math", Summary: "missing proof"}}}
	if err := store.JSON(ReviewPath(root, 0, "x"), a); err != nil {
		t.Fatal(err)
	}
	papers := []paper.Bundle{{ID: "x", Date: "2025-02-01"}}
	if err := Run(t.Context(), cfg, papers); err == nil {
		t.Fatal("expected interruption in block decision")
	}
	var state State
	path := filepath.Join(root, "state.json")
	if err := store.Read(path, &state); err != nil || state.Round != 0 || !state.ready() {
		t.Fatalf("lost checkpoint %+v %v", state, err)
	}
	var feedback evolve.Feedback
	if err := store.Read(filepath.Join(root, "evolve", "round-1", "sanitized_input.json"), &feedback); err != nil || len(feedback.Events) != 1 {
		t.Fatal("lost block experience", err)
	}
	if err := Run(t.Context(), cfg, papers); err != nil {
		t.Fatal(err)
	}
	var generated proposal
	if err := store.Read(filepath.Join(root, "evolve", "round-1", "proposal.json"), &generated); err != nil || generated.Check == nil || generated.Check.Kind != "deterministic_code" || !strings.Contains(generated.Check.Files["run.py"], "TypeError") {
		t.Fatal("expected executable plugin", err)
	}
	if err := store.Read(path, &state); err != nil || len(state.Memory) < 2 || state.Round != 1 || state.Through != 1 || state.Offline.USD != 1.25 || state.Online.Calls != 1 {
		t.Fatalf("resumed %+v %v", state, err)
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
			if !strings.Contains(string(raw), "proof uses unstated assumption") {
				t.Error("missing verified experience")
			}
			if n == 3 && (!strings.Contains(string(raw), "targeted=failed") || !strings.Contains(string(raw), "proof-scope") || strings.Contains(string(raw), "calibration experiment")) {
				t.Error("missing repair detail")
			}
			answer = `{"opportunity":"capability_gap","purpose":"improve_capability","diagnosis":"proof scope","id":"proof-scope","kind":"llm_rule","status":"active","instruction":"Compare proof assumptions with the statement.","trigger":{"pattern":"other"},"timeout_sec":5,"tests":{"positive":{"paper_lines":["proof assumes an unstated bound"]},"hard_negative":{"paper_lines":["proof uses an explicit bound"]},"clean_negative":{"paper_lines":["descriptive study"]}}}`
			if n == 3 {
				answer = strings.Replace(answer, "proof scope", "different goal", 1)
			}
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
	a := review.Artifact{ID: "x", Version: "v0", Verification: []review.Decision{{Claim: "proof uses unstated assumption", Outcome: "verified", Reason: "step divides by a quantity that can vanish"}}}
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
		} else if original.Check.Diagnosis != p.Check.Diagnosis || !reflect.DeepEqual(original.Panel, p.Panel) || !reflect.DeepEqual(original.Plan, p.Plan) || !reflect.DeepEqual(original.Check.Tests, p.Check.Tests) {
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
		if n == 5 {
			malformed = `{"kind":"none"}`
		}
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
	cfg := Config{Reviewer: c, Evolver: c, Root: t.TempDir(), Block: 1, GraphOnly: true, Offline: true}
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
		if s.Offline.Calls != 3*attempt-1 || s.Offline.USD != float64(3*attempt-1)*0.25 || len(s.Completed) != attempt-1 || s.Online.Calls != attempt-1 {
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
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		in := req.Messages[1].Content
		var answer string
		switch calls.Add(1) {
		case 1:
			if !strings.Contains(in, "No independent") {
				t.Error("missing provisional decision")
			}
			answer = `{"kind":"none","reason":"no reusable evidence"}`
		case 2:
			if !strings.Contains(in, "independent expert") || !strings.Contains(in, "narrower") || !strings.Contains(in, "check-scope") || strings.Contains(in, "hidden case") || strings.Contains(in, "source-id") {
				t.Error("wrong parent, missing correction or leaked fixture", in)
			}
			answer = `{"kind":"field_graph","opportunity":"knowledge_gap","reference":"relation-1","retrieval_query":"private proposer probe"}`
		case 3:
			if !strings.Contains(in, "paired samples") || !strings.Contains(in, "restricted population") {
				t.Error("missing source passages", in)
			}
			answer = `{"a":{"reasoning":"prior edition lacks the scoped comparison","benefit":false,"regression":false},"b":{"reasoning":"restricts the comparison to paired observations","benefit":true,"regression":false}}`
		default:
			t.Error("unexpected call")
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
	root := t.TempDir()
	cfg := Config{Root: root, Block: 1, Evolver: client, Reviewer: client}
	papers := []paper.Bundle{{ID: "study", Date: "2025-04-01"}}
	a := review.Artifact{ID: "study", Version: "v0", Verification: []review.Decision{{Outcome: "unresolved", Reason: "No independent primary evidence check."}}}
	if err := store.JSON(ReviewPath(root, 0, a.ID), a); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cfg, papers); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "evolve", "round-1", "gate.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("none ran the gate")
	}
	path := filepath.Join(root, "correction.json")
	edge := graph.Edge{From: "study", To: "source-id", ID: "pair", Relation: "extends", FromClaim: "restricted sample", ToClaim: "pairs", Scope: "matched", FromQuote: "restricted population", Quote: "paired samples", SourceDate: "2024-02-01"}
	if err := store.JSON(path, AuditInput{Revision: &edge, Events: []review.Friction{{Kind: "expert_correction", Summary: "study has narrower scope than source-id"}}, Tests: harness.Pack{Positive: harness.Input{Lines: []string{"hidden case"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := QueueAudit(root, path); err != nil {
		t.Fatal(err)
	}
	// An intervening adoption changes the parent before the delayed audit.
	v, err := harness.Load(root, "v0")
	if err != nil {
		t.Fatal(err)
	}
	newCheck := v.Checks[0]
	newCheck.ID = "check-scope"
	active := v.Next(newCheck)
	if err := active.Publish(root, nil); err != nil {
		t.Fatal(err)
	}
	var s State
	if err := store.Read(filepath.Join(root, "state.json"), &s); err != nil {
		t.Fatal(err)
	}
	s.Active = active.Name
	g, err := graph.Open(filepath.Join(root, "graph"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []graph.Node{{ID: "study", Text: edge.FromQuote, PubDate: s.AsOf}, {ID: edge.To, Text: edge.Quote, PubDate: edge.SourceDate}} {
		if err := g.Remember(n); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.drain(t.Context(), cfg, g); err != nil {
			t.Fatal(err)
		}
	}
	var r gate.Result
	if err := store.Read(filepath.Join(root, "evolve", "round-2", "gate.json"), &r); err != nil || !strings.Contains(r.Reasoning, "Retrieval gain unknown") || r.Parent != active.Name || !r.Adopted || s.Round != 2 || len(s.Audits) != 1 || s.AuditCost.Calls != 2 || calls.Load() != 3 || len(g.Query("2025-04-02", "").Edges) != 1 {
		t.Fatal(err, r, s)
	}
}

func TestConstructionSharesProposalBudget(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":0.24}}`, `{"opportunity":"capability_gap","purpose":"improve_capability","kind":"llm_rule","id":"scope","instruction":"Compare domains."}`)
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
	s := State{Active: "v0", Settings: review.Settings{Budget: &b}}
	cfg := Config{Root: t.TempDir(), Reviewer: c, Evolver: c}
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	v := harness.Version{Name: "v0", Checks: checks, Prompts: map[string]string{"evolver": evolve.Prompt}}
	if err := v.Publish(cfg.Root, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.update(t.Context(), cfg, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var r gate.Result
	if err := store.Read(filepath.Join(cfg.Root, "evolve", "round-1", "gate.json"), &r); err != nil || r.Decision != "deferred" || r.Regression != nil || s.Offline.USD != .24 || calls.Load() != 1 {
		t.Fatal(err, r, s.Offline, calls.Load())
	}
}

func TestUnusableRebuttalContrastDefers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		answer := `{"kind":"review_principle","id":"scope","opportunity":"judgment_correction","purpose":"improve_capability","diagnosis":"recognize a verified correction"}`
		if q.Messages[0].Content != evolve.Prompt {
			pair := gate.Contrasts()[2].Challenge
			// Folding the reply into manuscript text bypasses evidence extraction.
			pair.Exception.Input.Lines = append(pair.Exception.Input.Lines, pair.Exception.Response)
			pair.Exception.Response = ""
			b, _ := json.Marshal(pair)
			answer = string(b)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":0.02}}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Root: t.TempDir(), Block: 1, Reviewer: c, Evolver: c}
	a := review.Artifact{Version: "v0", ID: "study", Support: []review.Support{{Kind: "counterevidence", Result: "an earlier objection is resolved"}}}
	if err := store.JSON(ReviewPath(cfg.Root, 0, a.ID), a); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cfg, []paper.Bundle{{ID: a.ID, Date: "2026-01-01"}}); err != nil {
		t.Fatal(err)
	}
	var r gate.Result
	if err := store.Read(filepath.Join(cfg.Root, "evolve", "round-1", "gate.json"), &r); err != nil || r.Decision != "deferred" || r.Benefit != nil || r.Regression != nil || r.Offline.USD != .04 || !strings.Contains(r.Reasoning, "separate concern and response") {
		t.Fatal(r, err)
	}
}

func TestLegacyCheckpoint(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.json")
	raw := []byte(`{"active_version":"v0","completed_papers":["a","b","c","d","e"],"pending_friction":[],"block_size":1}`)
	if err := store.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Root: root, Block: 1, Evolver: &llm.Client{}}
	papers := []paper.Bundle{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}}
	if err := Run(t.Context(), cfg, papers); err == nil || !strings.Contains(err.Error(), "processed_papers") {
		t.Fatal(err)
	}
}

func TestInheritedPanel(t *testing.T) {
	root := t.TempDir()
	if err := store.Write(filepath.Join(root, "state.json"), []byte(`{"processed_papers":0,"block_size":1,"contract_rounds":[1,2,3]}`)); err != nil {
		t.Fatal(err)
	}
	test := gate.Contrasts()[1]
	for i := 1; i <= 3; i++ {
		if i == 2 {
			test.Transfer.Expected = "incorrect: extra processors isolate the algorithm"
		}
		if i == 3 {
			test.Exception.Input.Lines = []string{"Both arms have identical hardware and identical runtime."}
		}
		p := gate.Proposal{Panel: gate.Bank{test}}
		if err := store.JSON(filepath.Join(root, "evolve", fmt.Sprintf("round-%d", i), "proposal.json"), p); err != nil {
			t.Fatal(err)
		}
	}
	s, err := loadState(root)
	if err != nil {
		t.Fatal(err)
	}
	for i := range harness.AnchorCount + 1 {
		x := test
		x.Transfer.Input.Lines = []string{fmt.Sprint(i)}
		s.Bank.Retain(x)
	}
	panel, err := s.Bank.Sample(&harness.Check{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(panel) != 4 || !panel[0].Required || !panel[1].Required || reflect.DeepEqual(panel[0].Exception.Input, panel[1].Exception.Input) {
		t.Fatal(panel)
	}
}

func TestIndependentRetrievalQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		in := req.Messages[1].Content
		answer := `{"kind":"field_graph","opportunity":"knowledge_gap","reference":"relation-1","retrieval_query":"spectrometer"}`
		if req.Messages[0].Content == evolve.Prompt {
			if strings.Contains(in, "noise") {
				t.Error("held-out query disclosed")
			}
		} else {
			if !strings.Contains(in, `"Probe":["noise"`) {
				t.Error("used proposer query", in)
			}
			answer = `{"a":{"benefit":false,"regression":false,"reasoning":"no relation"},"b":{"benefit":true,"regression":false,"reasoning":"new comparison"}}`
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
	nodes := []graph.Node{{ID: "a", Title: "Control", Text: "calibrate sensors", PubDate: "2020-01-01"}, {ID: "b", Title: "Reference", Text: "matched trials", PubDate: "2019-01-01"}, {ID: "c", Title: "Calibration", Text: "noise estimate", PubDate: "2018-01-01"}}
	g, err := graph.Fixture(nodes)
	if err != nil {
		t.Fatal(err)
	}
	e := graph.Edge{ID: "e", From: "a", To: "b", FromClaim: "calibration", ToClaim: "matching", Relation: "extends", Scope: "lab", FromQuote: nodes[0].Text, Quote: nodes[1].Text, SourceDate: nodes[1].PubDate, Assumption: "spectrometer"}
	cfg := Config{Root: t.TempDir(), Evolver: c, Reviewer: c}
	s := State{AsOf: "2021-01-01", Completed: []string{"study"}}
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	v := harness.Version{Name: "v0", Checks: checks, Prompts: map[string]string{"evolver": evolve.Prompt}}
	if err := v.Publish(cfg.Root, nil); err != nil {
		t.Fatal(err)
	}
	s.Active = v.Name
	a := review.Artifact{ID: "study", PriorQueries: []string{"noise"}, Claims: review.ClaimMap{{Statement: "noise", Targets: []string{"noise"}}}}
	if err := store.JSON(ReviewPath(cfg.Root, 0, a.ID), a); err != nil {
		t.Fatal(err)
	}
	if err := s.update(t.Context(), cfg, g, nil, &AuditInput{Revision: &e}); err != nil {
		t.Fatal(err)
	}
	var result gate.Result
	if err := store.Read(filepath.Join(cfg.Root, "evolve", "round-1", "gate.json"), &result); err != nil {
		t.Fatal(err)
	}
	if result.Decision != "rejected" || !reflect.DeepEqual(result.Trials[0].Selected, [][]string{{"c"}, {"c"}}) {
		t.Fatal(result)
	}
}

func TestRepresentativeHistory(t *testing.T) {
	first := gate.Contrasts()[1]
	first.Required = true
	pair := func(transfer, exception string) gate.Test {
		x := first
		x.Transfer.Input.Lines = []string{transfer}
		x.Exception.Input.Lines = []string{exception}
		x.Transfer.Expected = "The comparison does not isolate the method."
		x.Exception.Expected = "The scoped comparison is supported."
		return x
	}
	second := first
	second.Exception.Input.Lines = []string{"Doubling processors explains the benefit. We report only wall time, without attributing a gain to the algorithm."}
	second.Exception.Expected = "Credit the observed system speedup without demanding a method-only comparison."
	s := State{Bank: gate.Bank{
		first, second,
		pair("The new solver uses twice as many cores. We credit the solver for the speedup.", "The solver alone changed on identical cores and inputs. It ran faster."),
		pair("Only the new method was timed with a warm cache.", "Both methods were timed after identical warmups."),
		pair("Training time excludes preprocessing only for our method.", "Both timings include all preprocessing."),
		pair("The new method is faster on smaller inputs.", "Both arms process the same inputs."),
		pair("We stopped the new solver at lower accuracy.", "We compare time to the same residual tolerance."),
		pair("Only the fastest seed of the new method is reported.", "We compare paired medians over the same seeds."),
	}}
	target := pair("Our lower mean runtime excludes timed-out runs only for our method.", "We report time and completion rates under the same censoring policy.")
	selection := evolve.Selection{Challenge: target.Challenge, CoveredBy: map[int]int{2: 0}}
	var gain atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		sys := q.Messages[0].Content
		var answer string
		switch {
		case sys == evolve.Prompt:
			answer = `{"opportunity":"capability_gap","purpose":"improve_capability","kind":"review_principle","id":"timing","status":"active","slot":"methodology_design","target_roles":["methodology"],"trigger":{"claim_types":["efficiency_claim"]},"diagnosis":"unequal censoring","instruction":"Compare completion policies before interpreting runtime.","tests":{"positive":{"paper_lines":["Dropped failures"],"claim_types":["efficiency_claim"]},"hard_negative":{"paper_lines":["Same time limit"],"claim_types":["efficiency_claim"]},"clean_negative":{"paper_lines":["No timing"]}}}`
		case strings.HasPrefix(sys, "Independently construct"):
			var data struct{ Existing []evolve.Challenge }
			if err := json.Unmarshal([]byte(q.Messages[1].Content), &data); err != nil {
				t.Error(err)
				return
			}
			if len(data.Existing) == 2 {
				answer = `{"reuse":0}`
				break
			}
			if len(data.Existing) != 8 {
				t.Error("missing mandatory pairs")
			}
			raw, _ := json.Marshal(selection)
			answer = string(raw)
		case strings.HasPrefix(sys, "Methodology reviewer"):
			answer = `{"findings":[],"support":[],"coverage":[{"status":"completed","check":"runtime comparison"}]}`
		case strings.HasPrefix(sys, "You are the L3 Reviewer"):
			answer = `{"unassessed_claims":[1],"basis":"timing","verdict":{"summary":"Measured latency","taste":"Limited workload","scores":{"soundness":3,"presentation":3,"originality":3,"significance":2,"overall":6,"confidence":3,"recommendation":"Weak Accept"},"rationales":[{"reason":"Timing comparison","cited_ids":["Claim 1"]}]}}`
		case strings.HasPrefix(sys, "Compare the anonymous"):
			answer = `{"a":{"reasoning":"Both preserve timing scope","benefit":false,"regression":false,"meets_contract":true},"b":{"reasoning":"Both preserve timing scope","benefit":false,"regression":false,"meets_contract":true}}`
			if gain.Load() && strings.Contains(q.Messages[1].Content, `"Required":false`) {
				answer = `{"a":{"reasoning":"Misses censoring","benefit":false,"regression":true},"b":{"reasoning":"Scopes the timing comparison","benefit":true,"regression":false}}`
			}
		default:
			t.Errorf("unexpected request %.30s", sys)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("sonnet-5.5")
	if err != nil {
		t.Fatal(err)
	}
	c.Effort = "medium"
	v := harness.Version{Name: "v0", Prompts: map[string]string{"evolver": evolve.Prompt}}
	prepare := func() proposal {
		t.Helper()
		var p proposal
		if err := s.prepare(t.Context(), Config{Evolver: c}, v, evolve.Feedback{}, nil, "", proposal{}, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := prepare()
	if len(p.Panel) != 8 || !reflect.DeepEqual(p.Panel[1], first) || !reflect.DeepEqual(p.Panel[2], second) || len(s.Bank.Required()) != 8 {
		t.Fatal("lost representative, exception or original obligation")
	}
	rejected, err := gate.Evaluate(t.Context(), v, p.Proposal, nil, "", c, 0, false)
	if err != nil || rejected.Decision != "rejected" || len(rejected.Trials) != 1 || !strings.Contains(string(rejected.Trials[0].Comparison), "timed-out") {
		t.Fatal(err, rejected.Decision, rejected.Reasoning)
	}
	s.Bank.Record(p.Proposal, rejected, 1)
	if len(s.Bank.Required()) != 8 || !s.Bank[2].Required || s.Bank[8].Required {
		t.Fatal("rejection changed obligations")
	}
	gain.Store(true)
	r, err := gate.Evaluate(t.Context(), v, p.Proposal, nil, "", c, 0, false)
	if err != nil || !r.Adopted || len(r.Trials) != 8 {
		t.Fatal(err, r.Decision, len(r.Trials), r.Reasoning)
	}
	s.Bank.Record(p.Proposal, r, 2)
	if len(s.Bank.Required()) != 8 || s.Bank[2].Required || !s.Bank[8].Required || !p.Panel[1].Required {
		t.Fatal("adoption did not commit only the proposed substitution")
	}

	// These eight obligations are distinct. A ninth cannot silently displace one.
	next := pair("Only the candidate uses lower precision.", "Both use the same precision.")
	if _, err := s.Bank.Sample(p.Check, gate.Bank{next}); !errors.Is(err, evolve.ErrChallenge) || !strings.Contains(err.Error(), "methodology_design") {
		t.Fatal(err)
	}

	// With room to rotate, the demoted pair competes as ordinary history.
	loss := pair("Only the new implementation had a warm start.", "Both started cold.")
	loss.Required, loss.Serious = false, true
	s.Bank = gate.Bank{first, second, loss, s.Bank[2], gate.Contrasts()[0]}
	seen := map[string]bool{}
	for round := 1; round <= 40; round++ {
		p := prepare()
		if len(p.Panel) != 4 || !p.Panel[0].Required || !p.Panel[1].Required || !p.Panel[2].Serious || p.Panel[3].Required {
			t.Fatal(round, p.Panel)
		}
		seen[p.Panel[3].Role] = true
		s.Bank.Record(p.Proposal, gate.Result{Adopted: true, Trials: []gate.Trial{{Case: 0}, {Case: 1}, {Case: 2}, {Case: 3}}}, round)
	}
	if !seen["proof"] || !seen["methodology"] || len(s.Bank) != 5 {
		t.Fatal(seen, len(s.Bank))
	}
}
