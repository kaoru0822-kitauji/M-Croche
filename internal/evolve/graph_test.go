package evolve

import (
	"fmt"
	"github.com/Mila/M-Croche/internal/harness"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

func TestPostReviewMemory(t *testing.T) {
	dir := t.TempDir()
	g, err := graph.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Remember(graph.Node{ID: "previous", Text: "uses paired measurements\nA 14", PubDate: "2024-01-01"}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, `{"mechanisms":[{"line":1,"summary":"paired"}],"assumptions":[{"line":1,"summary":"pairs"}],"baselines":[{"line":2,"model":"A","metric":"units","benchmark":"bench","score":"14","protocol":"matched"},{"line":2,"model":"B","metric":"units","benchmark":"bench","score":"23","protocol":"matched"}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	p := paper.Bundle{ID: "new", Date: "2024-02-01", Lines: []string{"paired observations", "A 14"}}
	a := review.Artifact{Claims: review.ClaimMap{{Statement: "paired observations"}}, PriorIDs: []string{"previous"}, Comparisons: []review.Comparison{{KnowledgeGap: true, Claim: 1, SubmissionLine: 1, SubmissionQuote: p.Lines[0], PriorClaim: "pairs", Scope: "measurements", Source: "previous", Relation: "extends", Quote: "uses paired measurements"}}}
	routine := a.Comparisons[0]
	routine.KnowledgeGap = false
	a.Comparisons = append(a.Comparisons, routine)
	var u llm.Usage
	if err := Remember(t.Context(), c, g, p, a, &u); err != nil {
		t.Fatal(err)
	}
	f := NewFeedback(harness.Version{}, nil)
	f.Review(a, p, g)
	if len(f.Events) != 2 || len(g.Query("2024-02-02", "").Edges) != 0 {
		t.Fatal(f, err)
	}
	edge, err := f.Edge(Choice{Reference: "relation-2"}, 1)
	if err != nil || edge.ID != "new-2" || edge.Quote != "uses paired measurements" {
		t.Fatal(edge, err)
	}
	if err := g.Append(p.Date, edge); err != nil {
		t.Fatal(err)
	}
	g, err = graph.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if u.Calls != 2 || len(g.Query(p.Date, "").Edges) != 0 {
		t.Fatal("incorrect extraction or leaked edge")
	}
	hits := g.Query("2024-02-02", "")
	if len(hits.Edges) != 1 || len(hits.Nodes) != 2 {
		t.Fatal(hits)
	}
	for _, n := range hits.Nodes {
		if len(n.Mechanisms) != 1 || len(n.Assumptions) != 1 || len(n.Baselines) != 1 || n.Baselines[0].Quote != "A 14" || !n.Mechanisms[0].Provisional || !n.Assumptions[0].Provisional || !n.Baselines[0].Provisional {
			t.Fatal(n)
		}
	}
}
