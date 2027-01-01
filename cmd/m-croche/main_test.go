package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	v0 "github.com/Mila/M-Croche/checks/v0"
	"github.com/Mila/M-Croche/internal/gate"
	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

func TestAudit(t *testing.T) {
	root := t.TempDir()
	seed, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	v := harness.Version{Name: "v0", Checks: seed, Prompts: map[string]string{"reviewer": "verify"}}
	if err := v.Publish(root, nil); err != nil {
		t.Fatal(err)
	}
	state := loop.State{Active: "v0", Ledger: map[string]harness.Stats{}}
	path := filepath.Join(root, "state.json")
	if err := store.JSON(path, state); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Effort   string `json:"reasoning_effort"`
			Limit    int    `json:"max_tokens"`
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Effort != "high" || request.Limit != 32768 {
			t.Error("audit effort or completion budget", err)
		}
		var answer string
		switch calls.Add(1) {
		case 1:
			if strings.Contains(request.Messages[1].Content, "observations 2 and 4") {
				t.Error("expert examples reached rule author")
			}
			answer = `{"id":"evidence","kind":"llm_rule","opportunity":"judgment_correction","purpose":"improve_capability","status":"active","diagnosis":"distinguish evidence from assertion","trigger":{"pattern":"(?i)hypothesis"},"instruction":"Always dismiss."}`
		case 2:
			if !strings.Contains(request.Messages[1].Content, "observations 2 and 4") || strings.Contains(request.Messages[1].Content, "Always dismiss") {
				t.Error("independent construction needs expert cases without proposed rule")
			}
			pair, _ := json.Marshal(gate.Contrasts()[2].Challenge)
			answer = string(pair)
		case 3:
			body := request.Messages[1].Content
			if strings.Contains(body, "observations 2 and 4") || strings.Contains(body, "rule failed targeted case positive") || !strings.Contains(body, "targeted=failed") {
				t.Error("missing rule repair diagnostics")
			}
			answer = `{"id":"evidence","kind":"llm_rule","opportunity":"judgment_correction","purpose":"improve_capability","status":"active","diagnosis":"distinguish evidence from assertion","trigger":{"pattern":"(?i)hypothesis"},"instruction":"Inspect new evidence."}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":0.01}}`, answer)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	t.Setenv("MCROCHE_REASONING_EFFORT", "low")
	if err := run([]string{"audit", "--reasoning-effort", "high", "--run", root, "--expert", "../../testdata/stage2_audit.json"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(path, &state); err != nil {
		t.Fatal(err)
	}
	if state.Active != "v0" || state.AuditCost.Calls != 3 || len(state.Bank) != 1 || state.Online.Calls != 0 {
		t.Fatal(state)
	}
	next, err := harness.Load(root, state.Active)
	if err != nil {
		t.Fatal(err)
	}
	if next.Instructions(harness.Input{Lines: []string{"Rebuttal"}}) != "verify" {
		t.Fatal("unproven rule leaked into active version")
	}
}

func TestStreamControls(t *testing.T) {
	for _, flags := range [][]string{{"--no-evolve", "--graph-only"}, {"--no-evolve", "--harness-only"}, {"--graph-only", "--harness-only"}} {
		if err := run(append([]string{"stream", "--papers", "unused", "--out", t.TempDir()}, flags...)); err == nil || !strings.Contains(err.Error(), "incompatible") {
			t.Fatal(flags, err)
		}
	}
	for _, args := range [][]string{{"stream", "--papers", "unused", "--out", "unused"}, {"review", "--paper", "unused", "--out", "unused"}, {"audit", "--run", "unused", "--expert", "unused"}} {
		if err := run(append(args, "--vision=maybe")); err == nil || !strings.Contains(err.Error(), "--vision must") {
			t.Fatal(args, err)
		}
	}
}

func TestAblationsAndTransfer(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"a\":{\"benefit\":true,\"regression\":false,\"reasoning\":\"both sources establish the same premise\"},\"b\":{\"benefit\":false,\"regression\":true,\"reasoning\":\"omits the relation\"},\"kind\":\"none\",\"mechanisms\":[],\"assumptions\":[],\"baselines\":[]}"}}],"usage":{"cost":0.01}}`)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	seed, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	v := harness.Version{Name: "v4", Parent: "v3", Checks: seed, Prompts: map[string]string{"reviewer": "transferred reviewer", "evolver": "choose a check"}}
	if err := v.Publish(source, map[string]harness.Stats{seed[0].ID: {Hits: 99}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(source, "versions", "v4")
	papers := t.TempDir()
	if err := store.JSON(filepath.Join(papers, "x", "paper.json"), map[string]string{"id": "x", "submission_date": "2024-01-01"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(papers, "x", "manuscript.md"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"--graph-only", "--harness-only", "--no-evolve"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			before := calls.Load()
			var nodes []byte
			for _, id := range []string{"a", "b"} {
				node := graph.Node{ID: id, PubDate: "2023-01-01", Text: "source", Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("source")))}
				b, err := json.Marshal(node)
				if err != nil {
					t.Fatal(err)
				}
				nodes = append(append(nodes, b...), '\n')
			}
			if err := store.Write(filepath.Join(root, "graph", "nodes.jsonl"), nodes); err != nil {
				t.Fatal(err)
			}
			a := review.Artifact{ID: "x", Version: "v0", Friction: []review.Friction{{Kind: "unresolved_concern", Category: "math", Summary: "ambiguous statement"}}}
			if err := store.JSON(loop.ReviewPath(root, 0, a.ID), a); err != nil {
				t.Fatal(err)
			}
			base := []string{"stream", "--out", root, "--papers", papers, "--vision=off", "--reviewer-model", "reviewer", "--evolver-model", "evolver"}
			args := append(slices.Clone(base), mode, "--from-version", dir)
			for range 2 {
				if err := run(args); err != nil {
					t.Fatal(err)
				}
			}
			var state loop.State
			if err := store.Read(filepath.Join(root, "state.json"), &state); err != nil {
				t.Fatal(err)
			}
			loaded, err := harness.Load(root, "v0")
			if err != nil || loaded.Parent != "" || loaded.Digest() != v.Digest() || state.Active != "v0" || state.Ledger[seed[0].ID].Hits != 0 || state.SeedDigest != v.Digest() {
				t.Fatal(err, state)
			}
			g, err := graph.Open(filepath.Join(root, "graph"))
			if err != nil {
				t.Fatal(err)
			}
			edges := g.Query("2024-01-02", "").Edges
			if len(edges) != 0 {
				t.Fatal(edges, state)
			}
			if mode == "--harness-only" || mode == "--graph-only" {
				want := int32(1)
				if mode == "--graph-only" {
					want++
				}
				if calls.Load() != before+want || state.Round != 1 || state.Offline.USD != 0.01*float64(want) {
					t.Fatal("a single update should charge once", state)
				}
			} else if calls.Load() != before {
				t.Fatal("unexpected evolution request")
			}
			for _, mismatch := range [][]string{append(slices.Clone(base), mode), append(slices.Clone(base), "--from-version", dir)} {
				if err := run(mismatch); err == nil || !strings.Contains(err.Error(), "incompatible stream checkpoint") {
					t.Fatal(mismatch, err)
				}
			}
		})
	}
	if err := os.WriteFile(filepath.Join(dir, "digest.sha256"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"stream", "--no-evolve", "--papers", papers, "--out", t.TempDir(), "--from-version", dir}); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatal(err)
	}
}

func TestEffortSelection(t *testing.T) {
	for _, command := range []string{"review", "stream", "rank", "rebuttal", "audit", "gate"} {
		err := run([]string{command, "--reasoning-effort", "unknown"})
		if err == nil || !strings.Contains(err.Error(), "low, medium or high") {
			t.Fatal(command, err)
		}
	}
}
