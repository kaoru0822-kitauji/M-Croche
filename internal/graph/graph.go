// Package graph keeps verified source text local. Query is the only reader.
package graph

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/store"
)

type Node struct {
	Provider  string   `json:"provider,omitempty"`
	Authors   []string `json:"authors,omitempty"`
	Retracted bool     `json:"retracted,omitempty"`

	ID        string `json:"id"`
	Title     string `json:"title"`
	PubDate   string `json:"pub_date"`
	SourceURL string `json:"source_url"`
	Text      string `json:"text"`
	Hash      string `json:"verified_hash"`
}
type Edge struct {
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
	dir   string
	nodes map[string]Node
	edges []Edge
	index map[string][]string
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
		if n.ID == "" || g.nodes[n.ID].ID != "" || !valid(n.PubDate) || n.Text == "" || n.Hash != fmt.Sprintf("%x", sha256.Sum256([]byte(n.Text))) {
			return nil, errors.New("invalid graph source")
		}
		g.nodes[n.ID] = n
		for _, word := range strings.Fields(strings.ToLower(n.ID + " " + n.Title + " " + n.Text)) {
			g.index[word] = append(g.index[word], n.ID)
		}
	}
	g.edges, err = load[Edge](filepath.Join(dir, "edges.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, e := range g.edges {
		if !g.Verify("9999-12-31", e) {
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
	selected := map[string]bool{}
	for _, word := range strings.Fields(strings.ToLower(q)) {
		for _, id := range g.index[word] {
			selected[id] = true
		}
	}
	for _, n := range g.nodes {
		if n.PubDate <= asOfDate && (q == "" || selected[n.ID]) {
			out.Nodes = append(out.Nodes, n)
		}
	}
	for _, e := range g.edges {
		if e.SourceDate <= asOfDate && g.nodes[e.From].PubDate <= asOfDate && g.nodes[e.To].PubDate <= asOfDate && (q == "" || selected[e.From] || selected[e.To] || strings.Contains(strings.ToLower(e.Assumption), strings.ToLower(q))) {
			out.Edges = append(out.Edges, e)
		}
	}
	return out
}

// The quote is drawn from the cited (to) paper.
func (g *Graph) Verify(date string, e Edge) bool {
	a, b := g.nodes[e.From], g.nodes[e.To]
	return valid(date) && valid(e.SourceDate) && a.ID != "" && b.ID != "" && a.PubDate <= date && b.PubDate <= e.SourceDate && e.SourceDate <= date && e.ID != "" && strings.TrimSpace(e.Quote) != "" && strings.Contains(b.Text, e.Quote)
}

func (g *Graph) Changes(e Edge) bool {
	before, _ := json.Marshal(g.edges)
	after, _ := json.Marshal(g.edgesWith(e))
	return sha256.Sum256(before) != sha256.Sum256(after)
}

func (g *Graph) edgesWith(e Edge) []Edge {
	for _, old := range g.edges {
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
