package review

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const reportFormat = `
Return one JSON object containing all three arrays: findings (as specified above, [] when clean), support and coverage. Never infer support from an unsuccessful objection. Preserve evidence on both sides. Report only concrete checks, at most four concise support records, or [] if insufficient.
"support":[{"claim_id":1,"line":12,"quote":"short exact substring of this one numbered manuscript line","kind":"specialist_check","check":"what was checked","result":"what held","scope":"assumptions and limits"}]
Use the assigned claim_id when given. Separate author_statement (reported only), specialist_check (your own inspection or derivation) and independent_confirmation (independently reproduced with a successful run_python call, include its execution_id). Each text field is at most 200 characters.
"coverage":[{"status":"completed","check":"what was assessed or left open"}]. Include at least one entry even with no findings. Use completed, partial, skipped or failed. For inapplicable work give a skipped entry and explain why.`

type Support struct {
	ID        string `json:"id"`
	Reviewer  string `json:"reviewer"`
	Claim     int    `json:"claim_id"`
	Line      int    `json:"line"`
	Quote     string `json:"quote"`
	Kind      string `json:"kind"`
	Check     string `json:"check"`
	Result    string `json:"result"`
	Scope     string `json:"scope"`
	Execution string `json:"execution_id,omitempty"`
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
		switch v.Kind {
		case "author_statement", "specialist_check":
			if v.Execution != "" {
				return fmt.Errorf("execution_id is for independent confirmation only")
			}
		case "independent_confirmation":
			if v.Execution == "" || !s.executions[v.Execution] {
				return fmt.Errorf("independent confirmation requires a successful run_python execution_id")
			}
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
