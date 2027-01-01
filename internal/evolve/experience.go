package evolve

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

// Source is a local reference, never a paper ID. The full record stays frozen.
type Experience struct {
	Reference     string `json:"reference,omitempty"`
	Source        string `json:"source"`
	Category      string `json:"category,omitempty"`
	Observation   string `json:"observation"`
	Investigation string `json:"investigation,omitempty"`
	Resolution    string `json:"resolution"`
	Consequence   string `json:"consequence,omitempty"`
	Evidence      string `json:"evidence,omitempty"`
}

type Memory []Experience

// Bound each outcome separately so repeated successes cannot evict refutations.
func (m *Memory) Retain(events ...Experience) {
	for _, e := range events {
		e.Reference = "" // References are valid only in the originating block.
		if slices.Contains(*m, e) {
			continue
		}
		first, count := -1, 0
		for i, x := range *m {
			if x.Resolution == e.Resolution {
				if first < 0 {
					first = i
				}
				count++
			}
		}
		if count == harness.AnchorCount {
			*m = slices.Delete(*m, first, first+1)
		}
		*m = append(*m, e)
	}
}

func (m Memory) Related(current Memory) Memory {
	var out Memory
	for i := len(m) - 1; i >= 0 && len(out) < harness.AnchorCount; i-- {
		x := m[i]
		if slices.ContainsFunc(current, func(y Experience) bool {
			return y.Category != "" && slices.Contains(strings.Fields(x.Category), y.Category)
		}) && !slices.Contains(current, x) {
			out = append(out, x)
		}
	}
	return out
}

// Redact identifiers and metadata at their boundaries. Keep scientific prose,
// negation, quantities, punctuation and equations intact.
var private = regexp.MustCompile(`(?i)\b(?:authors?|affiliations?|institutions?|ground[ _-]?truth|labels?|verdict|recommendation|paper[ _-]?id)\s*[:=]\s*[^.;\n]*|\b(?:arxiv:\s*)?\d{4}\.\d{4,5}(?:v\d+)?\b|\b10\.\d{4,9}/\S+|https?://\S+|(?:^|\s)/(?:[^/\s]+/)+\S+`)

func redact(p paper.Bundle, ids ...string) func(string) string {
	names := slices.Concat(ids, []string{p.ID, p.Title}, p.Authors, p.Institutions)
	for _, a := range p.Attachments {
		names = append(names, a.Name)
		r := csv.NewReader(strings.NewReader(a.Text))
		header, _ := r.Read()
		names = append(names, header...)
	}
	var literals []string
	for _, s := range names {
		if s != "" {
			literals = append(literals, regexp.QuoteMeta(s))
		}
	}
	var confidential *regexp.Regexp
	if len(literals) > 0 {
		confidential = regexp.MustCompile(`(?i)\b(?:` + strings.Join(literals, "|") + `)\b`)
	}
	return func(text string) string {
		text = private.ReplaceAllString(text, " [redacted]")
		if confidential != nil {
			text = confidential.ReplaceAllString(text, "[redacted]")
		}
		return strings.TrimSpace(text)
	}
}

func (m *Memory) add(clean func(string) string, e Experience) {
	e.Observation = clean(e.Observation)
	e.Investigation = clean(e.Investigation)
	e.Evidence = clean(e.Evidence)
	e.Source = clean(e.Source)
	e.Consequence = clean(e.Consequence)
	*m = append(*m, e)
}

