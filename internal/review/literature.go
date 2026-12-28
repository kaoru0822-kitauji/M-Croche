package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/graph"
	"github.com/Mila/Holmes/internal/llm"
)

type Comparison struct {
	Source   string `json:"source"`
	Relation string `json:"relation"`
	Line     int    `json:"prior_line"`
	Claim    int    `json:"claim_id"`
	Reason   string `json:"reason"`
	Quote    string `json:"quote"`
}

const historian = `Use the index to inspect the submission’s related work and comparison tables with read_section, search_text and read_lines. Focus the dossier on cross-paper positioning, citations and baseline alignment. Check the supplied prior excerpts against full text via fetch_prior_work as needed. Focus on the most consequential agreements and conflicts. Return JSON {"timeline":"chronological sub-domain history","baseline_audit":"official comparisons and material omissions","characterization":"how accurately the submission describes prior work","comparisons":[{"source":"prior id","prior_line":1,"claim_id":1,"relation":"extends","reason":"specific evidence from both sources and its significance"}]}. Align mechanisms, assumptions and scope with each core claim. As baseline scout compare each shared model, benchmark and metric against original tables, giving both values, protocol differences and uncertainty. Distinguish overlap from what is new. Use extends, contradicts, subsumes, stronger_assumption or baseline_discrepancy, with a numbered prior line supporting each comparison. Keep the dossier to one page.`

func Numbered(lines []string) string {
	var b strings.Builder
	for i, l := range lines {
		fmt.Fprintf(&b, "%d: %s\n", i+1, l)
	}
	return b.String()
}

// Supply context around verified anchors, with the complete document still
// addressable through fetch_prior_work using the original line numbers.
func excerpts(n graph.Node, lines []string) string {
	anchors := map[string]bool{}
	for _, f := range slices.Concat(n.Mechanisms, n.Assumptions) {
		anchors[f.Quote] = true
	}
	for _, b := range n.Baselines {
		anchors[b.Quote] = true
	}
	var positions []int
	for i, line := range lines {
		if anchors[line] {
			positions = append(positions, i)
			delete(anchors, line)
		}
	}
	if len(positions) == 0 {
		return ""
	}
	var out strings.Builder
	end := 0
	for _, i := range positions {
		for j := max(end, i-5); j < min(len(lines), i+6); j++ {
			fmt.Fprintf(&out, "%d: %s\n", j+1, lines[j])
		}
		end = i + 6
	}
	return out.String()
}

func (s *session) literature(ctx context.Context, c *llm.Client, a *Artifact) ([]Trace, error) {
	if s.graph == nil {
		return nil, nil
	}
	var claims, targets []string
	for _, claim := range a.Claims {
		claims = append(claims, claim.Statement)
		targets = append(targets, claim.Targets...)
	}
	// Retrieve domain, method, then expand through dated neighbours.
	var candidates []string
	for _, q := range []string{s.p.Title, strings.Join(claims, " "), strings.Join(targets, " ")} {
		if len(a.Rounds) == 2 {
			q += " " + strings.Join(candidates, " ")
		}
		hits := s.graph.Query(s.p.Date, q)
		var ids []string
		for _, n := range hits.Nodes {
			ids = append(ids, n.ID)
		}
		for _, e := range hits.Edges {
			for _, id := range []string{e.From, e.To} {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
		a.Rounds = append(a.Rounds, ids)
		// Give each round a chance to contribute an independent source.
		for _, id := range ids {
			if !slices.Contains(candidates, id) {
				candidates = append(candidates, id)
				break
			}
		}
	}
	for _, ids := range a.Rounds {
		for _, id := range ids {
			if len(candidates) == graph.MaxPrior {
				break
			}
			if !slices.Contains(candidates, id) {
				candidates = append(candidates, id)
			}
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	a.PriorIDs = candidates
	nodes, err := s.graph.FetchPrior(s.p.Date, a.PriorIDs)
	if err != nil {
		return nil, err
	}
	s.priors = map[string][]string{}
	var b strings.Builder
	b.WriteString(a.evidence(s.brief()))
	limit := (c.ContextChars() - b.Len()) / (1 + len(nodes))
	for _, n := range nodes {
		s.priors[n.ID] = strings.Split(n.Text, "\n")
		text := excerpts(n, s.priors[n.ID])
		n.Text = ""
		metadata, _ := json.Marshal(n)
		fmt.Fprintf(&b, "Prior %s\n%s\n", metadata, clip(text, limit))
	}
	tr := Trace{Specialist: "Historian & Baseline Scout", Start: time.Now()}
	type dossier struct {
		Timeline         string       `json:"timeline"`
		Audit            string       `json:"baseline_audit"`
		Characterization string       `json:"characterization"`
		Comparisons      []Comparison `json:"comparisons"`
	}
	var d dossier
	panel := *s
	panel.files = maps.Clone(s.files)
	panel.verifier = true
	panel.vision = c.Vision()
	var local Artifact
	tr.Messages, _, _, err = panel.ask(ctx, c, historian, b.String()+"\nSummarize the timeline, baseline audit, characterization and anchored comparisons in compact JSON.", &local, func(content string) error {
		d = dossier{}
		if err := llm.Decode(content, &d); err != nil {
			return err
		}
		if strings.TrimSpace(d.Timeline) == "" || strings.TrimSpace(d.Audit) == "" || strings.TrimSpace(d.Characterization) == "" || d.Comparisons == nil {
			return errors.New("timeline, baseline_audit, characterization and comparisons array are required")
		}
		return nil
	})
	tr.End = time.Now()
	tr.Model, tr.Effort, tr.Usage = c.Model(), c.Effort, local.Online
	a.Online.Add(local.Online)
	a.Friction = append(a.Friction, local.Friction...)
	if err != nil {
		return nil, err
	}
	a.Dossier = fmt.Sprintf("Timeline: %s\nBaseline audit: %s\nCharacterization: %s", d.Timeline, d.Audit, d.Characterization)
	for _, v := range d.Comparisons {
		lines := s.priors[v.Source]
		if !graph.Relation(v.Relation) || v.Line < 1 || v.Line > len(lines) || v.Claim < 1 || v.Claim > len(a.Claims) || strings.TrimSpace(lines[v.Line-1]) == "" {
			a.Friction = append(a.Friction, Friction{Kind: "unresolved_concern", Category: "novelty", Summary: "prior comparison lacks a valid supporting anchor"})
			continue
		}
		v.Quote = lines[v.Line-1]
		a.Comparisons = append(a.Comparisons, v)
		a.Dossier += fmt.Sprintf("\nClaim %d %s %s L%d (%s): %s", v.Claim, v.Relation, v.Source, v.Line, v.Quote, v.Reason)
	}
	return []Trace{tr}, nil
}
