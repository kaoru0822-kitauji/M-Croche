package gate

import (
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/evolve"
	"github.com/Mila/M-Croche/internal/harness"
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
}
