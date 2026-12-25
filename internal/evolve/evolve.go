package evolve

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/review"
)

type Summary map[string]map[string]int

var subject = regexp.MustCompile(`(?i)\b(patient|subject|participant|person)s?\b`)

// Project onto a closed vocabulary. Free text, including tool errors and
// manuscript literals, cannot cross this boundary even if redaction would miss it.
func Sanitize(events []review.Friction) Summary {
	out := Summary{}
	for _, f := range events {
		switch f.Kind {
		case "expensive_discovery", "tool_failure", "unresolved_concern":
		default:
			continue
		}
		category := f.Category
		if !harness.ValidCategory(category) {
			continue
		}
		if out[category] == nil {
			out[category] = map[string]int{}
		}
		out[category][f.Kind]++
		if category == "data_split" && subject.MatchString(f.Summary) {
			out[category]["subject_level"]++
		}
	}
	return out
}

const prompt = `Think briefly. Keep the regexps simple. Design one deterministic scientific review check to automate the recurring manual work described by the sanitized friction counts. Return ONLY the check JSON:
{"id":"short-lowercase-name","category":"exact top-level key of the input","timeout_sec":3,"trigger":{"pattern":"Go regexp matching the claim line","suffix":".csv"},"key_column":"regexp","group_column":"regexp","left":"regexp","right":"regexp","tests":{"positive":{"line":"...","csv":"..."},"hard_negative":{"line":"...","csv":"..."},"clean_negative":{"line":"...","csv":"..."}}}
The trigger matches one manuscript line. For subject_level data splits check claims of testing on unseen patients or subjects. Use compact case-insensitive Go regexps for varied wording and common synonyms for entity ID columns, group columns and train/test values. The interpreter matches key_column and group_column against CSV headers, left and right against group values, and flags keys shared across groups. Generate actual CSV strings with headers and newline escapes. Positive must flag. Hard negative must exercise the same claim on disjoint groups with repeats within one group. Clean negative should allow legitimate sharing without a disjointness claim. Both must stay silent. For a plain line error omit all four column/value expressions, suffix and csv; matching lines are flagged directly. Do not use lookarounds, backreferences, real identifiers or file paths.`

func Propose(ctx context.Context, c *llm.Client, s Summary, repair string) (harness.Check, llm.Usage, error) {
	var cost llm.Usage
	var check harness.Check
	b, err := json.Marshal(s)
	if err != nil {
		return check, cost, err
	}
	m, err := c.Chat(ctx, []llm.Message{{Role: "system", Content: prompt}, {Role: "user", Content: string(b) + repair}}, nil, &cost)
	if err != nil {
		return check, cost, err
	}
	if err := llm.Decode(m.Content, &check); err != nil {
		return check, cost, fmt.Errorf("invalid evolver JSON (%T, %d bytes, %d completion tokens)", err, len(m.Content), cost.Completion)
	}
	// The category belongs to the discovery. Only a mixed block needs
	// the model to select which category to address.
	if len(s) == 1 {
		for category := range s {
			check.Category = category
		}
	}
	return check, cost, nil
}
