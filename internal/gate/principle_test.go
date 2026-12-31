package gate

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/evolve"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
)

func TestPrincipleLifecycle(t *testing.T) {
	v := seedVersion(t)
	types := []string{"ablation_claim"}
	sample := func(text string) harness.Input {
		return harness.Input{Lines: []string{text}, ClaimTypes: types, Venue: "trial"}
	}
	c := harness.Check{CheckManifest: harness.CheckManifest{
		ID: "isolate", Status: "active", Kind: "review_principle", Slot: "methodology_design", TargetRoles: []string{"methodology"}, Instruction: "Isolate the changed factor.", Timeout: 5,
		Trigger: harness.Trigger{ClaimTypes: types, Venue: "trial"}, Tests: harness.Pack{Positive: sample("two factors"), Hard: sample("one factor"), Clean: sample("controlled contrast")},
	}}
	next := v.Next(c)
	if err := next.CheckSlots(); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"methodology", "proof", "code", "literature"} {
		if strings.Contains(next.Instructions(c.Tests.Positive, role), c.Instruction) != (role == "methodology") {
			t.Fatal(role)
		}
	}
	dead := c
	dead.Trigger.Venue = "other"
	if r := Verify(t.Context(), v, Proposal{Plan: capability, Check: &dead}, nil, ""); r.Activation != "failed" || r.Adopted {
		t.Fatal(r)
	}
	other := c
	full := next
	for _, id := range []string{"second", "third"} {
		other.ID = id
		full = full.Next(other)
	}
	if err := full.CheckSlots(); err != nil {
		t.Fatal(err)
	}
	other.ID = "fourth"
	if err := full.Next(other).CheckSlots(); err == nil {
		t.Fatal("slot over capacity")
	}
	other.Replaces = []string{c.ID}
	if err := full.Next(other).CheckSlots(); err != nil {
		t.Fatal(err)
	}
	for _, s := range []harness.Stats{{Skipped: harness.AnchorCount}, {Triggers: 1, FalseAlarms: 1}} {
		if retired := evolve.Maintenance(next, map[string]harness.Stats{c.ID: s}, nil); retired == nil || retired.Status != "retired" {
			t.Fatal(retired)
		}
	}
	var alarm bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		flags := make([]bool, 12)
		flags[8] = true
		flags[11] = alarm && strings.Contains(req.Messages[1].Content, c.Instruction)
		b, _ := json.Marshal(map[string]any{"flags": flags})
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, b)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	for _, alarm = range []bool{false, true} {
		r, err := Evaluate(t.Context(), v, Proposal{Plan: capability, Check: &c}, nil, "", client, 0, false)
		if err != nil || r.Adopted || r.Activation != "passed" || len(r.Pairs) != 2 || r.TargetedGain == nil || *r.TargetedGain || (r.CleanPaper == "failed") != alarm {
			t.Fatal(r, err)
		}
	}
}
