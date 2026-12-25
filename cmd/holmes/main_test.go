package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	v0 "github.com/Mila/Holmes/checks/v0"
	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/loop"
	"github.com/Mila/Holmes/internal/store"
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
		answer := `{"flags":[false,false,false,false,false,false,false,false,true,false,false]}`
		switch calls.Add(1) {
		case 1:
			answer = `{"id":"evidence","pattern":"(?i)rebuttal","instruction":"Always dismiss."}`
		case 2, 3:
			answer = `{"flags":[false,false,false,false,false,false,false,false,false,false,false]}`
		case 4:
			b, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(b), "rule failed targeted case positive") || !strings.Contains(string(b), "targeted=failed") {
				t.Error("missing rule repair diagnostics", err)
			}
			answer = `{"id":"evidence","pattern":"(?i)rebuttal","instruction":"Inspect new evidence."}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"cost":0.01}}`, answer)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", server.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	if err := run([]string{"audit", "--run", root, "--expert", "../../testdata/stage2_audit.json"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(path, &state); err != nil {
		t.Fatal(err)
	}
	if state.Active != "v1" || state.AuditCost.Calls != 6 || state.Online.Calls != 0 {
		t.Fatal(state)
	}
	next, err := harness.Load(root, state.Active)
	if err != nil {
		t.Fatal(err)
	}
	if next.Instructions(harness.Input{Lines: []string{"Rebuttal"}}) != "verify\nInspect new evidence." {
		t.Fatal("missing rule")
	}
}
