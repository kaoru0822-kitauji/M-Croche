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
	"github.com/Mila/M-Croche/internal/harness"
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
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, `{"timeline":"prior study","baseline_audit":"difference","characterization":"related","comparisons":[{"source":"earlier","relation":"baseline_discrepancy","scope":"trial","prior_claim":"measured trial","submission_line":1,"prior_line":2,"claim_id":1,"reason":"measured 12 vs 8","quote":"fabrication"}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	s := session{p: paper.Bundle{Title: "trial", Lines: append(append([]string{"measured 8"}, make([]string, 19)...), "body outside index"), Date: "2024-01-01"}, graph: g}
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
		answer := `{"timeline":"earlier work","baseline_audit":"unknown","characterization":"extends","comparisons":[{"source":"arXiv:2301.00002v1","relation":"extends","claim_id":1,"scope":"trial","prior_claim":"measured trial","submission_line":1,"prior_line":2,"reason":"shared memory routing"}]}`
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
	s := session{graph: g, p: paper.Bundle{Title: "Routing", Lines: []string{"memory routing"}, ID: "paper_2201_00001", DOI: "https://doi.org/10.1234/A", Date: "2024-01-01"}}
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

func TestSynthesisFieldGraphCutoff(t *testing.T) {
	g, err := graph.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.Offline = true
	p := paper.Bundle{ID: "submission", Title: "trial", Date: "2024-01-01", Lines: []string{"trial"}}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		system, data := req.Messages[0].Content, req.Messages[1].Content
		if strings.Contains(data, "future") || strings.Contains(data, "same-day") {
			t.Error("temporal leak", data)
		}
		answer := `{"findings":[],"support":[],"coverage":[{"status":"completed","check":"reviewed"}]}`
		switch {
		case system == mapPrompt:
			answer = validMap
		case system == historian:
			answer = `{"timeline":"trial","baseline_audit":"control","characterization":"related","comparisons":[{"source":"prior","relation":"extends","scope":"trial","prior_claim":"measured trial","submission_line":1,"prior_line":1,"claim_id":1,"reason":"earlier trial"}]}`
		case system == synthesisPrompt:
			if strings.Contains(data, `"field_graph"`) {
				t.Error("unexpected graph")
			}
			answer = validSynthesis
		case strings.HasPrefix(system, synthesisPrompt):
			var in synthesisInput
			if err := json.Unmarshal([]byte(data), &in); err != nil || len(in.Relations) != 1 || in.Relations[0].Quote != "trial control" || in.Relations[0].SourceDate != "2021-01-01" || in.Relations[0].FromDate != "2022-01-01" {
				t.Error("missing dated evidence", err, in.Relations)
			}
			answer = judgmentWith(`{"graph_novelty":[{"reason":"Control predates the submission","cited_ids":["G1"]}],` + validVerdict[1:])
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	})
	run := func(enabled bool) Artifact {
		a, _, err := Run(t.Context(), client, p, harness.Version{}, g, Options{Settings: Settings{FieldGraph: enabled}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := run(true); a.Synthesis == nil || len(a.Relations) != 0 {
		t.Fatal("empty graph")
	}
	for _, n := range []graph.Node{
		{ID: "prior", PubDate: "2021-01-01", Text: "trial control"},
		{ID: "neighbor", PubDate: "2022-01-01", Text: "new protocol"},
		{ID: "future", PubDate: "2025-01-01", Text: "future change"},
	} {
		if err := g.Remember(n); err != nil {
			t.Fatal(err)
		}
	}
	edge := graph.Edge{FromQuote: "new protocol", FromClaim: "protocol", ToClaim: "control", Scope: "trial", ID: "valid", From: "neighbor", To: "prior", Relation: "extends", SourceDate: "2021-01-01", Quote: "trial control"}
	if err := g.Append("2023-01-01", edge); err != nil {
		t.Fatal(err)
	}
	edge.ID = "same-day"
	if err := g.Append(p.Date, edge); err != nil {
		t.Fatal(err)
	}
	edge.FromQuote = "future change"
	edge.ID, edge.From = "future-edge", "future"
	if err := g.Append("2025-02-01", edge); err != nil {
		t.Fatal(err)
	}
	off, on := run(false), run(true)
	if len(off.Relations) != 0 || len(off.Comparisons) != 1 || len(on.Comparisons) != 1 || on.Comparisons[0] != off.Comparisons[0] || len(on.Synthesis.GraphNovelty) != 1 {
		t.Fatal(off.Comparisons, on.Comparisons, on.Relations)
	}
	for _, raw := range []string{validSynthesis, judgmentWith(`{"graph_novelty":[{"reason":"unsourced","cited_ids":[]}],` + validVerdict[1:]), judgmentWith(`{"graph_novelty":[{"reason":"unknown","cited_ids":["G2"]}],` + validVerdict[1:])} {
		if _, err := on.parseSynthesis(raw); err == nil {
			t.Error("accepted unsourced novelty")
		}
	}
}

func TestExternalDiscoveryReserve(t *testing.T) {
	local := []graph.Node{{ID: "a", Text: "method"}, {ID: "b", Text: "method"}, {ID: "c", Text: "method"}}
	external := []graph.Node{{ID: "d", Text: "method with extended hypothesis"}}
	if got := selectPriors(local, external, []string{"method"}); len(got) != graph.MaxPrior || got[2].ID != "d" {
		t.Fatal(got)
	}
	if got := selectPriors(local, external, []string{"method extended hypothesis"}); got[0].ID != "d" {
		t.Fatal(got)
	}
}
