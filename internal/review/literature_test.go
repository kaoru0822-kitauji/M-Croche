package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(req.Messages[1].Content, "body outside index") {
			t.Error("historian received full text")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, `{"timeline":"prior study","baseline_audit":"difference","characterization":"related","comparisons":[{"source":"earlier","relation":"baseline_discrepancy","prior_line":2,"claim_id":1,"reason":"measured 12 vs 8","quote":"fabrication"}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	s := session{p: paper.Bundle{Title: "trial", Lines: append(make([]string, 20), "body outside index"), Date: "2024-01-01"}, graph: g}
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

func TestGroundNormalizedQueries(t *testing.T) {
	g, err := graph.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.Offline = true
	p := paper.Bundle{Date: "2026-01-01", References: []paper.Reference{{Title: "A title!"}, {Title: "A TITLE"}, {DOI: "10.1234/x"}}, Lines: []string{"https://doi.org/10.1234/X."}}
	_, stats, err := ground(t.Context(), p, g)
	if err != nil || stats.Queries != 2 {
		t.Fatal(stats, err)
	}
}
