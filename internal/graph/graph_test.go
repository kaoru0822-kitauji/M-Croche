package graph

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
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
	e := Edge{FromQuote: "prior", FromClaim: "new proof", ToClaim: "previous proof", Scope: "finite", ID: "link", Assumption: "with exchangeability", From: "a", To: "b", Quote: "prior", Relation: "extends", SourceDate: "2025-01-02"}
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
	if len(g.Query("2025-01-04", "exchangeability").Edges) != 1 || len(g.Query("2025-01-04", "with").Edges) != 0 {
		t.Fatal("assumption query ignored content terms")
	}
	for _, tc := range []struct {
		date         string
		nodes, edges int
	}{{"invalid", 0, 0}, {"2025-01-02", 1, 0}, {"2025-01-03", 2, 0}, {"2025-01-04", 2, 1}, {"2025-01-05", 3, 2}} {
		r := g.Query(tc.date, "prior")
		if len(r.Nodes) != tc.nodes || len(r.Edges) != tc.edges {
			t.Fatalf("%s: %+v", tc.date, r)
		}
	}
}

func TestSearchTemporalCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"items":[
 {"DOI":"old","title":["Early"],"published":{"date-parts":[[2020,1,1]]}},
 {"DOI":"late","title":["Late"],"published":{"date-parts":[[2021,2,1]]}},
 {"DOI":"uncertain","title":["Undated month"],"published":{"date-parts":[[2021]]}},
 {"DOI":"missing","title":["Undated"]}]}}`)
	}))
	defer srv.Close()
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	search := g.NewSearchSession()
	rows, err := search.provider(t.Context(), "crossref", srv.URL, "2021-02-01", "topic")
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	srv.Close()
	g.Offline = true
	rows, err = search.provider(t.Context(), "crossref", srv.URL, "2020-01-02", "topic")
	if err != nil || len(rows) != 1 || rows[0].ID != "old" {
		t.Fatal(rows, err)
	}
	for _, q := range []string{"topic", "missing"} {
		if rows, err := search.provider(t.Context(), "crossref", srv.URL, "2020-01-01", q); err != nil || len(rows) != 0 {
			t.Fatal(rows, err)
		}
	}
	g.Offline = false
	rows, err = search.provider(t.Context(), "crossref", srv.URL, "2020-01-01", "offline")
	if err == nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestProviderCredentialsAndCache(t *testing.T) {
	const mail = "reader+reviews@example.org"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		agent, address, key := "M-Croche/1.0", "", ""
		if q.Get("search") == "configured" || q.Get("query.bibliographic") == "configured" {
			agent, address = "M-Croche/1.0 (mailto:"+mail+")", mail
			if r.URL.Path == "/openalex" {
				key = "test-key"
			}
		}
		if r.UserAgent() != agent || q.Get("mailto") != address || q.Get("api_key") != key {
			t.Errorf("unexpected provider request %q %s", r.UserAgent(), r.URL)
		}
		fmt.Fprint(w, `{"message":{"items":[{"DOI":"one","title":["First"],"published":{"date-parts":[[2020]]}}]},"results":[{"id":"two","title":"Second","publication_year":2020}]}`)
	}))
	defer srv.Close()
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.providerBase = map[string]string{"crossref": srv.URL + "/crossref", "openalex": srv.URL + "/openalex"}
	search := func(query, address, key string) {
		t.Helper()
		t.Setenv("MCROCHE_LITERATURE_MAILTO", address)
		t.Setenv("MCROCHE_OPENALEX_API_KEY", key)
		if rows, err := g.Search(t.Context(), "2021-01-01", query); err != nil || len(rows) != 2 {
			t.Fatal(rows, err)
		}
	}
	search("anonymous", "", "")
	search("anonymous", mail, "test-key")
	search("configured", mail, "test-key")
	search("configured", "other@example.org", "changed-key")
	if calls.Load() != 4 {
		t.Fatalf("expected one live request per provider and query, got %d", calls.Load())
	}
}

func TestOpenAlexCutoff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[
 {"id":"A","title":"First","publication_date":"2023-12-31","is_retracted":true,"updated_date":"2024-04-04"},
 {"id":"B","title":"Second","publication_date":"2024-02"},
 {"id":"C","title":"Third","publication_year":2024},
 {"id":"D","title":"Undated"}]}`)
	}))
	defer srv.Close()
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		date  string
		count int
	}{{"2025-01-01", 3}, {"2024-03-01", 2}, {"2024-02-29", 1}, {"2024-02-28", 1}} {
		rows, err := g.NewSearchSession().provider(t.Context(), "openalex", srv.URL, tc.date, "topic")
		if err != nil || len(rows) != tc.count || rows[0].Retracted != (tc.count == 3) {
			t.Fatal(rows, err)
		}
		srv.Close()
	}
}

