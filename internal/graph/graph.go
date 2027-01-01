// Package graph keeps verified source text local. Query is the only reader.
package graph

import (
	"bytes"
	"cmp"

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
	FromClaim  string `json:"from_claim"`
	ToClaim    string `json:"to_claim"`
	FromQuote  string `json:"from_quote"`
	Scope      string `json:"scope"`
	Supersedes string `json:"supersedes,omitempty"`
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
	edges, err := load[Edge](filepath.Join(dir, "edges.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, e := range edges {
		if !g.Verify(e.Recorded, e) {
			return nil, errors.New("invalid stored edge")
		}
		g.edges = append(g.edges, e)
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
	superseded := map[string]bool{}
	for _, e := range g.edges {
		if e.Recorded < asOfDate && e.Supersedes != "" {
			superseded[e.Supersedes] = true
		}
	}
	for _, e := range g.edges {
		if superseded[e.ID] || e.Recorded >= asOfDate || e.SourceDate >= asOfDate || g.nodes[e.From].PubDate >= asOfDate || g.nodes[e.To].PubDate >= asOfDate {
			continue
		}
		// An assumption may name a connection absent from both source texts.
		if !selected(e.From) && !selected(e.To) {
			assumption := terms(e.Assumption + " " + e.FromClaim + " " + e.ToClaim + " " + e.Scope)
			if slices.ContainsFunc(query, func(term string) bool { return !slices.Contains(assumption, term) }) {
				continue
			}
		}
		out.Edges = append(out.Edges, e)
	}
	return out
}

// Immutable revisions keep both source passages and the interpretation known at each cutoff.
func (g *Graph) Verify(date string, e Edge) bool {
	a, b := g.nodes[e.From], g.nodes[e.To]
	if !valid(date) || a.ID == "" || b.ID == "" || a.ID == b.ID || a.PubDate > date || b.PubDate != e.SourceDate || e.SourceDate >= date || !Relation(e.Relation) || e.ID == "" {
		return false
	}
	for _, field := range []string{e.FromClaim, e.ToClaim, e.Scope, e.FromQuote, e.Quote} {
		if strings.TrimSpace(field) == "" {
			return false
		}
	}
	if !strings.Contains(a.Text, e.FromQuote) || !strings.Contains(b.Text, e.Quote) {
		return false
	}
	linked := e.Supersedes == ""
	for _, old := range g.edges {
		if old.ID == e.ID {
			old.Recorded = e.Recorded
			return old == e
		}
		if e.Supersedes != "" {
			if old.Supersedes == e.Supersedes {
				return false
			}
			if old.ID == e.Supersedes {
				linked = old.From == e.From && old.To == e.To && old.Recorded <= date
			}
		}
	}
	return linked
}

func (g *Graph) Changes(e Edge) bool {
	superseded := map[string]bool{}
	for i := len(g.edges) - 1; i >= 0; i-- {
		old := g.edges[i]
		if old.Supersedes != "" {
			superseded[old.Supersedes] = true
		}
		if old.ID == e.ID {
			return false
		}
		if superseded[old.ID] {
			continue
		}
		old.ID, old.Recorded, old.Supersedes = e.ID, e.Recorded, e.Supersedes
		if old == e {
			return false
		}
	}
	return true
}

func (g *Graph) Append(date string, e Edge) error {
	if !g.Verify(date, e) {
		return errors.New("unverified graph edge")
	}
	e.Recorded = date
	if !g.Changes(e) {
		return nil
	}
	rows := append(g.edges, e)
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

// Preview runs the same cutoff-filtered retrieval as Query without publishing.
func (g *Graph) Preview(date string, e Edge) *Graph {
	e.Recorded = date
	view := *g
	view.edges = append(slices.Clip(g.edges), e)
	return &view
}