func Lessons(a review.Artifact, p paper.Bundle) Memory {
	clean := redact(p, a.PriorIDs...)
	var out Memory
	consequences := map[string]string{}
	if a.Synthesis != nil {
		for _, c := range a.Synthesis.Consequences {
			consequences[c.Finding] = "Provisional synthesis. Loses support: " + c.Lost.Reason + " Survives: " + c.Survives.Reason
		}
		for _, r := range slices.Concat(a.Synthesis.Unresolved, a.Synthesis.Rationales) {
			for _, id := range r.CitedIDs {
				if consequences[id] == "" {
					consequences[id] = "Provisional synthesis. " + r.Reason
				}
			}
		}
	}
	claim := func(id int) string {
		if id == 0 {
			return a.Question
		}
		return a.Claims[id-1].Statement
	}
	// The decision carries the original claim, question and counterevidence
	// even when the objection was withdrawn and never became a finding.
	findings := slices.Concat(a.Findings, a.Clarity)
	for _, d := range a.Verification {
		if d.Outcome == "dropped" {
			continue
		}
		e := Experience{Source: "verifier", Category: d.Track, Observation: d.Claim, Investigation: d.Question, Resolution: d.Outcome, Evidence: d.Reason}
		if d.Core > 0 && d.Core <= len(a.Claims) {
			e.Category = a.Claims[d.Core-1].Type
			e.Observation = claim(d.Core) + " — " + d.Claim
		}
		for i, f := range findings {
			if f.Claim == d.Claim && f.Evidence == d.Reason {
				e.Consequence = consequences[f.ID]
				if e.Investigation == "" {
					e.Investigation = f.Question
				}
				findings = slices.Delete(findings, i, i+1)
				break
			}
		}
		out.add(clean, e)
	}
	for _, f := range findings {
		out.add(clean, Experience{Source: f.Reviewer, Category: f.Category, Observation: f.Claim, Investigation: f.Question, Resolution: f.Status, Evidence: f.Evidence, Consequence: consequences[f.ID]})
	}
	for _, v := range slices.Concat(a.Support, a.Observations) {
		e := Experience{Source: v.Reviewer, Observation: claim(v.Claim), Investigation: v.Check, Resolution: v.Kind, Evidence: strings.Join([]string{v.Result, v.Scope, v.Assessment}, " "), Consequence: consequences[v.ID]}
		if v.Claim > 0 {
			e.Category = a.Claims[v.Claim-1].Type
		}
		out.add(clean, e)
	}
	for _, v := range a.Coverage {
		e := Experience{Source: v.Reviewer, Observation: claim(v.Claim), Investigation: v.Check, Resolution: "coverage_" + v.Status}
		if v.Claim > 0 {
			e.Category = a.Claims[v.Claim-1].Type
		}
		out.add(clean, e)
	}
	for _, v := range a.Friction {
		// Unlinked objection summaries can contradict their final adjudication.
		switch v.Kind {
		case "tool_failure", "panel_disagreement", "specialist_failure":
			out.add(clean, Experience{Source: "panel", Observation: v.Summary, Resolution: v.Kind, Category: v.Category})
		}
	}
	if a.Synthesis != nil || a.Basis != "" || a.SynthesisError != "" {
		e := Experience{Source: "provisional L3", Category: "synthesis", Observation: a.Question, Resolution: "judged"}
		switch {
		case a.Synthesis != nil:
			e.Evidence = a.Synthesis.Summary
		case a.SynthesisError == review.ErrWithheld.Error() || a.SynthesisError == "":
			e.Resolution = "withheld"
			e.Evidence = a.Basis
		default:
			e.Resolution = "synthesis_failed"
			e.Evidence = "No review judgment was returned."
		}
		var missing []string
		for _, id := range a.Unassessed {
			missing = append(missing, fmt.Sprintf("Claim %d: %s", id, a.Claims[id-1].Statement))
		}
		if len(missing) > 0 {
			e.Consequence = "Unassessed: " + strings.Join(missing, ". ")
		}
		out.add(clean, e)
	}
	return out
}

// A case belongs to the evaluator of proposals. The reviewer sees only Input.
type Case struct {
	Title    string        `json:"title,omitempty"`
	Response string        `json:"response,omitempty"`
	Concern  string        `json:"concern,omitempty"`
	Input    harness.Input `json:"input"`
	Expected string        `json:"expected"`
	Category string        `json:"category,omitempty"`
	Line     int           `json:"line,omitempty"`
}
type Challenge struct {
	Sources   []graph.Node `json:"sources,omitempty"`
	Date      string       `json:"as_of,omitempty"`
	Role      string       `json:"role"`
	Transfer  Case         `json:"transfer"`
	Exception Case         `json:"exception"`
}

