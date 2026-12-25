package evolve

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/review"
)

var (
	privateFields = regexp.MustCompile(`(?i)\b(?:authors?|affiliations?|institutions?|universit(?:y|ies)|ground[ _-]?truth|labels?|verdict|score|paper[ _-]?id)\s*[:=]\s*[^.;\n]*`)
	quoted        = regexp.MustCompile("\x60[^\x60]*\x60|\"[^\"]*\"|'[^']*'|“[^”]*”|‘[^’]*’")
	literals      = regexp.MustCompile(`(?i)(?:^|\s)(?:column|field|value|paper|id)\s+["']?[\w.-]+|\b(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:tember)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\b`)
	technical     = regexp.MustCompile(`(?i)^(?:csv|nan|p-value|f1|rmse|auc|mae|api|pdf|doi|json)$`)
	word          = regexp.MustCompile(`^[a-z]{2,}$`)
)

// Sanitize strips literal spans and identifiers before buffering any feedback.
// Also exclude actual attachment fields, including seemingly innocuous words.
func Sanitize(events []review.Friction, papers ...paper.Bundle) []review.Friction {
	forbidden := map[string]bool{}
	for _, p := range papers {
		forbidden[strings.ToLower(p.ID)] = true
		for _, names := range [][]string{p.Authors, p.Institutions} {
			for _, name := range names {
				for _, token := range strings.Fields(strings.ToLower(name)) {
					forbidden[strings.Trim(token, ".,;:()[]!?")] = true
				}
			}
		}
		for _, a := range p.Attachments {
			r := csv.NewReader(strings.NewReader(a.Text))
			r.FieldsPerRecord = -1
			r.LazyQuotes = true
			for {
				row, err := r.Read()
				if err != nil {
					break
				}
				for _, cell := range row {
					for _, token := range strings.Fields(strings.ToLower(cell)) {
						forbidden[strings.Trim(token, ".,;:()[]!?")] = true
					}
				}
			}
		}
	}
	var out []review.Friction
	for _, f := range events {
		switch f.Kind {
		case "expensive_discovery", "tool_failure", "unresolved_concern", "panel_disagreement", "expert_correction":
		default:
			continue
		}
		if !harness.ValidCategory(f.Category) {
			if f.Kind != "tool_failure" && f.Kind != "expert_correction" {
				continue
			}
			f.Category = "verification"
		}
		text := privateFields.ReplaceAllString(f.Summary, " ")
		text = quoted.ReplaceAllString(text, " ")
		text = literals.ReplaceAllString(text, " ")
		var words []string
		for _, token := range strings.Fields(text) {
			token = strings.Trim(token, ".,;:()[]!?")
			if technical.MatchString(token) {
				token = strings.ToLower(token)
			}
			if (word.MatchString(token) || technical.MatchString(token)) && !forbidden[token] {
				words = append(words, token)
			}
		}
		out = append(out, review.Friction{Category: f.Category, Kind: f.Kind, Summary: strings.Join(words, " ")})
	}
	return out
}

const Prompt = `Think briefly. Design one reusable deterministic scientific review plugin from the abstract diagnostics. Prioritize verified discoveries. Generalize across varying names, terminology and formats. Never hardcode examples. Consider the supplied ledger to avoid duplicating checks. To merge related checks supply their IDs in a replaces array and satisfy their old suites.
Return only a compact JSON manifest. Route broadly using alternative terms, or replace pattern with suffix for a file type. Do not require multiple terms on one line.
{"id":"short-lowercase-name","kind":"deterministic_code","status":"active","trigger":{"pattern":"short Go regexp matching any single relevant term on a manuscript line, case-insensitive"},"entrypoint":["python3","run.py"],"timeout_sec":5,"tests":{"positive":INPUT,"hard_negative":INPUT,"clean_negative":INPUT}}
Each INPUT is {"paper_lines":["line one","line two"],"attachments":[{"name":"string","text":"string"}],"code_dir":"","venue":""}. Use small concrete inputs. Positive exposes the flaw. Hard negative exercises the same domain and trigger but is correct. Clean negative is unrelated and correct. Do not use lookarounds in Go regexps. Use JSON newline escapes.`

const ScriptPrompt = `Implement the plugin described by the supplied manifest and diagnostics. Return ONLY JSON {"lines":["import json, sys","..."]} with the code of run.py as an array of source lines preserving indentation. Use under 50 lines, Python 3.9 standard library only, no filesystem, network, process or environment access. Read one INPUT via json.load(sys.stdin) and work directly with attachment text. Generalize to other wording, names and formats. Do not hardcode test data. Print only JSON {"triggered":true,"findings":[],"error":""}. Report confirmed flaws only. Each finding must contain category (given scientific category), severity "major" or "minor", line_refs (array of 1-based manuscript line numbers), claim (verbatim line), evidence (specific observations), status "verified". Both negatives must have no findings.`

func Propose(ctx context.Context, c *llm.Client, prompts map[string]string, events Feedback, repair string) (harness.Check, llm.Usage, error) {
	var cost llm.Usage
	var check harness.Check
	b, err := json.Marshal(events)
	if err != nil {
		return check, cost, err
	}
	messages := []llm.Message{{Role: "system", Content: prompts["evolver"]}, {Role: "user", Content: string(b) + repair}}
	manifest, err := c.Chat(ctx, messages, nil, &cost)
	if err != nil {
		return check, cost, err
	}
	if err := llm.Decode(manifest.Content, &check.CheckManifest); err != nil {
		return check, cost, fmt.Errorf("invalid evolver manifest (%T, %d completion, %d reasoning tokens)", err, cost.Completion, cost.Reasoning)
	}
	messages = []llm.Message{{Role: "system", Content: prompts["script"]}, {Role: "user", Content: string(b) + "\n" + manifest.Content + repair}}
	script, err := c.Chat(ctx, messages, nil, &cost)
	if err != nil {
		return check, cost, err
	}
	var source struct {
		Lines []string `json:"lines"`
	}
	if err := llm.Decode(script.Content, &source); err != nil {
		return check, cost, fmt.Errorf("invalid evolver source (%T, %d completion, %d reasoning tokens)", err, cost.Completion, cost.Reasoning)
	}
	check.Files = map[string]string{"run.py": strings.Join(source.Lines, "\n") + "\n"}
	return check, cost, nil
}