func TestGroundedMemoryAndReadBudget(t *testing.T) {
	dir := t.TempDir()
	g, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := Node{ID: "source", Text: "A yielded 15 units.", PubDate: "2025-01-02"}
	f := Fact{Summary: "A", Quote: n.Text, Date: n.PubDate}
	n.Mechanisms = []Fact{f}
	n.Baselines = []BaselineAnchor{{Fact: f, Model: "A", Benchmark: "trial", Metric: "units", Score: "17", Protocol: "test"}}
	if err := g.Remember(n); err == nil {
		t.Fatal("accepted unsupported score")
	}
	n.Baselines[0].Score = "15"
	n.Mechanisms[0].Date = "2025-01-01"
	if err := g.Remember(n); err == nil {
		t.Fatal("backdated fact")
	}
	n.Mechanisms[0].Date = n.PubDate
	if err := g.Remember(n); err != nil {
		t.Fatal(err)
	}
	g, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	g.Offline = true
	for _, date := range []string{"2025-01-01", n.PubDate} {
		if _, err := g.FetchPrior(date, []string{n.ID}); err == nil {
			t.Fatal("leaked full text")
		}
		if rows, err := g.Search(t.Context(), date, n.ID); err != nil || len(rows) != 0 {
			t.Fatal(rows, err)
		}
	}
	const cutoff = "2025-01-03"
	if _, err := g.FetchPrior(cutoff, []string{n.ID, n.ID, n.ID, n.ID}); err == nil {
		t.Fatal("uncapped")
	}
	rows, err := g.FetchPrior(cutoff, []string{n.ID})
	if err != nil || rows[0].Text != n.Text || g.Query(cutoff, "units").Nodes[0].Text != "" {
		t.Fatal(rows, err)
	}
}

func TestContentRetrieval(t *testing.T) {
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []Node{
		{ID: "a", Text: "We report the tides and currents.", PubDate: "2023-01-01"},
		{ID: "b", Text: "We report phase drift, oscillations.", PubDate: "2023-01-01"},
		{ID: "c", Text: "We report tides and currents.", PubDate: "2023-01-01"},
		{ID: "e", Text: "We report spatial distributions.", PubDate: "2023-01-01"},
		{ID: "d", Text: "We report cellular growth.", PubDate: "2024-01-01"},
	} {
		if err := g.Remember(n); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"the of and we this with from ALL", "We report the cellular growth of this culture.", "report report report growth"} {
		if hits := g.Query("2024-01-01", q); len(hits.Nodes)+len(hits.Edges) != 0 {
			t.Fatal(q, hits)
		}
	}
	hits := g.Query("2024-01-01", "DRIFT: oscillations, currents-tides.")
	if len(hits.Nodes) != 3 || hits.Nodes[0].ID != "b" || hits.Nodes[1].ID != "a" {
		t.Fatal(hits)
	}
}

