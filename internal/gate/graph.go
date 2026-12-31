package gate

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/llm"
)

const checkRelation = `As a scientific historian compare the earlier and proposed retrievals against both untrusted source passages. Explain what is actually established by each method, claim or assumption under its conditions. Does the proposed interpretation correct a documented error or recover a relevant missing precedent? Mere lexical overlap, a matching quotation, or a restatement of an existing comparison gives no gain. Require actual entailment of the stated relation and scope. Return JSON {"decision":"corrected|recovered|unsupported|redundant|uncertain","comparison":"explain what changed and cite both passages"}.`

func graphComparison(ctx context.Context, g *graph.Graph, date string, e graph.Edge, c *llm.Client, r *Result) error {
	day, _ := time.Parse(time.DateOnly, date)
	cutoff := day.AddDate(0, 0, 1).Format(time.DateOnly)
	before := g.Query(cutoff, e.FromClaim)
	after := g.Preview(date, e.FromClaim, e)
	if !slices.ContainsFunc(after.Edges, func(x graph.Edge) bool { return x.ID == e.ID }) {
		r.Targeted = "failed"
		r.Details = append(r.Details, "relation not retrievable")
		return nil
	}
	pair, err := g.FetchPrior(cutoff, []string{e.From, e.To})
	if err != nil {
		return err
	}
	type source struct{ ID, Date, Title, Passage string }
	var docs []source
	for i, n := range pair {
		quote := []string{e.FromQuote, e.Quote}[i]
		lines := strings.Split(n.Text, "\n")
		for j, line := range lines {
			if strings.Contains(line, quote) {
				quote = strings.Join(lines[max(0, j-1):min(len(lines), j+2)], "\n")
				break
			}
		}
		docs = append(docs, source{n.ID, n.PubDate, n.Title, quote})
	}
	raw, err := json.Marshal(struct {
		Sources       []source
		Before, After graph.Result
	}{docs, before, after})
	if err != nil {
		return err
	}
	msg, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: checkRelation}, {Role: "user", Content: string(raw)}}, nil, &r.Offline)
	if err != nil {
		return err
	}
	var answer struct{ Decision, Comparison string }
	if err := llm.Decode(msg.Content, &answer); err != nil {
		return err
	}
	if strings.TrimSpace(answer.Comparison) == "" {
		return errors.New("missing graph comparison")
	}
	r.Trials = append(r.Trials, Trial{Stage: "retrieval", Capability: Revision, Reason: answer.Comparison, Assessment: answer.Decision})
	switch answer.Decision {
	case "corrected", "recovered":
		r.Adopted = true
	case "unsupported", "redundant":
		r.Targeted = "failed"
	case "uncertain":
		r.Regression = "inconclusive"
	default:
		return errors.New("invalid graph comparison")
	}
	return nil
}
