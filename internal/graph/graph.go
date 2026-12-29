// Package graph keeps verified source text local. Query is the only reader.
package graph

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Mila/M-Croche/internal/store"
)

type Node struct {
	Mechanisms  []Fact           `json:"mechanisms,omitempty"`
	Assumptions []Fact           `json:"assumptions,omitempty"`
	Baselines   []BaselineAnchor `json:"baselines,omitempty"`
	DOI         string           `json:"doi,omitempty"`
	Provider    string           `json:"provider,omitempty"`
	Authors     []string         `json:"authors,omitempty"`
	Retracted   bool             `json:"retracted,omitempty"`

	ID        string `json:"id"`
	Title     string `json:"title"`
	PubDate   string `json:"pub_date"`
	SourceURL string `json:"source_url"`
	Text      string `json:"text"`
	Hash      string `json:"verified_hash"`
}
type Edge struct {
	Recorded   string `json:"recorded_date,omitempty"`
	ID         string `json:"id"`
	From       string `json:"from_paper"`
	To         string `json:"to_paper"`
	Relation   string `json:"relation"`
	Assumption string `json:"assumption_text"`
	Quote      string `json:"quote_excerpt"`
	SourceDate string `json:"source_date"`
}
type Result struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}
type Graph struct {
	Offline      bool
	dir          string
	nodes        map[string]Node
	edges        []Edge
	index        map[string][]string
	providerBase map[string]string
}

func load[T any](path string) ([]T, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, store.Write(path, nil)
	}
	if err != nil {
		return nil, err
	}
	var rows []T
	d := json.NewDecoder(bytes.NewReader(data))
	for {
		var v T
		err := d.Decode(&v)
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, v)
	}
}

func Open(dir string) (*Graph, error) {
	g := &Graph{dir: dir, nodes: map[string]Node{}, index: map[string][]string{}}
	nodes, err := load[Node](filepath.Join(dir, "nodes.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		if err := n.validate(); err != nil {
			return nil, err
		}
		if _, ok := g.nodes[n.ID]; ok {
			return nil, errors.New("duplicate graph source")
		}
		g.indexNode(n)
	}
	g.edges, err = load[Edge](filepath.Join(dir, "edges.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, e := range g.edges {
		if !g.Verify(e.Recorded, e) {
			return nil, errors.New("invalid stored edge")
		}
	}
	return g, nil
}

func valid(date string) bool { _, err := time.Parse(time.DateOnly, date); return err == nil }

// Both endpoints and the quoted evidence must be available at review time.
func (g *Graph) Query(asOfDate, q string) Result {
	var out Result
	if !valid(asOfDate) {
		return out
	}
	// Compute document frequencies on the eligible corpus only. Even a
	// ranking influenced by a later paper would leak future information.
	count := 0
	for _, n := range g.nodes {
		if n.PubDate < asOfDate {
			count++
		}
	}
	query := terms(q)
	if q != "" && len(query) == 0 {
		return out
	}
	score := map[string]float64{}
	overlap := map[string]int{}
	for _, word := range query {
		var ids []string
		for _, id := range g.index[word] {
			if g.nodes[id].PubDate < asOfDate {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		idf := math.Log(float64(count+1) / float64(len(ids)))
		for _, id := range ids {
			score[id] += idf
			overlap[id]++
		}
	}
	// Accept exact content queries (including single-term lookups).
	// Partial matches need corroboration and at least as much information
	// as one term unique to a single document.
	unique := math.Log(float64(count + 1))
	selected := func(id string) bool {
		return overlap[id] == len(query) || overlap[id] >= 2 && score[id] >= unique
	}
	for _, n := range g.nodes {
		if n.PubDate < asOfDate && selected(n.ID) {
			n.Text = ""
			out.Nodes = append(out.Nodes, n)
		}
	}
	slices.SortFunc(out.Nodes, func(a, b Node) int {
		if diff := cmp.Compare(score[b.ID], score[a.ID]); diff != 0 {
			return diff
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, e := range g.edges {
		if e.Recorded >= asOfDate || e.SourceDate >= asOfDate || g.nodes[e.From].PubDate >= asOfDate || g.nodes[e.To].PubDate >= asOfDate {
			continue
		}
		// An assumption may name a connection absent from both source texts.
		if !selected(e.From) && !selected(e.To) {
			assumption := terms(e.Assumption)
			if slices.ContainsFunc(query, func(term string) bool { return !slices.Contains(assumption, term) }) {
				continue
			}
		}
		out.Edges = append(out.Edges, e)
	}
	return out
}

// The quote is drawn from the cited (to) paper.
func (g *Graph) Verify(date string, e Edge) bool {
	a, b := g.nodes[e.From], g.nodes[e.To]
	return valid(date) && valid(e.SourceDate) && a.ID != "" && b.ID != "" && Relation(e.Relation) && a.PubDate <= date && b.PubDate == e.SourceDate && e.SourceDate < date && e.ID != "" && strings.TrimSpace(e.Quote) != "" && strings.Contains(b.Text, e.Quote)
}

func (g *Graph) Changes(e Edge) bool {
	before, _ := json.Marshal(g.edges)
	after, _ := json.Marshal(g.edgesWith(e))
	return sha256.Sum256(before) != sha256.Sum256(after)
}

func (g *Graph) edgesWith(e Edge) []Edge {
	for _, old := range g.edges {
		old.Recorded = e.Recorded
		if old == e {
			return g.edges
		}
	}
	return append(g.edges, e)
}

func (g *Graph) Append(date string, e Edge) error {
	if !g.Verify(date, e) {
		return errors.New("unverified graph edge")
	}
	e.Recorded = date
	rows := g.edgesWith(e)
	var b bytes.Buffer
	for _, row := range rows {
		if err := json.NewEncoder(&b).Encode(row); err != nil {
			return err
		}
	}
	if err := store.Write(filepath.Join(g.dir, "edges.jsonl"), b.Bytes()); err != nil {
		return err
	}
	g.edges = rows
	return nil
}
