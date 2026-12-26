package graph

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	rows, err := g.provider(t.Context(), "crossref", srv.URL, "2021-02-01", "topic")
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	srv.Close()
	rows, err = g.provider(t.Context(), "crossref", srv.URL, "2020-01-01", "topic")
	if err != nil || len(rows) != 1 || rows[0].ID != "old" {
		t.Fatal(rows, err)
	}
	rows, err = g.provider(t.Context(), "crossref", srv.URL, "2020-01-01", "offline")
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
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
	}{{"2024-12-31", 3}, {"2024-02-29", 2}, {"2024-02-28", 1}} {
		rows, err := g.provider(t.Context(), "openalex", srv.URL, tc.date, "topic")
		if err != nil || len(rows) != tc.count || rows[0].Retracted != (tc.count == 3) {
			t.Fatal(rows, err)
		}
		srv.Close()
	}
}
