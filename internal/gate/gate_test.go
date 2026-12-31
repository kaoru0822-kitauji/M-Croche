package gate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	v0 "github.com/Mila/M-Croche/checks/v0"
	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
)

var capability = Protocol{Purpose: Capability, Trials: 2, Loss: "none"}

func TestThreeAxes(t *testing.T) {
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	seed := checks[0]
	v := harness.Version{Name: "v0", Checks: []harness.Check{seed}}
	run := func(c harness.Check) Result {
		return Verify(t.Context(), v, Proposal{Plan: capability, Check: &c}, nil, "")
	}
	if r := run(seed); r.Adopted || r.Identity != "unchanged" || r.Targeted != "passed" || r.Regression != "passed" {
		t.Fatal(r)
	}
	// The new plugin sorts before the seed. Regression must match the old ID.
	c := seed
	c.ID = "bad-total"
	c.Trigger.Pattern = "."
	c.Tests.Positive.Lines = []string{"total is negative"}
	c.Files = map[string]string{"run.py": `import sys, json, os
assert "PRIVATE_TEST" not in os.environ
line=json.load(sys.stdin)["paper_lines"][0]
hits=[]
if "negative" in line:
    hits=[dict(category="numeric",severity="major",line_refs=[1],claim=line,evidence="negative total",status="verified")]
json.dump(dict(triggered=True,findings=hits,error=""),sys.stdout)`}
	t.Setenv("PRIVATE_TEST", "hidden")
	if r := run(c); r.Adopted || r.Regression != "inconclusive" || r.Candidate != "v1" {
		t.Fatal(r)
	}
	pair := Test{}
	pair.Transfer.Input = c.Tests.Positive
	pair.Exception.Input = c.Tests.Hard
	pair.Transfer.Category = "numeric"
	pair.Transfer.Line = 1
	if err := pluginContract(t.Context(), c, pair); err != nil {
		t.Fatal(err)
	}
	pair.Transfer.Input.Lines = append(pair.Transfer.Input.Lines, "Another variable is negative")
	pair.Transfer.Line = 2
	if err := pluginContract(t.Context(), c, pair); err == nil {
		t.Fatal("accepted the wrong location")
	}
	pair.Transfer.Line = 1
	pair.Transfer.Category = "math"
	if err := pluginContract(t.Context(), c, pair); err == nil {
		t.Fatal("accepted the wrong defect")
	}
	for i := range 3 {
		bad := c
		switch i {
		case 0:
			bad.Tests.Positive = seed.Tests.Hard
		case 1:
			bad.Tests.Hard = c.Tests.Positive
		case 2:
			bad.Tests.Clean = c.Tests.Positive
		}
		if r := run(bad); r.Adopted || r.Targeted != "failed" || r.Regression != "passed" {
			t.Fatal(r)
		}
	}
	c.ID = seed.ID
	if r := run(c); r.Adopted || r.Targeted != "passed" || r.Regression != "regressed" {
		t.Fatal(r)
	}
}

func TestEdgeGate(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "nodes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		n := graph.Node{ID: id, PubDate: "2025-01-01", Text: "proof", Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("proof")))}
		if err := json.NewEncoder(f).Encode(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	g, err := graph.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	date := "2025-02-01"
	edge := graph.Edge{FromQuote: "proof", FromClaim: "new proof", ToClaim: "previous proof", Scope: "finite", ID: "edge", From: "a", To: "b", Relation: "extends", SourceDate: "2025-01-01", Quote: "proof"}
	run := func(g *graph.Graph, e graph.Edge) Result {
		return Verify(t.Context(), harness.Version{Name: "v0"}, Proposal{Plan: Protocol{Purpose: Revision, Loss: "none", Trials: 2}, Edge: &e}, g, date)
	}
	if r := run(nil, edge); r.Adopted || r.Targeted != "failed" {
		t.Fatal(r)
	}
	bad := edge
	bad.Quote = "invented"
	if r := run(g, bad); r.Adopted || r.Targeted != "failed" {
		t.Fatal(r)
	}
	bad = edge
	bad.SourceDate = "2025-02-02"
	if r := run(g, bad); r.Adopted || r.Targeted != "failed" {
		t.Fatal(r)
	}
	if r := run(g, edge); r.Adopted || r.Regression != "inconclusive" {
		t.Fatal(r)
	}
	if err := g.Append(date, edge); err != nil {
		t.Fatal(err)
	}
	if r := run(g, edge); r.Identity != "unchanged" || r.Adopted {
		t.Fatal(r)
	}
}

func TestInvalidRulePackIsRepairable(t *testing.T) {
	rule := harness.Check{CheckManifest: harness.CheckManifest{
		ID: "proof", Kind: "llm_rule", Status: "active", Timeout: 5, Instruction: "Validate the assumptions.",
		Trigger: harness.Trigger{Pattern: "proof"}, Tests: harness.Pack{
			Positive: harness.Input{Lines: []string{"proof omits assumption"}},
			Hard:     harness.Input{Lines: []string{"proof cites assumption"}},
		},
	}}
	r, err := Evaluate(t.Context(), harness.Version{Name: "v0"}, Proposal{Plan: capability, Check: &rule}, nil, "", nil, 1, false)
	if err != nil || r.Adopted || r.Targeted != "failed" || r.Regression != "inconclusive" || len(r.Details) == 0 {
		t.Fatal(r, err)
	}
}
