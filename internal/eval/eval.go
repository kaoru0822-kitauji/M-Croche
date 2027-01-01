// Package eval is the only consumer of benchmark labels.
package eval

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"path/filepath"
	"slices"
	"text/tabwriter"

	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

type label struct {
	Category string `json:"category"`
	Line     int    `json:"line"`
	Start    int    `json:"start_line,omitempty"`
	End      int    `json:"end_line,omitempty"`
	Family   string `json:"family"`
}

func (l label) matches(lines []int) bool {
	if l.Start == 0 && l.End == 0 {
		return slices.Contains(lines, l.Line)
	}
	return slices.ContainsFunc(lines, func(n int) bool { return n >= l.Start && n <= l.End })
}

type counts struct{ hits, reported, total, clean, alarms, repeated, forgotten int }

func scorePaper(a review.Artifact, truth []label, learned map[string]bool) counts {
	c := counts{total: len(truth)}
	hit := make([]bool, len(truth))
	seen := map[string]map[int]bool{}
	for _, f := range a.Findings {
		if f.Status != "verified" {
			continue
		}
		if seen[f.Category] == nil {
			seen[f.Category] = map[int]bool{}
		}
		duplicate := false
		for _, line := range f.Lines {
			if seen[f.Category][line] {
				duplicate = true
			}
			seen[f.Category][line] = true
		}
		if duplicate {
			continue
		}
		c.reported++
		for i, l := range truth {
			if !hit[i] && f.Category == l.Category && l.matches(f.Lines) {
				c.hits++
				hit[i] = true
				break
			}
		}
	}
	if c.total == 0 {
		c.clean = 1
		if c.reported > 0 {
			c.alarms = 1
		}
	}
	// Forgetting is a miss on a later instance of a previously solved family.
	for i, l := range truth {
		if learned[l.Family] {
			c.repeated++
			if !hit[i] {
				c.forgotten++
			}
		}
	}
	for i, l := range truth {
		if hit[i] && l.Family != "" {
			learned[l.Family] = true
		}
	}
	return c
}

func ratio(n, d int) *float64 {
	if d == 0 {
		return nil
	}
	r := float64(n) / float64(d)
	return &r
}

func metrics(rows []counts) map[string]*float64 {
	var c counts
	for _, r := range rows {
		c.hits += r.hits
		c.reported += r.reported
		c.total += r.total
		c.clean += r.clean
		c.alarms += r.alarms
		c.repeated += r.repeated
		c.forgotten += r.forgotten
	}
	return map[string]*float64{"precision": ratio(c.hits, c.reported), "recall": ratio(c.hits, c.total), "false_alarm_rate": ratio(c.alarms, c.clean), "forgetting_rate": ratio(c.forgotten, c.repeated)}
}

func intervals(rows []counts) map[string][2]float64 {
	rng := rand.New(rand.NewSource(1))
	sample := make([]counts, len(rows))
	draws := map[string][]float64{}
	for range 1000 {
		for i := range sample {
			sample[i] = rows[rng.Intn(len(rows))]
		}
		for k, v := range metrics(sample) {
			// A resample can have no clean papers or no eligible findings.
			if v != nil {
				draws[k] = append(draws[k], *v)
			}
		}
	}
	bounds := map[string][2]float64{}
	for k, v := range draws {
		slices.Sort(v)
		bounds[k] = [2]float64{v[len(v)/40], v[len(v)*39/40]}
	}
	return bounds
}

func Score(root, labels string) error {
	var s loop.State
	if err := store.Read(filepath.Join(root, "state.json"), &s); err != nil {
		return err
	}
	var truth map[string][]label
	if err := store.Read(labels, &truth); err != nil {
		return err
	}
	if len(s.Completed) == 0 {
		return errors.New("no completed reviews")
	}
	learned := map[string]bool{}
	var rows []counts
	hits, infra := 0, 0
	for i, id := range s.Completed {
		expected, ok := truth[id]
		if !ok {
			return errors.New("missing paper labels")
		}
		var a review.Artifact
		if err := store.Read(loop.ReviewPath(root, i, id), &a); err != nil {
			return err
		}
		if a.ID != id {
			return errors.New("review id mismatch")
		}
		for _, stats := range a.Stats {
			infra += stats.Errors
		}
		row := scorePaper(a, expected, learned)
		rows = append(rows, row)
		hits += row.hits
	}
	scores := map[string]any{"infra_error": infra, "audit_cost": s.AuditCost, "papers": len(rows), "confirmed_findings": hits, "online_cost": s.Online, "offline_cost": s.Offline, "bootstrap_95": intervals(rows)}
	for k, v := range metrics(rows) {
		scores[k] = v
	}
	total := llm.Usage{}
	total.Add(s.Online)
	total.Add(s.Offline)
	total.Add(s.AuditCost)
	for prefix, u := range map[string]llm.Usage{"online_": s.Online, "": total} {
		scores[prefix+"tokens_per_finding"] = ratio(u.Prompt+u.Completion, hits)
		var dollars *float64
		if hits > 0 && u.USD > 0 {
			value := u.USD / float64(hits)
			dollars = &value
		}
		scores[prefix+"cost_per_finding_usd"] = dollars
	}
	return store.JSON(filepath.Join(root, "eval", "scores.json"), scores)
}

func Compare(out io.Writer, roots []string, labels string) error {
	if len(roots) < 2 {
		return errors.New("compare requires two or more runs")
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "Run\tPrecision\tRecall\tFalse alarm\tForgetting\tOnline tokens\tUSD\tOffline tokens\tUSD\tInfra errors")
	var ids []string
	for _, root := range roots {
		var state loop.State
		if err := store.Read(filepath.Join(root, "state.json"), &state); err != nil {
			return err
		}
		if ids != nil && !slices.Equal(ids, state.Completed) {
			return errors.New("cannot compare different paper sequences")
		}
		ids = state.Completed
		if err := Score(root, labels); err != nil {
			return err
		}
		var scores map[string]any
		if err := store.Read(filepath.Join(root, "eval", "scores.json"), &scores); err != nil {
			return err
		}
		fmt.Fprint(table, filepath.Base(root))
		for _, key := range []string{"precision", "recall", "false_alarm_rate", "forgetting_rate"} {
			if val := scores[key]; val != nil {
				fmt.Fprintf(table, "\t%.4f", val)
			} else {
				fmt.Fprint(table, "\tn/a")
			}
		}
		for _, cost := range []llm.Usage{state.Online, state.Offline} {
			fmt.Fprintf(table, "\t%d\t%.7f", cost.Prompt+cost.Completion, cost.USD)
		}
		fmt.Fprintf(table, "\t%v\n", scores["infra_error"])
	}
	return table.Flush()
}