var construct = `Independently construct a withheld transfer and close valid exception from the diagnosis. Choose the role responsible for the decisive check. For judgment_correction compare conclusions from matched evidence at l3 or use rebuttal for a response. ` + review.RoleBrief() + `
For the target, reuse an existing pair by returning its zero-based index in "reuse" if it exercises the same reasoning and close valid exception for that role. Otherwise construct a pair in a new domain. Always construct supplied expert cases from their observations and contrast.
With either answer, identify redundant existing pairs in "covered_by", mapping each redundant zero-based index to the index of a retained representative. Consolidate only when that representative directly tests the same reasoning and preserves the close exception. A shared topic is insufficient. Keep distinct or uncertain cases separate. Include enough primary evidence to assess the precise defect, what survives and why the exception matters. No local paths or external tools.
For a new pair include these fields:
{"role":"...","transfer":{"input":{"paper_lines":["..."],"claim_types":["..."],"attachments":[]},"expected":"reasoning and consequences"},"exception":{"input":{"paper_lines":["..."],"claim_types":["..."],"attachments":[]},"expected":"why the objection fails"}}
Use a common claim type from ` + review.ClaimTypes + `. Supply the manuscript and expected reasoning on both sides.
For executable checks include synthetic attachments with name and text, and category and 1-based line on the case. For literature include title on each case and shared top-level as_of and sources with id, title, pub_date and text.
For rebuttal both transfer and exception have this form: {"concern":"specific original objection","response":"author reply","input":{"paper_lines":["revised manuscript only"],"attachments":[]},"expected":"what should be retained or withdrawn and why"}. Keep the objection and reply separate from manuscript text.`

// A malformed independent case leaves the proposal untested.
var ErrChallenge = errors.New("invalid independent test")

type Selection struct {
	Challenge
	Reuse     *int        `json:"reuse,omitempty"`
	CoveredBy map[int]int `json:"covered_by,omitempty"`
}

func Construct(ctx context.Context, c *llm.Client, diagnosis Experience, expert *harness.Pack, existing []Challenge, usage *llm.Usage) (Selection, error) {
	var pair Selection
	raw, err := json.Marshal(struct {
		Experience
		Expert   *harness.Pack `json:"expert_cases,omitempty"`
		Existing []Challenge   `json:"existing,omitempty"`
	}{diagnosis, expert, existing})
	if err != nil {
		return pair, err
	}
	reply, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: construct}, {Role: "user", Content: string(raw)}}, nil, usage)
	if err != nil {
		return pair, err
	}
	if err := llm.Decode(reply.Content, &pair); err != nil {
		return pair, fmt.Errorf("%w: %v", ErrChallenge, err)
	}
	for i, j := range pair.CoveredBy {
		_, replaced := pair.CoveredBy[j]
		if i < 0 || i >= len(existing) || j < 0 || j >= len(existing) || replaced || existing[i].Role != existing[j].Role {
			return pair, fmt.Errorf("%w: invalid representative %d for pair %d", ErrChallenge, j, i)
		}
	}
	if pair.Reuse != nil {
		i := *pair.Reuse
		if _, covered := pair.CoveredBy[i]; expert != nil || i < 0 || i >= len(existing) || covered {
			return pair, fmt.Errorf("%w: cannot reuse pair %d", ErrChallenge, i)
		}
		pair.Challenge = existing[i]
		return pair, nil
	}
	if !slices.Contains([]string{"lead", "l3", "proof", "methodology", "code", "literature", "rebuttal"}, pair.Role) {
		return pair, fmt.Errorf("%w: unknown role", ErrChallenge)
	}
	for _, item := range []Case{pair.Transfer, pair.Exception} {
		if pair.Role == "rebuttal" {
			if strings.TrimSpace(item.Concern) == "" || strings.TrimSpace(item.Response) == "" {
				return pair, fmt.Errorf("%w: rebuttal needs a separate concern and response", ErrChallenge)
			}
		} else if len(item.Input.ClaimTypes) == 0 || !harness.ClaimType(item.Input.ClaimTypes[0]) {
			return pair, fmt.Errorf("%w: missing or invalid claim type", ErrChallenge)
		}
		if strings.TrimSpace(item.Expected) == "" || len(item.Input.Lines) == 0 || item.Input.CodeDir != "" {
			return pair, fmt.Errorf("%w: incomplete %s case", ErrChallenge, pair.Role)
		}
	}
	return pair, nil
}