func TestSearchTransientDegradation(t *testing.T) {
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer failSrv.Close()
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[{"id":"A","title":"Prior Work","publication_date":"2023-05-01"}]}`)
	}))
	defer okSrv.Close()

	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.providerBase = map[string]string{"crossref": failSrv.URL, "openalex": okSrv.URL}
	rows, err := g.Search(t.Context(), "2024-01-01", "Prior Work")
	if err != nil || len(rows) != 1 || rows[0].ID != "A" {
		t.Fatalf("expected graceful fallback to healthy provider, got rows=%+v err=%v", rows, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := g.Search(ctx, "2024-01-01", "cancelled query"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestProviderCircuitLifetime(t *testing.T) {
	var cross, alex atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("search") {
			alex.Add(1)
			fmt.Fprint(w, `{"results":[{"id":"A","title":"Other","publication_date":"2020-01-01"}]}`)
			return
		}
		switch cross.Add(1) {
		case 3:
			fmt.Fprint(w, `{"message":{"items":[{"DOI":"C","title":["Cached"],"published":{"date-parts":[[2021,1,1]]}}]}}`)
		case 4, 6:
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.providerBase = map[string]string{"crossref": srv.URL, "openalex": srv.URL}
	s := g.NewSearchSession()
	for i := 1; i <= 9; i++ {
		rows, err := s.Search(t.Context(), "2022-01-01", fmt.Sprint(i))
		if err != nil || len(rows) == 0 || rows[len(rows)-1].ID != "A" {
			t.Fatal(rows, err)
		}
	}
	if cross.Load() != 5 || alex.Load() != 9 {
		t.Fatal(cross.Load(), alex.Load())
	}
	for date, want := range map[string]int{"2022-01-01": 2, "2021-01-01": 1} {
		rows, err := s.Search(t.Context(), date, "3")
		if err != nil || len(rows) != want {
			t.Fatal(rows, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Search(ctx, "2022-01-01", "3"); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := g.NewSearchSession().Search(t.Context(), "2022-01-01", "new"); err != nil || cross.Load() != 6 {
		t.Fatal(cross.Load(), err)
	}
}

func TestSearchSessionPacingAnd429Tolerance(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("search") {
			fmt.Fprint(w, `{"results":[]}`)
			return
		}
		if hits.Add(1) <= 4 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{"message":{"items":[{"DOI":"ok","title":["Recovered"],"published":{"date-parts":[[2021,1,1]]}}]}}`)
	}))
	defer srv.Close()
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.providerBase = map[string]string{"crossref": srv.URL, "openalex": srv.URL}
	s := g.NewSearchSession()
	// Four consecutive 429s must NOT prematurely trip the circuit; the 5th recovers.
	for i := 1; i <= 5; i++ {
		rows, err := s.Search(t.Context(), "2022-01-01", fmt.Sprintf("q%d", i))
		if err != nil {
			t.Fatal(err)
		}
		if i == 5 && (len(rows) != 1 || rows[0].ID != "ok") {
			t.Fatalf("expected recovery on 5th query after 4x429, got %+v", rows)
		}
	}
}

