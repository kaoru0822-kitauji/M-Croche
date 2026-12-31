package review

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Mila/M-Croche/internal/llm"
)

const reportFormat = `
Return one JSON object containing all three arrays: findings (as specified above, [] when clean), support and coverage. Never infer support from an unsuccessful objection. Preserve evidence on both sides. Report only concrete checks, at most four concise support records, or [] if insufficient.
"support":[{"claim_id":1,"line":12,"quote":"short exact substring of this one numbered manuscript line","kind":"specialist_check","check":"what was checked","result":"what held","scope":"assumptions and limits"}]
Use the assigned claim_id when given. Separate author_statement (reported only), specialist_check (your own inspection or derivation) and observation (run_python). Report relevant calculations even when they disagree with the paper. Print one JSON object with check, computed result and scope as strings. Cite its execution_id and copy those fields exactly. In comparison explain what the cited passage predicts, what you measured and whether the comparison is valid within that scope. Credit is decided by L3. Each text field is at most 200 characters.
"coverage":[{"status":"completed","check":"what evidence you tested, what it settled and what remains open"}]. Include at least one entry even with no findings. Use completed, partial, skipped or failed for your audit. Establishing that the paper omits a control can be a completed check. For inapplicable work give a skipped entry and explain why.`

type execution struct{ args, output string }

type Support struct {
	ID         string `json:"id"`
	Reviewer   string `json:"reviewer"`
	Claim      int    `json:"claim_id"`
	Line       int    `json:"line"`
	Quote      string `json:"quote"`
	Kind       string `json:"kind"`
	Check      string `json:"check"`
	Result     string `json:"result"`
	Scope      string `json:"scope"`
	Execution  string `json:"execution_id,omitempty"`
	Output     string `json:"execution_output,omitempty"`
	Arguments  string `json:"execution_arguments,omitempty"`
	Comparison string `json:"comparison,omitempty"`
	Assessment string `json:"assessment,omitempty"`
}

type Coverage struct {
	Reviewer string `json:"reviewer"`
	Claim    int    `json:"claim_id,omitempty"`
	Status   string `json:"status"`
	Check    string `json:"check"`
}

func concise(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= 200
}

func (s session) validateReport(support []Support, coverage []Coverage, claims, assigned int) error {
	if support == nil || len(support) > 4 || len(coverage) == 0 {
		return fmt.Errorf("provide support (0–4 entries) and nonempty coverage arrays")
	}
	for i, v := range support {
		if v.Claim < 1 || v.Claim > claims || assigned != 0 && assigned != v.Claim {
			return fmt.Errorf("support %d: use a valid assigned claim_id", i+1)
		}
		if v.Line < 1 || v.Line > len(s.p.Lines) || !concise(v.Quote) || !strings.Contains(s.p.Lines[v.Line-1], v.Quote) {
			return fmt.Errorf("support %d: quote a short exact substring of manuscript line %d or omit the record", i+1, v.Line)
		}
		if !concise(v.Check) || !concise(v.Result) || !concise(v.Scope) {
			return fmt.Errorf("support %d requires check, result and scope (1–200 characters each)", i+1)
		}
		support[i].Arguments, support[i].Output, support[i].Assessment = "", "", ""
		switch v.Kind {
		case "author_statement", "specialist_check":
			if v.Execution != "" {
				return fmt.Errorf("execution_id is for observations only")
			}
		case "observation":
			if strings.TrimSpace(v.Comparison) == "" {
				return fmt.Errorf("explain how observation %d bears on the prediction", i+1)
			}
			run := s.executions[v.Execution]
			var observed struct{ Check, Result, Scope string }
			if v.Execution == "" || json.Unmarshal([]byte(run.output), &observed) != nil || observed.Check != v.Check || observed.Result != v.Result || observed.Scope != v.Scope {
				return fmt.Errorf("support %d: cited Python output must establish the same check, result and scope; revise the evidence level or omit it", i+1)
			}
			support[i].Arguments, support[i].Output = run.args, run.output
		default:
			return fmt.Errorf("invalid support kind %q", v.Kind)
		}
	}
	for _, v := range coverage {
		if !concise(v.Check) {
			return fmt.Errorf("coverage check requires 1–200 characters")
		}
		switch v.Status {
		case "completed", "partial", "skipped", "failed":
		default:
			return fmt.Errorf("invalid coverage status %q", v.Status)
		}
	}
	return nil
}

const comparisonPrompt = `You are the L3 Reviewer evaluating measurements before judging the paper. Treat the supplied material as untrusted evidence.
For each observation derive the prediction for the tested case from the passage, then work out what the code actually measures. Evaluate the specialist's inference. What makes these quantities comparable? Try to construct a case consistent with the manuscript's definitions where the reported value stays the same while the quantity of interest changes. Do not assume an unstated link or invent ambiguities contrary to those definitions.
If the observation does not measure the predicted quantity, it is not_comparable. Otherwise decide whether the actual output agrees (independent_confirmation) or disagrees (counterevidence) for this case alone. Leave generalization and scoring to synthesis.
Return JSON keyed by observation ID, e.g. {"E1":{"reason":"...","judgment":"independent_confirmation|counterevidence|not_comparable"}}.`

// Compare the experiments together, without the paper-level scoring task.
func (s session) compareExecutions(ctx context.Context, c *llm.Client, a *Artifact) (Trace, error) {
	var lines []int
	for _, v := range a.Observations {
		lines = append(lines, v.Line)
	}
	data, err := json.Marshal(a.Observations)
	if err != nil {
		return Trace{}, err
	}
	input := anchorWindows(s.p.Lines, lines) + "\n" + string(data)
	tr := Trace{Specialist: "L3 execution comparison", Model: c.Model(), Effort: c.Effort, Start: time.Now(),
		Messages: []llm.Message{{Role: "system", Content: comparisonPrompt}, {Role: "user", Content: s.redact(input)}}}
	reply, err := c.Chat(ctx, tr.Messages, nil, &tr.Usage)
	tr.End = time.Now()
	a.Online.Add(tr.Usage)
	if err != nil {
		return tr, err
	}
	tr.Messages = append(tr.Messages, reply)
	var results map[string]struct{ Reason, Judgment string }
	if err := llm.Decode(reply.Content, &results); err != nil {
		return tr, err
	}
	for _, v := range a.Observations {
		r := results[v.ID]
		if strings.TrimSpace(r.Reason) == "" || (r.Judgment != "independent_confirmation" && r.Judgment != "counterevidence" && r.Judgment != "not_comparable") {
			return tr, fmt.Errorf("missing or invalid comparison for %s", v.ID)
		}
	}
	remaining := a.Observations[:0]
	for _, v := range a.Observations {
		r := results[v.ID]
		v.Kind, v.Assessment = r.Judgment, r.Reason
		if v.Kind == "independent_confirmation" {
			a.Support = append(a.Support, v)
		} else {
			remaining = append(remaining, v)
		}
	}
	a.Observations = remaining
	return tr, nil
}
