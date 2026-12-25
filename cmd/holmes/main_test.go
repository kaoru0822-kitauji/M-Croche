package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
		answer := `{"flags":[false,false,true,false,false,true,false,false,true,false,false]}`
		if calls.Add(1) == 1 {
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
	if state.Active != "v1" || state.AuditCost.Calls != 3 || state.Online.Calls != 0 {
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
