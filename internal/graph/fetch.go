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
	"unicode"
	"unicode/utf8"

	"github.com/Mila/M-Croche/internal/store"
)

type Fact struct {
	Provisional bool   `json:"provisional,omitempty"`
	Summary     string `json:"summary"`
	Quote       string `json:"quote"`
	Date        string `json:"pub_date"`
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

// English function words shared by indexing and queries.
var stopwords = func() map[string]bool {
	words := make(map[string]bool)
	for _, word := range strings.Fields(`about above after again against also among because been before being below between both
		could does doing down during each fewest from further have having here hers herself himself into itself
		just more most much must myself only other ours ourselves over same should some such than that their
		theirs them themselves then there these they this those through under until very were what when where
		which while whom will with would your yours yourself yourselves`) {
		words[word] = true
	}
	return words
}()

func terms(text string) []string {
	var result []string
	seen := make(map[string]bool)
	for _, word := range strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if utf8.RuneCountInString(word) < 4 {
			upper := 0
			for _, r := range word {
				if unicode.IsUpper(r) {
					upper++
				}
			}
			if upper < 2 {
				continue
			}
		}
		word = strings.ToLower(word)
		if !stopwords[word] && !seen[word] {
			result = append(result, word)
			seen[word] = true
		}
	}
	return result
}

func (g *Graph) indexNode(n Node) {
	g.nodes[n.ID] = n
	for _, word := range terms(n.ID + " " + n.Title + " " + n.Text) {
		g.index[word] = append(g.index[word], n.ID)
	}
}

// Fixture is an immutable local corpus for paired manuscript replays.
func Fixture(sources []Node) (*Graph, error) {
	g := &Graph{nodes: map[string]Node{}, index: map[string][]string{}, Offline: true}
	for _, n := range sources {
		n.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(n.Text)))
		if err := n.validate(); err != nil {
			return nil, err
		}
		if _, ok := g.nodes[n.ID]; ok {
			return nil, errors.New("duplicate fixture source")
		}
		g.indexNode(n)
	}
	return g, nil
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

const Relations = "extends, contradicts, subsumes, stronger_assumption, baseline_discrepancy"

func Relation(r string) bool { return slices.Contains(strings.Split(Relations, ", "), r) }
