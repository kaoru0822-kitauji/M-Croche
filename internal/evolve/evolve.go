package evolve

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/review"
)

var Prompt = `Decide once whether these untrusted review experiences warrant a reusable change. Weigh the current record against related experience, active checks and ledger. A failed investigation leaves uncertainty. A refuted objection teaches an exception, never confirmation. Preserve scope, competing explanations and surviving contributions. Routine work or unresolved speculation warrants {"kind":"none","reason":"why"}. Respect target if restricted. Return only one JSON object.
Consider together:
- knowledge_gap: two dated passages establish a missing relation or correct an interpretation. Select a CURRENT relation by reference. You may narrow from_claim, to_claim, relation, scope and assumption_text to what the passages establish. Return {"kind":"field_graph","opportunity":"knowledge_gap","reference":"relation-N","reason":"what changes for future comparisons"}. To correct a relation specify "supersedes":"relation-N" of the active record and corrected relation, scope and assumption_text. For a claimed retrieval gain include "retrieval_query":"what information need would benefit". The gate tests a separately selected query. Do not claim retrieval for a comparison-only gain.
- capability_gap: a reusable investigation would obtain better evidence or obtain it more cheaply. Choose this for a missing proof, methodology, code or literature check, even when its result would change the conclusion.
- judgment_correction: given the SAME evidence, change the attribution, withdraw an objection or recognize what survives. Route this to l3 for synthesis, rebuttal for a response.
For either Harness opportunity include "opportunity", "diagnosis" (transferable problem without names, examples, solution or instructions) and "purpose" (improve_capability, improve_efficiency or consolidate_rules). Add a rule, revise its existing id, consolidate same-slot rules via replaces, or retire via {"kind":"retire","id":"active id","opportunity":"judgment_correction","diagnosis":"why the rule is misleading","purpose":"consolidate_rules"}. Preserve existing obligations. Activity alone does not justify maintenance.
Return a flat object {"opportunity":"capability_gap or judgment_correction","purpose":"improve_capability","diagnosis":"describe the transferable problem","kind":"review_principle","id":"short-lowercase-name","slot":"methodology_design","status":"active","target_roles":["methodology"],"trigger":{"claim_types":["data_protocol"]},"applies":"scope","instruction":"concise evidence test","exception":"close valid case","withhold":"missing evidence","tests":{"positive":INPUT,"hard_negative":INPUT,"clean_negative":INPUT}}. Choose the responsible role and trigger. ` + review.RoleBrief() + ` Slots: proof_assumption, methodology_design, code_align, prior_work_baseline, rebuttal_defense. Never prescribe scores, tastes or outcomes. For a narrow textual check use kind llm_rule and trigger.pattern (Go regexp). For an executable general check use deterministic_code, trigger.pattern or suffix, entrypoint ["python3","run.py"] and timeout_sec 5.
Invent three short development examples without expected answers. INPUT is {"paper_lines":["..."],"claim_types":["..."],"attachments":[{"name":"...","text":"..."}]}. Positive has the defect. Hard negative shares the trigger and domain but meets the requirement. Clean negative is unrelated. Claim types: ` + review.ClaimTypes + `, or rebuttal_claim for rebuttal.`

const ScriptPrompt = `Implement the plugin described by the supplied manifest and diagnostics. Return ONLY JSON {"lines":["import json, sys","..."]} with the code of run.py as an array of source lines preserving indentation. Use under 50 lines, Python 3.9 standard library only, no filesystem, network, process or environment access. Read one INPUT via json.load(sys.stdin) and work directly with attachment text. Generalize to other wording, names and formats. Do not hardcode test data. Print only JSON {"triggered":true,"findings":[],"error":""}. Report confirmed flaws only. Each finding must contain category (given scientific category), severity "major" or "minor", line_refs (array of 1-based manuscript line numbers), claim (verbatim line), evidence (specific observations), status "verified". Both negatives must have no findings.`

type Choice struct {
	harness.CheckManifest
	Opportunity string `json:"opportunity"`
	Reason      string `json:"reason"`
	Reference   string `json:"reference"`
	Supersedes  string `json:"supersedes"`
	FromClaim   string `json:"from_claim"`
	ToClaim     string `json:"to_claim"`
	Relation    string `json:"relation"`
	Scope       string `json:"scope"`
	Assumption  string `json:"assumption_text"`
	Query       string `json:"retrieval_query"`
}

func (f Feedback) Propose(ctx context.Context, c *llm.Client, v harness.Version, repair string, usage *llm.Usage) (Choice, error) {
	var x Choice
	b, err := json.Marshal(f)
	if err != nil {
		return x, err
	}
	reply, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: v.Prompts["evolver"]}, {Role: "user", Content: string(b) + repair}}, nil, usage)
	if err != nil {
		return x, err
	}
	if err := llm.Decode(reply.Content, &x); err != nil {
		return x, err
	}
	if x.Kind == "none" {
		return x, nil
	}
	switch x.Opportunity {
	case "knowledge_gap":
		if x.Kind == "field_graph" && f.Target != "harness" {
			return x, nil
		}
	case "capability_gap", "judgment_correction":
		if x.Kind != "field_graph" && f.Target != "graph" {
			return x, nil
		}
	}
	return x, fmt.Errorf("incompatible opportunity %q for %q (target %q)", x.Opportunity, x.Kind, f.Target)
}

func (f Feedback) Edge(x Choice, round int) (graph.Edge, error) {
	e, ok := f.edges[x.Reference]
	if !ok {
		return e, fmt.Errorf("unknown relation reference")
	}
	if e.Recorded != "" {
		e.Supersedes = e.ID
	} else if x.Supersedes != "" {
		old, ok := f.edges[x.Supersedes]
		if !ok {
			return e, fmt.Errorf("unknown revision reference")
		}
		e.Supersedes = old.ID
	}
	if x.FromClaim != "" {
		e.FromClaim = x.FromClaim
	}
	if x.ToClaim != "" {
		e.ToClaim = x.ToClaim
	}
	if x.Relation != "" {
		e.Relation = x.Relation
	}
	if x.Scope != "" {
		e.Scope = x.Scope
	}
	if x.Assumption != "" {
		e.Assumption = x.Assumption
	}
	if e.Supersedes != "" {
		e.ID = fmt.Sprintf("revision-%d", round)
		e.Recorded = ""
	}
	return e, nil
}

func (x Choice) Check(ctx context.Context, c *llm.Client, v harness.Version, usage *llm.Usage) (harness.Check, error) {
	check := harness.Check{CheckManifest: x.CheckManifest}
	switch x.Kind {
	case "retire":
		for _, old := range v.Checks {
			if old.ID == x.ID && old.Status == "active" {
				old.Status, old.Replaces, old.Diagnosis, old.Purpose = "retired", nil, x.Diagnosis, x.Purpose
				return old, nil
			}
		}
		return check, fmt.Errorf("unknown active check")
	case "llm_rule", "review_principle":
		return check, nil
	case "deterministic_code":
	default:
		return check, fmt.Errorf("invalid evolver check kind")
	}
	manifest, err := json.Marshal(x.CheckManifest)
	if err != nil {
		return check, err
	}
	script, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: v.Prompts["script"]}, {Role: "user", Content: string(manifest)}}, nil, usage)
	if err != nil {
		return check, err
	}
	var source struct {
		Lines []string `json:"lines"`
	}
	if err := llm.Decode(script.Content, &source); err != nil {
		return check, err
	}
	check.Files = map[string]string{"run.py": strings.Join(source.Lines, "\n") + "\n"}
	return check, nil
}
