package graph

import (
	"cmp"
	"context"
	"errors"
	"log"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Discover searches beyond exact bibliography matches. Each provider receives
// one bounded query. Cache reads apply the same date cutoff as network reads.
func (s *SearchSession) Discover(ctx context.Context, date, title string, queries []string) ([]Node, error) {
	cutoff, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return nil, err
	}
	last := cutoff.AddDate(0, 0, -1)
	var clauses []string
	for _, q := range queries {
		if words := terms(q); len(words) > 0 {
			// Require only the leading concept in the provider search.
			// Keep all qualifiers for ranking, where they cannot erase recall.
			words = words[:min(3, len(words))]
			clauses = append(clauses, "(abs:"+strings.Join(words, " AND abs:")+")")
		}
	}
	var hits []Node
	for _, name := range []string{"crossref", "openalex", "arxiv"} {
		base := s.g.providerBase[name]
		if base == "" {
			base = "https://api." + name + ".org/works"
			if name == "arxiv" {
				base = "https://export.arxiv.org/api/query"
			}
		}
		var params url.Values
		switch name {
		case "crossref":
			params = url.Values{"query.title": {title}, "filter": {"until-pub-date:" + last.Format(time.DateOnly)}, "rows": {"12"}, "select": {"DOI,title,published,abstract,author,updated-by"}}
		case "openalex":
			params = url.Values{"search": {strings.Join(append([]string{title}, queries...), " OR ")}, "filter": {"to_publication_date:" + last.Format(time.DateOnly)}, "per_page": {"12"}}
		case "arxiv":
			if len(clauses) == 0 {
				continue
			}
			q := "(" + strings.Join(clauses, " OR ") + ") AND submittedDate:[199101010000 TO " + last.Format("20060102") + "2359]"
			params = url.Values{"search_query": {q}, "max_results": {"24"}}
		}
		rows, err := s.request(ctx, name, base+"?"+params.Encode(), date)
		var network *url.Error
		if errors.As(err, &network) {
			log.Printf("literature %s query skipped: %v", name, err)
			continue
		}
		if err != nil {
			return nil, err
		}
		hits = append(hits, rows...)
	}
	return hits, nil
}

// Rank by cosine similarity. Terms shared by several claims or the title
// and a search phrase carry more information than incidental words.
func RankPriors(hits []Node, queries []string) []Node {
	want := map[string]int{}
	for _, q := range queries {
		for _, w := range terms(q) {
			want[w]++
		}
	}
	type match struct {
		node  Node
		score float64
	}
	var ranked []match
	for _, n := range hits {
		if n.Text == n.Title || n.Text == "" || n.Retracted {
			continue
		}
		words := terms(n.Text)
		common := 0
		for _, w := range words {
			common += want[w]
		}
		if common > 0 {
			ranked = append(ranked, match{n, float64(common) / math.Sqrt(float64(len(words)))})
		}
	}
	slices.SortStableFunc(ranked, func(a, b match) int { return cmp.Compare(b.score, a.score) })
	var out []Node
	for _, m := range ranked {
		out = append(out, m.node)
	}
	return out
}
