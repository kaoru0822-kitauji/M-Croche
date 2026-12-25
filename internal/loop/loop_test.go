package loop

import (
	"context"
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

	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/store"
)

func TestResume(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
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
	if calls.Load() != 3 || after.Online.Prompt != 22 || len(after.Completed) != 2 {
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