func TestLookupDOI(t *testing.T) {
	const id = "10.1234/abc"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/works/" + id:
			fmt.Fprint(w, `{"message":{"DOI":"10.1234/abc","title":["Work"],"published":{"date-parts":[[2022]]}}}`)
		case "/works/https://doi.org/" + id:
			fmt.Fprint(w, `{"id":"paper","doi":"https://doi.org/10.1234/abc","title":"Work","publication_year":2022}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.providerBase = map[string]string{"crossref": srv.URL + "/works", "openalex": srv.URL + "/works"}
	hits, err := g.Search(t.Context(), "2023-01-01", id)
	if err != nil || len(hits) != 2 || hits[0].ID != id || hits[1].ID != id {
		t.Fatal(hits, err)
	}
}

func TestRollingProviderLimit(t *testing.T) {
	s := new(Graph).NewSearchSession()
	for range 6 {
		s.record(t.Context(), "test", httpStatusError{code: 429})
		s.record(t.Context(), "test", nil)
	}
	if ready, err := s.waitPace(t.Context(), "test"); ready || err != nil || len(s.Errors()) != 6 {
		t.Fatal(ready, err)
	}
	date := time.Now().Add(20 * time.Second).UTC().Format(http.TimeFormat)
	if retryAfter("60") != 30*time.Second || retryAfter(date) < 18*time.Second {
		t.Fatal("bad cooldown")
	}
	if !slices.Equal(terms("RL MoE GNN MLP we and to"), []string{"rl", "moe", "gnn", "mlp"}) {
		t.Fatal("lost technical acronyms")
	}
}

func TestProviderAbstracts(t *testing.T) {
	for name, raw := range map[string]string{
		"openalex": `{"results":[{"id":"test","title":"Study","publication_date":"2023-01-01","abstract_inverted_index":{"Next.":[3],"First":[0],"&":[1],"second.":[2]}}]}`,
		"crossref": `{"message":{"items":[{"DOI":"test","title":["Study"],"published":{"date-parts":[[2023,1,1]]},"abstract":"<jats:p>First &amp; <i>second.</i> Next.</jats:p>"}]}}`,
		"arxiv": `<feed xmlns="http://www.w3.org/2005/Atom"><entry><title>Study</title><id>https://arxiv.org/abs/2301.00001v1</id><published>2023-01-01T12:00:00Z</published><summary>First &amp;
second. Next.</summary></entry><entry><id>http://arxiv.org/abs/2212.00001v2</id><title>Revised</title><published>2022-12-01T12:00:00Z</published><updated>2023-01-02T12:00:00Z</updated></entry></feed>`,
	} {
		hits, err := decodeWorks([]byte(raw), name, "2023-01-02")
		if err != nil || len(hits) != 1 || hits[0].Text != "Study\nFirst & second.\nNext." || hits[0].validate() != nil {
			t.Fatal(name, hits, err)
		}
		if hits, err = decodeWorks([]byte(raw), name, "2023-01-01"); err != nil || len(hits) != 0 {
			t.Fatal(name, hits, err)
		}
	}
	if _, err := abstract(map[string][]int{"a": {0}, "b": {0}}); err == nil {
		t.Fatal("ambiguous abstract")
	}
}

func TestRankPriorAbstracts(t *testing.T) {
	hits := []Node{
		{ID: "incidental", Title: "Control", Text: "Control\nRandom allocation."},
		{ID: "central", Title: "Routing", Text: "Routing\nAdaptive memory using recurrent state."},
		{ID: "metadata", Title: "Adaptive memory routing", Text: "Adaptive memory routing"},
	}
	got := RankPriors(hits, []string{"Memory routing", "Adaptive routing by random allocation", "Adaptive memory control"})
	if len(got) != 2 || got[0].ID != "central" {
		t.Fatal(got)
	}
}

func TestDiscoverIsolatesProviderData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Has("query.title"):
			if q.Get("select") != "DOI,title,published,abstract,author,updated-by" {
				t.Error(q)
			}
			fmt.Fprint(w, `{"message":{"items":[{"DOI":"withdrawn","title":["Study"],"abstract":"memory routing","author":[{"family":"Chao"}],"published":{"date-parts":[[2020]]},"updated-by":[{"type":"retraction","updated":{"date-parts":[[2021]]}}]}]}}`)
		case q.Has("search"):
			fmt.Fprint(w, `{"results":[{"id":"invalid","title":"Study","publication_year":2020,"abstract_inverted_index":{"both":[0],"here":[0]}},{"id":"good","title":"Result","publication_year":2020,"abstract_inverted_index":{"memory":[0]}}]}`)
		default:
			fmt.Fprint(w, `<html>unavailable</html>`)
		}
	}))
	defer srv.Close()
	g, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.providerBase = map[string]string{"crossref": srv.URL, "openalex": srv.URL, "arxiv": srv.URL}
	s := g.NewSearchSession()
	hits, err := s.Discover(t.Context(), "2023-01-01", "Study", []string{"memory"})
	if err != nil || len(hits) != 2 || !slices.Equal(hits[0].Authors, []string{"Chao"}) || !hits[0].Retracted {
		t.Fatal(hits, err)
	}
	if got := RankPriors(hits, []string{"memory"}); len(got) != 1 || got[0].ID != "good" {
		t.Fatal(got)
	}
	notes := s.Errors()
	if len(notes) != 2 || !strings.Contains(notes[0], "work invalid") || !strings.Contains(notes[1], "arxiv") {
		t.Fatal(notes)
	}
}

