// Package v0 defines the initial deterministic plugin.
package v0

import "github.com/Mila/Holmes/internal/harness"

var Seed = harness.Check{
	Rule:    harness.Rule{ID: "invalid-probability", Category: "numeric", Trigger: harness.Trigger{Pattern: `(?i)\bp\s*=\s*(?:-\d|1\.[0-9]*[1-9]|[2-9]\d*(?:\.|\b))`}},
	Timeout: 3,
	Tests: harness.Pack{
		Positive: harness.Case{Line: "We report p = 1.25."},
		Hard:     harness.Case{Line: "We report p = 1.00."},
		Clean:    harness.Case{Line: "The sample was shuffled."},
	},
}
