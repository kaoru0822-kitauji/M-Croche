package graph

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Mila/Holmes/internal/store"
)

type Fact struct {
	Summary string `json:"summary"`
	Quote   string `json:"quote"`
	Date    string `json:"pub_date"`
}
type BaselineAnchor struct {
	Fact
	Model     string `json:"model"`
	Benchmark string `json:"benchmark"`
	Metric    string `json:"metric"`
	Score     string `json:"score"`
	Protocol  string `json:"protocol"`
}

func (n Node) Grounded(f Fact) bool {
	return f.Date == n.PubDate && strings.TrimSpace(f.Quote) != "" && strings.Contains(n.Text, f.Quote)
}
func (n Node) Supports(b BaselineAnchor) bool {
	return n.Grounded(b.Fact) && b.Model != "" && b.Benchmark != "" && b.Metric != "" && b.Protocol != "" && b.Score != "" && strings.Contains(b.Quote, b.Score)
}
func (n Node) validate() error {
	if n.ID == "" || !valid(n.PubDate) || n.Text == "" || n.Hash != fmt.Sprintf("%x", sha256.Sum256([]byte(n.Text))) {
		return errors.New("invalid graph source")
	}
	for _, f := range slices.Concat(n.Mechanisms, n.Assumptions) {
		if !n.Grounded(f) || f.Summary == "" {
			return errors.New("ungrounded graph fact")
		}
	}
	for _, b := range n.Baselines {
		if !n.Supports(b) {
			return errors.New("ungrounded baseline")
		}
	}
	return nil
}

func (g *Graph) indexNode(n Node) {
	g.nodes[n.ID] = n
	seen := map[string]bool{}
	for _, word := range strings.Fields(strings.ToLower(n.ID + " " + n.Title + " " + n.Text)) {
		if !seen[word] {
			g.index[word] = append(g.index[word], n.ID)
			seen[word] = true
		}
	}
}

// Remember is an ingestion boundary. The source becomes visible only to later submissions.
func (g *Graph) Remember(n Node) error {
	n.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(n.Text)))
	if err := n.validate(); err != nil {
		return err
	}
	if old, ok := g.nodes[n.ID]; ok {
		if old.Hash != n.Hash || old.PubDate != n.PubDate {
			return errors.New("graph source changed")
		}
		if len(old.Mechanisms)+len(old.Baselines)+len(old.Assumptions) > 0 {
			return nil
		}
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	for _, id := range slices.Sorted(maps.Keys(g.nodes)) {
		if id != n.ID {
			if err := enc.Encode(g.nodes[id]); err != nil {
				return err
			}
		}
	}
	if err := enc.Encode(n); err != nil {
		return err
	}
	if err := store.Write(filepath.Join(g.dir, "nodes.jsonl"), data.Bytes()); err != nil {
		return err
	}
	if _, ok := g.nodes[n.ID]; ok {
		g.nodes[n.ID] = n
	} else {
		g.indexNode(n)
	}
	return nil
}

// Full texts are the locally parsed PDFs, selected once per submission. Every
// reader (including concurrent tools) sees the same bounded, immutable set.
const MaxPrior = 3

func (g *Graph) FetchPrior(date string, ids []string) ([]Node, error) {
	if !valid(date) || len(ids) > MaxPrior {
		return nil, errors.New("invalid cutoff or prior-work budget")
	}
	var nodes []Node
	for _, id := range ids {
		n, ok := g.nodes[id]
		if !ok || n.PubDate >= date {
			return nil, errors.New("ineligible prior work")
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

func Relation(r string) bool {
	switch r {
	case "extends", "contradicts", "subsumes", "stronger_assumption", "baseline_discrepancy":
		return true
	}
	return false
}
