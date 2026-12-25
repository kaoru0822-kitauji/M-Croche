package graph

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/store"
)

type work struct {
	DOI       string   `json:"DOI"`
	Titles    []string `json:"title"`
	Published struct {
		Parts [][]int `json:"date-parts"`
	} `json:"published"`
}

// Search caches provider records, never cutoff decisions. Missing dates
// are excluded and partial dates resolve to their latest possible day.
func (g *Graph) Search(ctx context.Context, date, q string) ([]Node, error) {
	return g.search(ctx, "https://api.crossref.org/works", date, q)
}
func (g *Graph) search(ctx context.Context, base, date, q string) ([]Node, error) {
	if !valid(date) || strings.TrimSpace(q) == "" {
		return nil, errors.New("invalid literature query")
	}
	key := fmt.Sprintf("%x.json", sha256.Sum256([]byte(base+q)))
	path := filepath.Join(g.dir, "cache", key)
	var records []work
	if err := store.Read(path, &records); errors.Is(err, os.ErrNotExist) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		params := url.Values{"query.bibliographic": {q}, "rows": {"5"}, "select": {"DOI,title,published"}}
		req, err := http.NewRequestWithContext(ctx, "GET", base+"?"+params.Encode(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return g.Query(date, q).Nodes, nil
		}
		defer resp.Body.Close()
		var data struct{ Message struct{ Items []work } }
		if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&data) != nil {
			return g.Query(date, q).Nodes, nil
		}
		records = data.Message.Items
		if err := store.JSON(path, records); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	var hits []Node
	for _, w := range records {
		if w.DOI == "" || len(w.Titles) == 0 || len(w.Published.Parts) == 0 {
			continue
		}
		d := w.Published.Parts[0]
		if len(d) < 1 || len(d) > 3 {
			continue
		}
		y, m, day := d[0], 12, 31
		if len(d) > 1 {
			m = d[1]
			day = time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
		}
		if len(d) > 2 {
			day = d[2]
		}
		pub := fmt.Sprintf("%04d-%02d-%02d", y, m, day)
		if !valid(pub) || pub > date {
			continue
		}
		title := w.Titles[0]
		hits = append(hits, Node{ID: w.DOI, Title: title, PubDate: pub, Text: title, SourceURL: "https://doi.org/" + w.DOI, Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(title)))})
	}
	return hits, nil
}
