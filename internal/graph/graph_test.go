package graph

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestQueryEnforcesBothDates(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "nodes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []Node{{ID: "a", PubDate: "2025-01-01"}, {ID: "b", PubDate: "2025-01-02"}, {ID: "future", PubDate: "2025-01-04"}} {
		n.Text = "prior text"
		n.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(n.Text)))
		if err := json.NewEncoder(f).Encode(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	g, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := Edge{ID: "link", From: "a", To: "b", Quote: "prior", SourceDate: "2025-01-03"}
	if g.Verify("2025-01-02", e) {
		t.Fatal("future source verified")
	}
	if err := g.Append("2025-01-03", e); err != nil {
		t.Fatal(err)
	}
	e.Quote = "fabricated"
	if g.Verify("2025-01-03", e) {
		t.Fatal("missing quote verified")
	}
	e.ID = "second"
	e.Quote = "prior"
	e.From = "future"
	if err := g.Append("2025-01-04", e); err != nil {
		t.Fatal(err)
	}
	g, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		date         string
		nodes, edges int
	}{{"invalid", 0, 0}, {"2025-01-02", 2, 0}, {"2025-01-03", 2, 1}, {"2025-01-04", 3, 2}} {
		r := g.Query(tc.date, "prior")
		if len(r.Nodes) != tc.nodes || len(r.Edges) != tc.edges {
			t.Fatalf("%s: %+v", tc.date, r)
		}
	}
}
