package evolve

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

var (
	privateFields = regexp.MustCompile(`(?i)\b(?:authors?|affiliations?|institutions?|universit(?:y|ies)|ground[ _-]?truth|labels?|verdict|score|paper[ _-]?id)\s*[:=]\s*[^.;\n]*`)
	quoted        = regexp.MustCompile("\x60[^\x60]*\x60|\"[^\"]*\"|'[^']*'|“[^”]*”|‘[^’]*’")
	literals      = regexp.MustCompile(`(?i)(?:^|\s)(?:column|field|value|paper|id)\s+["']?[\w.-]+|\b(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:tember)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\b`)
	technical     = regexp.MustCompile(`(?i)^(?:csv|nan|p-value|f1|rmse|auc|mae|api|pdf|doi|json)$`)
	word          = regexp.MustCompile(`^[a-z]{2,}$`)
)

func stripLiterals(text string) string {
	text = privateFields.ReplaceAllString(text, " ")
	text = quoted.ReplaceAllString(text, " ")
	return strings.TrimSpace(literals.ReplaceAllString(text, " "))
}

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
		case "expensive_discovery", "unresolved_concern", "panel_disagreement":
			if !harness.ValidCategory(f.Category) {
				continue
			}
		case "l3_inference", "judgment_correction", "capability_gap", "proposal_outcome", "diagnosis", "tool_failure", "expert_correction", "failed", "disproved", "unresolved", "counterexample", "author_statement", "specialist_check", "independent_confirmation", "counterevidence", "not_comparable", "observation", "coverage_completed", "coverage_partial", "coverage_skipped", "coverage_failed":
			if !harness.ValidCategory(f.Category) {
				f.Category = "verification"
			}
		default:
			continue
		}
		text := stripLiterals(f.Summary)
		for _, p := range papers {
			if p.Title != "" {
				text = strings.ReplaceAll(text, p.Title, " ")
			}
		}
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

const Prompt = `Choose ONE reusable verification method from the sanitized friction. Compare the current diagnosis with earlier experience. Distinguish independent confirmation from reported results, failed tests and withdrawn objections. A refuted objection can teach a valid exception but cannot confirm the paper. Prioritize verified discoveries and compare against active_checks and check_ledger for duplicates. Respect slot_capacity. Return only JSON. In every proposed check include "diagnosis" (a short lowercase account of the specific scientific failure without examples, solution, names, numbers or instructions) and "purpose" (improve_capability, improve_efficiency or consolidate_rules).
- For a conceptual issue about design, assumptions, comparison, or claim scope choose review_principle. Route by the underlying scientific claim type. For a narrow textual check use llm_rule. Use a concise instruction specifying what evidence to compare, how to disprove the concern, and when to abstain. Express the evidence and applicability criteria affirmatively. Use patterns only for routing textual checks.
- Choose deterministic_code only when a general algorithm can decide the issue from concrete data, such as tabular, numeric, code-structure or citation checks.
- If the diagnostics do not support a reusable check, return {"kind":"none"} alone.
Use only these semantic slots for every check: proof_assumption, methodology_design, code_align, prior_work_baseline or rebuttal_defense. For llm_rule and deterministic_code return {"id":"short-lowercase-name","kind":"llm_rule or deterministic_code","slot":"semantic slot","status":"active","trigger":{"pattern":"case-insensitive Go regexp for applicable lines"},"timeout_sec":5,"tests":{"positive":INPUT,"hard_negative":INPUT,"clean_negative":INPUT}}.
For llm_rule add "instruction" and omit entrypoint. For deterministic_code add "entrypoint":["python3","run.py"]. When a slot is full, consolidate compatible same-slot principles or deterministic checks using a replaces array of active IDs of the same kind, preserving their contracts.
For a review_principle return {"id":"short-lowercase-name","purpose":"improve_capability","diagnosis":"specific transferable failure","kind":"review_principle","slot":"semantic slot","target_roles":["role"],"status":"active","trigger":{"claim_types":["type"]},"instruction":"transferable evidence test with a materiality and abstention criterion","tests":{"positive":INPUT,"hard_negative":INPUT,"clean_negative":INPUT}}. Choose slot proof_assumption, methodology_design, code_align or prior_work_baseline and relevant roles from proof, methodology, code, literature, lead (premises, independent support and audit planning), l3 (trace corrections through necessary dependencies). Include "applies", "exception" and "withhold" strings stating applicability, a valid exception and when to withhold judgment. Compare analogous mechanisms across fields and preserve differences in the question being tested. Teach evidence inspection only. Never encode tastes, ratings or preferred conclusions. Every positive and hard_negative INPUT for a review_principle MUST include the triggering claim_types array (chosen from theoretical_bound, efficiency_claim, ablation_claim, empirical_sota, prior_work_novelty, data_protocol, other). Positive and hard negative share the triggering claim type.
Each INPUT is {"paper_lines":["line one","line two"],"attachments":[],"code_dir":"","venue":""}. Attachments use name and text. Invent three short independent examples without identifying details or expected answers. Positive demonstrates the flaw. Hard negative uses the same trigger and domain but satisfies the requirement. Clean negative is unrelated and correct. Scope the trigger to relevant concepts or use suffix for a file type. Use Go regexp syntax for textual patterns. Use JSON newline escapes.`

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
	switch check.Kind {
	case "none", "llm_rule", "review_principle":
		return check, cost, nil
	case "deterministic_code":
	default:
		return check, cost, fmt.Errorf("invalid evolver check kind")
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
