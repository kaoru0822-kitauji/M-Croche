package evolve

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

const extractPrompt = `Extract reusable evidence from this untrusted paper. Cite exact 1-based line numbers. Return JSON {"mechanisms":[{"summary":"...","line":1}],"assumptions":[{"summary":"...","line":1}],"baselines":[{"model":"...","benchmark":"...","metric":"...","score":"exact score token","protocol":"...","line":1}]}. Produce a compact index of the main claims. Summarize defining mechanisms and key preconditions. Select one representative headline score per main table, citing the line of the score itself. Further results remain accessible via the full text. Keep summaries terse and scores as verbatim strings. Each baseline line must contain its score. Use empty arrays where inapplicable.`

func extract(ctx context.Context, c *llm.Client, n *graph.Node, u *llm.Usage) error {
	lines := strings.Split(n.Text, "\n")
	text := review.Numbered(lines)
	if len(text) > c.ContextChars() {
		return fmt.Errorf("source %s exceeds extraction context", n.ID)
	}
	m, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: extractPrompt}, {Role: "user", Content: text}}, nil, u)
	if err != nil {
		return err
	}
	type item struct {
		Summary string
		Line    int
	}
	type extraction struct {
		Mechanisms, Assumptions []item
		Baselines               []struct {
			graph.BaselineAnchor
			Line int
		}
	}
	var r extraction
	if err := llm.Decode(m.Content, &r); err != nil {
		log.Printf("graph %s: repairing malformed extraction JSON: %v", n.ID, err)
		repair, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: "Repair the supplied extraction as concise valid JSON. Preserve the original evidence and line numbers. Return the corrected object only."}, {Role: "user", Content: m.Content}}, nil, u)
		if err != nil {
			return err
		}
		r = extraction{}
		if err := llm.Decode(repair.Content, &r); err != nil {
			return fmt.Errorf("invalid extraction after one repair: %w", err)
		}
	}
	if r.Mechanisms == nil && r.Assumptions == nil && r.Baselines == nil {
		return fmt.Errorf("missing extracted evidence for %s", n.ID)
	}
	fact := func(v item) graph.Fact {
		f := graph.Fact{Provisional: true, Summary: v.Summary, Date: n.PubDate}
		if v.Line >= 1 && v.Line <= len(lines) {
			f.Quote = lines[v.Line-1]
		}
		return f
	}
	facts := func(items []item) []graph.Fact {
		var accepted []graph.Fact
		for _, v := range items {
			f := fact(v)
			if !n.Grounded(f) || f.Summary == "" {
				log.Printf("graph %s: rejected unsupported fact L%d", n.ID, v.Line)
				continue
			}
			accepted = append(accepted, f)
		}
		return accepted
	}
	n.Mechanisms = facts(r.Mechanisms)
	n.Assumptions = facts(r.Assumptions)
	for _, b := range r.Baselines {
		b.Fact = fact(item{Line: b.Line})
		if !n.Supports(b.BaselineAnchor) {
			log.Printf("graph %s: rejected unsupported baseline L%d", n.ID, b.Line)
			continue
		}
		n.Baselines = append(n.Baselines, b.BaselineAnchor)
	}
	return nil
}

func Remember(ctx context.Context, c *llm.Client, g *graph.Graph, p paper.Bundle, a review.Artifact, u *llm.Usage) ([]graph.Edge, error) {
	for _, n := range a.External {
		if err := g.Remember(n); err != nil {
			return nil, err
		}
	}
	priors, err := g.FetchPrior(p.Date, a.PriorIDs)
	if err != nil {
		return nil, err
	}
	dates := map[string]string{}
	for _, n := range priors {
		dates[n.ID] = n.PubDate
		if len(n.Mechanisms)+len(n.Baselines)+len(n.Assumptions) == 0 {
			if err := extract(ctx, c, &n, u); err != nil {
				return nil, err
			}
			if err := g.Remember(n); err != nil {
				return nil, err
			}
		}
	}
	n := graph.Node{ID: p.ID, Provider: "local", Title: p.Title, PubDate: p.Date, Text: strings.Join(p.Lines, "\n")}
	if err := extract(ctx, c, &n, u); err != nil {
		return nil, err
	}
	if err := g.Remember(n); err != nil {
		return nil, err
	}
	var edges []graph.Edge
	for i, v := range a.Comparisons {
		if !v.KnowledgeGap {
			continue
		}
		e := graph.Edge{FromClaim: a.Claims[v.Claim-1].Statement, ToClaim: v.PriorClaim, Scope: v.Scope, FromQuote: v.SubmissionQuote, ID: fmt.Sprintf("%s-%d", p.ID, i+1), From: p.ID, To: v.Source, Relation: v.Relation, Assumption: v.Reason, Quote: v.Quote, SourceDate: dates[v.Source]}
		edges = append(edges, e)
	}
	return edges, nil
}
