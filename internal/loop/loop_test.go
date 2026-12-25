package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	v0 "github.com/Mila/Holmes/checks/v0"
	"github.com/Mila/Holmes/internal/evolve"
	"github.com/Mila/Holmes/internal/graph"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/review"
	"github.com/Mila/Holmes/internal/store"
)

func TestResume(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 4 {
			cancel()
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"{\"findings\":[]}"}}],"usage":{"prompt_tokens":11}}`)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", server.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg := Config{Root: root, Block: 2, Reviewer: client, Evolver: client}
	papers := []paper.Bundle{{ID: "first"}, {ID: "second"}}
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
	if calls.Load() != interrupted+3 || after.Online.Prompt != 66 || len(after.Completed) != 2 {
		t.Fatalf("replayed work: %d calls %+v", calls.Load(), after)
	}
}

func TestEvaluatorIsolation(t *testing.T) {
	output, err := exec.Command("go", "list", "-deps", "../review", "../evolve", "../gate").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if strings.Contains(string(output), "github.com/Mila/Holmes/internal/eval\n") {
		t.Fatal("agent depends on evaluator")
	}
}

func TestResumeBetweenUpdates(t *testing.T) {
	root := t.TempDir()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(403)
			return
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
		if calls.Load() == 3 {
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
	t.Setenv("HOLMES_API_BASE", server.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Root: root, Block: 1, Reviewer: client, Evolver: client}
	a := review.Artifact{ID: "x", Version: "v0", Online: llm.Usage{Calls: 1}, Edge: &graph.Edge{ID: "unknown"}, Friction: []review.Friction{{Kind: "tool_failure", Category: "verification", Summary: "missing evidence"}, {Kind: "unresolved_concern", Category: "math", Summary: "missing proof"}}}
	if err := store.JSON(ReviewPath(root, 0, "x"), a); err != nil {
		t.Fatal(err)
	}
	papers := []paper.Bundle{{ID: "x", Date: "2025-02-01"}}
	if err := Run(t.Context(), cfg, papers); err == nil {
		t.Fatal("expected interruption in second update")
	}
	var state State
	path := filepath.Join(root, "state.json")
	if err := store.Read(path, &state); err != nil || state.Round != 1 || len(state.Pending) != 2 {
		t.Fatalf("lost checkpoint %+v %v", state, err)
	}
	var feedback evolve.Feedback
	if err := store.Read(filepath.Join(root, "evolve", "round-1", "sanitized_input.json"), &feedback); err != nil || len(feedback.Events) != 0 {
		t.Fatal("unrelated friction in edge round", err)
	}
	if err := Run(t.Context(), cfg, papers); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(path, &state); err != nil || state.Round != 2 || len(state.Pending) != 0 || state.Offline.USD != 0.5 || state.Online.Calls != 1 {
		t.Fatalf("resumed %+v %v", state, err)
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
	if s.Round != 0 || len(s.Pending) != 1 || s.Pending[0] != a.Friction[0] {
		t.Fatal(s)
	}
	s.Pending = append(s.Pending, review.Friction{Kind: "unresolved_concern", Category: "citation"})
	if !s.ready() {
		t.Fatal("mixed block never becomes actionable")
	}
}