type brokenProvider struct{ err error }

func (b brokenProvider) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "api.openalex.org" {
		return nil, b.err
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestDiscoverNetworkAndJSONErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("query.title") {
			fmt.Fprint(w, "{")
			return
		}
		fmt.Fprint(w, `<feed><entry><id>http://arxiv.org/abs/2101.00001v1</id><title>Study</title><published>2021-01-01T00:00:00Z</published><summary>Memory.</summary></entry></feed>`)
	}))
	defer srv.Close()
	old := http.DefaultClient
	defer func() { http.DefaultClient = old }()
	for _, failure := range []error{syscall.EPIPE, syscall.ECONNRESET} {
		http.DefaultClient = &http.Client{Transport: brokenProvider{failure}}
		g, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		g.providerBase = map[string]string{"crossref": srv.URL, "arxiv": srv.URL}
		s := g.NewSearchSession()
		hits, err := s.Discover(t.Context(), "2023-01-01", "Study", []string{"memory"})
		notes := s.Errors()
		if err != nil || len(hits) != 1 || hits[0].Provider != "arxiv" || len(notes) != 2 || !strings.Contains(notes[0], "crossref") || !strings.Contains(notes[1], failure.Error()) {
			t.Fatal(hits, notes, err)
		}
	}
}

func TestRevisionHistory(t *testing.T) {
	dir := t.TempDir()
	g, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []Node{{ID: "a", Text: "proof removes boundedness", PubDate: "2021-01-01"}, {ID: "b", Text: "assumes boundedness", PubDate: "2020-01-01"}} {
		if err := g.Remember(n); err != nil {
			t.Fatal(err)
		}
	}
	e := Edge{ID: "first", From: "a", To: "b", SourceDate: "2020-01-01", Relation: "extends", FromClaim: "bound", ToClaim: "bound", FromQuote: "removes boundedness", Quote: "assumes boundedness", Scope: "independent samples"}
	if err := g.Append("2021-01-01", e); err != nil {
		t.Fatal(err)
	}
	e.ID, e.Supersedes, e.Scope = "correction", "first", "martingale differences"
	if err := g.Append("2022-01-01", e); err != nil {
		t.Fatal(err)
	}
	g, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for date, want := range map[string]string{"2022-01-01": "first", "2022-01-02": "correction"} {
		if rows := g.Query(date, "boundedness").Edges; len(rows) != 1 || rows[0].ID != want {
			t.Fatal(date, rows)
		}
	}
	e.ID = "fork"
	if g.Verify("2023-01-01", e) {
		t.Fatal("branched stale revision")
	}
	e.Supersedes, e.FromQuote = "correction", "fabricated"
	if g.Verify("2023-01-01", e) {
		t.Fatal("fabricated source")
	}
	e.ID, e.FromQuote, e.Scope = "restored", "removes boundedness", "independent samples"
	if err := g.Append("2022-01-01", e); err != nil {
		t.Fatal(err)
	}
	g, err = Open(dir)
	if err != nil || g.Query("2022-01-02", "").Edges[0].ID != "restored" || g.Query("2022-01-01", "").Edges[0].ID != "first" {
		t.Fatal(err)
	}
}
