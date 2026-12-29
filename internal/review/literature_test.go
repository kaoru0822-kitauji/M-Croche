package review

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
)

func TestPriorWorkSelection(t *testing.T) {
	g, err := graph.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.Offline = true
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
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	s := session{p: paper.Bundle{Title: "trial", Lines: append(make([]string, 20), "body outside index"), Date: "2024-01-01"}, graph: g}
	a := Artifact{Claims: ClaimMap{{Statement: "trial", Targets: []string{"results"}}}}
	if _, err := s.literature(t.Context(), c, &a, nil); err != nil {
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

func TestExternalPriorDossier(t *testing.T) {
	g, err := graph.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultClient
	defer func() { http.DefaultClient = old }()
	calls := 0
	http.DefaultClient = &http.Client{Transport: providerTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		body := ""
		status := 200
		switch r.URL.Host {
		case "api.crossref.org":
			body = `{"message":{"items":[{"DOI":"10.1234/a","title":["Renamed"],"published":{"date-parts":[[2020]]},"abstract":"Routing."},{"DOI":"10.1234/b","title":["ROUTING!"],"published":{"date-parts":[[2020]]},"abstract":"Routing."}]}}`
		case "api.openalex.org":
			status = 429
		case "export.arxiv.org":
			if q := r.URL.Query().Get("search_query"); !strings.Contains(q, "(abs:routing AND abs:memory AND abs:compression)") {
				t.Error(q)
			}
			body = `<feed>
<entry><id>http://arxiv.org/abs/2201.00001v1</id><title>Earlier title</title><published>2022-01-01T00:00:00Z</published><summary>Routing.</summary></entry>
<entry><id>http://arxiv.org/abs/2301.00002v1</id><title>Earlier routing</title><published>2023-01-02T00:00:00Z</published><summary>We route memory. Routing helped.</summary></entry>
<entry><id>http://arxiv.org/abs/2401.00002v1</id><title>Later routing</title><published>2024-01-01T00:00:00Z</published><summary>Routing.</summary></entry></feed>`
		default:
			t.Error(r.URL.Host)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Messages[0].Content != historian || !strings.Contains(req.Messages[1].Content, "2: We route memory.\n3: Routing helped.") {
			t.Error("missing numbered abstract")
		}
		answer := `{"timeline":"earlier work","baseline_audit":"unknown","characterization":"extends","comparisons":[{"source":"arXiv:2301.00002v1","relation":"extends","claim_id":1,"prior_line":2,"reason":"shared memory routing"}]}`
		if len(req.Messages) == 2 {
			answer = strings.Replace(answer, "arXiv:2301.00002v1", "2301.00002", 1)
		} else {
			for _, rule := range []string{"arXiv:2301.00002v1", "prior_line 1–3", "claim_id 1–1", graph.Relations} {
				if !strings.Contains(req.Messages[3].Content, rule) {
					t.Error(req.Messages[3].Content)
				}
			}
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	})
	s := session{graph: g, p: paper.Bundle{Title: "Routing", ID: "paper_2201_00001", DOI: "https://doi.org/10.1234/A", Date: "2024-01-01"}}
	a := Artifact{PriorQueries: []string{"routing memory compression efficiency"}, Claims: ClaimMap{{Statement: "memory routing"}}}
	if _, err := s.literature(t.Context(), client, &a, nil); err != nil {
		t.Fatal(err)
	}
	if a.Online.Calls != 2 || len(a.Friction) != 1 || a.Friction[0].Kind != "comparison_repair" || len(a.Grounding.Errors) != 1 || len(a.PriorIDs) != 1 || len(a.Comparisons) != 1 || a.Comparisons[0].Quote != "We route memory." || !strings.Contains(a.Dossier, "2023-01-02") {
		t.Fatal(a)
	}
	if !strings.Contains(string(s.tools()), `"enum":["arXiv:2301.00002v1"]`) {
		t.Fatal("prior tool omitted exact source IDs")
	}
	g.Offline = true
	offline := Artifact{Claims: a.Claims, PriorQueries: a.PriorQueries}
	refs := []graph.Node{{ID: "reference", Title: "Reference", Text: "Reference\nMemory routing.", PubDate: "2023-01-01"}}
	if _, err := s.literature(t.Context(), client, &offline, refs); err != nil || calls != 3 || len(offline.PriorIDs) != 2 || len(offline.Comparisons) != 1 || offline.Comparisons[0] != a.Comparisons[0] {
		t.Fatal(offline.PriorIDs, calls, err)
	}
}
