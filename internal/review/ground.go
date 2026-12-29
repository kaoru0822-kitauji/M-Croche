package review

import (
	"context"
	"regexp"
	"strings"
	"sync"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/paper"
)

type Grounding struct {
	Errors  []string       `json:"errors,omitempty"`
	Queries int            `json:"queries"`
	Hits    map[string]int `json:"eligible_records"`
	Matches map[string]int `json:"matched_references"`
}

var doi = regexp.MustCompile(`(?i)10\.[0-9]{4,9}/[^\s]+`)
var punctuation = regexp.MustCompile(`[^\pL\pN]+`)

func normalized(s string) string { return strings.ToLower(punctuation.ReplaceAllString(s, "")) }

// Preserve bibliography order regardless of request completion order.
func ground(ctx context.Context, p paper.Bundle, g *graph.Graph) ([]graph.Node, Grounding, error) {
	var queries []string
	seen := map[string]bool{}
	add := func(q string) {
		q = strings.TrimRight(strings.TrimSpace(q), ".,;}\"'()[]")
		key := normalized(q)
		if doi.MatchString(q) {
			key = strings.ToLower(q)
		}
		if len(q) > 3 && len(q) <= 400 && !seen[key] && len(queries) < 64 {
			queries = append(queries, q)
			seen[key] = true
		}
	}
	for _, r := range p.References {
		if r.DOI != "" {
			add(r.DOI)
		} else if r.Title != "" {
			add(r.Title)
		} else if r.Arxiv != "" {
			add(r.Arxiv)
		}
	}
	for _, id := range doi.FindAllString(strings.Join(p.Lines, "\n"), 16) {
		add(id)
	}
	stats := Grounding{Queries: len(queries), Hits: map[string]int{}, Matches: map[string]int{}}
	rows := make([][]graph.Node, len(queries))
	errs := make([]error, len(queries))
	const workers = 3
	search := g.NewSearchSession()
	var wg sync.WaitGroup
	for k := 0; k < min(workers, len(queries)); k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := k; i < len(queries) && ctx.Err() == nil; i += workers {
				rows[i], errs[i] = search.Search(ctx, p.Date, queries[i])
			}
		}()
	}
	wg.Wait()
	stats.Errors = search.Errors()
	if err := ctx.Err(); err != nil {
		return nil, stats, err
	}
	var records []graph.Node
	for i, hits := range rows {
		if errs[i] != nil {
			return nil, stats, errs[i]
		}
		found := map[string]bool{}
		for _, n := range hits {
			stats.Hits[n.Provider]++
			if !strings.EqualFold(n.ID, queries[i]) && normalized(n.Title) != normalized(queries[i]) {
				continue
			}
			if !found[n.Provider] {
				stats.Matches[n.Provider]++
				found[n.Provider] = true
			}
			records = append(records, n)
		}
	}
	return records, stats, nil
}
