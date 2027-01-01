package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleBudget = `max_cost_usd: 3.00 # per paper
max_wall_time_seconds: 1200
max_concurrent_calls: 8
synthesis_reserve:
  cost_usd: 0.45
  seconds: 120
max_tool_rounds:
  proof: 20
  methodology: 10
  verifier: 10
  synthesis: 3
`

func TestLoadBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.yaml")
	for _, change := range [][2]string{{"", ""}, {"proof", "other"}, {"  proof", " proof"}, {"proof: 20", "proof:20"}, {"proof: 20", "proof: 3\n  proof: 20"}, {"3.00", "NaN"}, {"1200", "120"}, {"8", "1.5"}, {"0.45", "3.01"}, {"  seconds: 120", ""}, {"max_tool_rounds:", "max_tool_rounds: {}"}} {
		raw := strings.Replace(sampleBudget, change[0], change[1], 1)
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		b, err := LoadBudget(path)
		if raw == sampleBudget {
			if err != nil || b.Rounds.Methodology != 10 || b.Reserve.Cost != 0.45 {
				t.Fatal(b, err)
			}
		} else if err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestUpdateBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.yaml")
	for _, update := range []string{"  max_cost_usd: 4\n  max_wall_time_seconds: 450", "  max_cost_usd: 4", "  max_cost_usd: 0.1\n  max_wall_time_seconds: 450", "  max_cost_usd: 4\n  max_wall_time_seconds: 120"} {
		if err := os.WriteFile(path, []byte(sampleBudget+"update:\n"+update), 0600); err != nil {
			t.Fatal(err)
		}
		b, err := LoadBudget(path)
		if update == "  max_cost_usd: 4\n  max_wall_time_seconds: 450" {
			if err != nil || b.Update.Cost != 4 || b.Update.Seconds != 450 {
				t.Fatal(b, err)
			}
			work, judge, cancel := b.UpdateContexts(t.Context())
			first, _ := work.Deadline()
			last, _ := judge.Deadline()
			cancel()
			if last.Sub(first).Seconds() != 120 {
				t.Fatal(first, last)
			}
		} else if err == nil {
			t.Fatal(update)
		}
	}
}
