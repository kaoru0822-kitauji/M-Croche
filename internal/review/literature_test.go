package review

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Mila/Holmes/internal/graph"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

func TestPriorWorkSelection(t *testing.T) {
	g, err := graph.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []graph.Node{{ID: "earlier", PubDate: "2023-12-31", Text: "trial\nmeasured 12"}, {ID: "same", PubDate: "2024-01-01", Text: "trial"}} {
		if err := g.Remember(n); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, `{"timeline":"prior study","baseline_audit":"difference","comparisons":[{"source":"earlier","relation":"baseline_discrepancy","prior_line":2,"claim_id":1,"reason":"measured 12 vs 8","quote":"fabrication"}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	s := session{p: paper.Bundle{Title: "trial", Date: "2024-01-01"}, graph: g}
	a := Artifact{Claims: ClaimMap{{Statement: "trial", Targets: []string{"results"}}}}
	if _, err := s.literature(t.Context(), c, &a); err != nil {
		t.Fatal(err)
	}
	if len(a.Rounds) != 3 || len(a.PriorIDs) != 1 || len(a.Comparisons) != 1 || a.Comparisons[0].Quote != "measured 12" {
		t.Fatal(a)
	}
	var call llm.Call
	call.Function.Name = "fetch_prior_work"
	call.Function.Arguments = `{"id":"same"}`
	if _, _, err := s.tool(t.Context(), call); err == nil {
		t.Fatal("same-day source")
	}
	call.Function.Arguments = `{"id":"earlier","start":2}`
	if text, _, err := s.tool(t.Context(), call); err != nil || text != "2: measured 12\n" {
		t.Fatal(text, err)
	}
}
