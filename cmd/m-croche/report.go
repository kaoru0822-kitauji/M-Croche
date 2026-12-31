package main

import (
	"errors"
	"fmt"
	"html"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

func render(path, out string) error {
	if path == "" || out == "" {
		return errors.New("--review and --out required")
	}
	var a review.Artifact
	if err := store.Read(path, &a); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Review of %s\n\n%s · %s\n\n", html.EscapeString(a.Title), a.ID, a.Version)
	if a.SynthesisError != "" {
		fmt.Fprintf(&b, "## Partial assessment\n\n%s\n\n", html.EscapeString(a.SynthesisError))
	}
	if a.Basis != "" {
		fmt.Fprintf(&b, "## Basis for judgment\n\n%s\n\n", html.EscapeString(a.Basis))
	}
	if len(a.Incomplete) > 0 {
		fmt.Fprintf(&b, "## Incomplete checks\n\n%s\n\n", a.ConfidenceLimit)
		for _, item := range a.Incomplete {
			fmt.Fprintf(&b, "- %s (%s)\n", html.EscapeString(item.Check), html.EscapeString(item.Reason))
		}
		b.WriteByte('\n')
	}
	if assessment := a.Synthesis; assessment != nil {
		b.WriteString("## Overall Assessment & Scores\n\n")
		fmt.Fprintf(&b, "%s\n\n", html.EscapeString(assessment.Summary))
		s := assessment.Scores
		b.WriteString("| Criterion | Rating |\n| --- | ---: |\n")
		fmt.Fprintf(&b, "| Soundness | %d/4 |\n| Presentation | %d/4 |\n| Originality | %d/4 |\n| Significance | %d/4 |\n", s.Soundness, s.Presentation, s.Originality, s.Significance)
		fmt.Fprintf(&b, "| Overall | %d/10 |\n| Confidence | %d/5 |\n| Recommendation | %s |\n\n", s.Overall, s.Confidence, html.EscapeString(s.Recommendation))
		fmt.Fprintf(&b, "### L3 Synthesis\n\n%s\n\n### Rationales\n\n", html.EscapeString(assessment.Taste))
		for _, r := range assessment.GraphNovelty {
			fmt.Fprintf(&b, "Graph-based novelty — %s (%s)\n\n", html.EscapeString(r.Reason), html.EscapeString(strings.Join(r.CitedIDs, ", ")))
		}
		for _, v := range assessment.Consequences {
			fmt.Fprintf(&b, "#### %s\n\nLoses support — %s (%s)\n\nRemains defensible — %s (%s)\n\n", v.Finding, html.EscapeString(v.Lost.Reason), html.EscapeString(strings.Join(v.Lost.CitedIDs, ", ")), html.EscapeString(v.Survives.Reason), html.EscapeString(strings.Join(v.Survives.CitedIDs, ", ")))
		}
		for _, r := range assessment.Unresolved {
			fmt.Fprintf(&b, "Unresolved — %s (%s)\n\n", html.EscapeString(r.Reason), html.EscapeString(strings.Join(r.CitedIDs, ", ")))
		}
		for _, r := range assessment.Rationales {
			fmt.Fprintf(&b, "- %s (%s)\n", html.EscapeString(r.Reason), html.EscapeString(strings.Join(r.CitedIDs, ", ")))
		}
		b.WriteByte('\n')
	}
	if len(a.Relations) > 0 {
		b.WriteString("## FieldGraph sources\n\n")
		for _, v := range a.Relations {
			fmt.Fprintf(&b, "- %s · %s (%s) %s %s (%s) — “%s”\n", v.Citation, html.EscapeString(v.From), v.FromDate, v.Relation, html.EscapeString(v.To), v.SourceDate, html.EscapeString(v.Quote))
		}
		b.WriteByte('\n')
	}
	if evidence := slices.Concat(a.Support, a.Observations); len(evidence) > 0 {
		b.WriteString("## Evidence\n\n")
		for _, v := range evidence {
			fmt.Fprintf(&b, "- %s · Claim %d · %s (%s, line %d) — %s. %s (%s)\n", v.ID, v.Claim, html.EscapeString(v.Kind), html.EscapeString(v.Reviewer), v.Line, html.EscapeString(v.Check), html.EscapeString(v.Result), html.EscapeString(v.Scope))
			if v.Execution != "" {
				fmt.Fprintf(&b, "  - Execution %s — %s\n  - Specialist — %s\n  - L3 — %s\n", html.EscapeString(v.Execution), html.EscapeString(v.Output), html.EscapeString(v.Comparison), html.EscapeString(v.Assessment))
			}
		}
		b.WriteByte('\n')
	}
	if len(a.Coverage) > 0 {
		b.WriteString("## Audit coverage\n\n")
		for _, v := range a.Coverage {
			fmt.Fprintf(&b, "- %s · %s — %s\n", html.EscapeString(v.Reviewer), html.EscapeString(v.Status), html.EscapeString(v.Check))
		}
		b.WriteByte('\n')
	}
	for _, section := range []struct {
		title   string
		impacts []review.Impact
	}{
		{"Core-Claim Breakers", []review.Impact{review.Breaker}},
		{"Substantive Findings & Unresolved Concerns", []review.Impact{review.Concern, review.Unresolved}},
		{"Clarity & Presentation Questions", []review.Impact{review.Clarity}},
		{"Minor Technical Issues", []review.Impact{review.Minor}},
		{"Failed Verification Checks", []review.Impact{review.FailedCheck}},
	} {
		fmt.Fprintf(&b, "## %s\n\n", section.title)
		count := 0
		if section.impacts[0] == review.Concern && a.Dossier != "" {
			fmt.Fprintf(&b, "### Domain & Baseline Dossier\n\n%s\n\n", html.EscapeString(a.Dossier))
			count++
		}
		for _, f := range slices.Concat(a.Findings, a.Clarity) {
			if !slices.Contains(section.impacts, a.Impact(f)) {
				continue
			}
			count++
			fmt.Fprintf(&b, "### %s · %s · %s", f.ID, f.Category, f.Status)
			if f.Impact != "" {
				fmt.Fprintf(&b, " · %s", f.Impact)
			}
			b.WriteString("\n\n")
			if f.Core > 0 && f.Core <= len(a.Claims) {
				fmt.Fprintf(&b, "**Claim %d** %s\n\n", f.Core, html.EscapeString(a.Claims[f.Core-1].Statement))
			}
			f.Lines = slices.Clone(f.Lines)
			slices.Sort(f.Lines)
			f.Lines = slices.Compact(f.Lines)
			for i := 0; i < len(f.Lines); {
				first := f.Lines[i]
				anchor, ok := a.Anchors[first]
				if !ok {
					return fmt.Errorf("missing source line %d in frozen review", first)
				}
				end := i + 1
				for end < len(f.Lines) && f.Lines[end] == f.Lines[end-1]+1 {
					next, ok := a.Anchors[f.Lines[end]]
					if !ok || next.Section != anchor.Section {
						break
					}
					end++
				}
				section := paper.HeadingText(anchor.Section)
				b.WriteString("**")
				if section != "" && !strings.ContainsAny(section, "∞√∑") {
					fmt.Fprintf(&b, "%s ", html.EscapeString(section))
				}
				fmt.Fprintf(&b, "L%d", first)
				if end > i+1 {
					fmt.Fprintf(&b, "–%d", f.Lines[end-1])
				}
				b.WriteString("**\n\n")
				for _, n := range f.Lines[i:end] {
					fmt.Fprintf(&b, "> %s\n", html.EscapeString(a.Anchors[n].Text))
				}
				b.WriteByte('\n')
				i = end
			}
			fmt.Fprintf(&b, "**%s** %s\n\n", f.EvidenceType, html.EscapeString(f.Evidence))
			if a.Impact(f) != review.FailedCheck && f.Question != "" {
				fmt.Fprintf(&b, "**For the authors** %s\n\n", html.EscapeString(f.Question))
			}
		}
		if count == 0 {
			b.WriteString("None.\n\n")
		}
	}
	u := a.Online
	fmt.Fprintf(&b, "## Review cost\n\n%d calls · %d input tokens (%d cached) · %d output tokens · $%.7f online\n\nOffline evolution is accounted for separately at run level.\n", u.Calls, u.Prompt, u.Cached, u.Completion, u.USD)
	return store.Write(out, []byte(b.String()))
}

type queue struct {
	Random   []string `json:"random"`
	Disputed []string `json:"disputed"`
}
type annotation struct {
	Category string `json:"category"`
	Line     int    `json:"line"`
	Comment  string `json:"comment"`
}

// The independent queue contains identifiers only. Reveal comparisons separately.
func sample(root, out, expert string, k, m int) error {
	if root == "" || out == "" || k < 0 || m < 0 {
		return errors.New("require --run, --out and nonnegative sample sizes")
	}
	var state loop.State
	if err := store.Read(filepath.Join(root, "state.json"), &state); err != nil {
		return err
	}
	q := queue{Random: []string{}, Disputed: []string{}}
	if expert == "" {
		if k > len(state.Completed) {
			return errors.New("random sample exceeds completed papers")
		}

		for _, i := range rand.New(rand.NewSource(1)).Perm(len(state.Completed)) {
			if len(q.Random) == k && len(q.Disputed) == m {
				break
			}
			id := state.Completed[i]
			var a review.Artifact
			if err := store.Read(loop.ReviewPath(root, i, id), &a); err != nil {
				return err
			}
			if a.ID != id {
				return errors.New("mismatched review")
			}
			if len(q.Random) < k {
				q.Random = append(q.Random, id)
			} else if slices.ContainsFunc(a.Friction, func(f review.Friction) bool { return f.Kind == "panel_disagreement" }) || slices.ContainsFunc(a.Findings, func(f harness.Finding) bool { return f.Status == "unresolved" }) {
				q.Disputed = append(q.Disputed, id)
			} else {
				continue
			}

		}
		return store.JSON(out, q)
	}
	if err := store.Read(out, &q); err != nil {
		return err
	}
	selected := map[string]review.Artifact{}
	for _, id := range slices.Concat(q.Random, q.Disputed) {
		index := slices.Index(state.Completed, id)
		if _, ok := selected[id]; ok || index < 0 {
			return fmt.Errorf("unknown or duplicate sample %s", id)
		}
		var a review.Artifact
		if err := store.Read(loop.ReviewPath(root, index, id), &a); err != nil {
			return err
		}
		selected[id] = a
	}
	var notes map[string][]annotation
	if err := store.Read(expert, &notes); err != nil {
		return err
	}
	for id := range notes {
		if _, ok := selected[id]; !ok {
			return fmt.Errorf("annotation outside queue: %s", id)
		}
	}
	for id := range selected {
		if notes[id] == nil {
			return fmt.Errorf("record blind assessment of %s before comparison (empty list for a clean audit)", id)
		}
		for _, row := range notes[id] {
			if row.Line < 1 || row.Category == "" {
				return errors.New("expert annotation requires line and category")
			}
		}
	}
	// Freeze independent observations before exposing any machine findings.
	path := out + ".blind.json"
	var original map[string][]annotation
	if err := store.Read(path, &original); errors.Is(err, os.ErrNotExist) {
		if err := store.JSON(path, notes); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !reflect.DeepEqual(notes, original) {
		return errors.New("blind assessments already locked")
	}
	var report strings.Builder
	report.WriteString("# Editor comparison\n\nMatches use category and shared line. Check the evidence before resolving disagreements.\n")
	for _, group := range []struct {
		name string
		ids  []string
	}{{"Random sample", q.Random}, {"Disputed sample", q.Disputed}} {
		fmt.Fprintf(&report, "\n## %s\n", group.name)
		for _, id := range group.ids {
			fmt.Fprintf(&report, "\n### %s\n\n", id)
			rows := notes[id]
			matched := map[string]bool{}
			for _, row := range rows {

				label := "Expert only"
				for _, f := range selected[id].Findings {
					if f.Category == row.Category && slices.Contains(f.Lines, row.Line) && !matched[f.ID] {
						label = "Shared with " + f.ID + " (" + f.Status + ")"
						matched[f.ID] = true
						break
					}
				}
				fmt.Fprintf(&report, "- %s · %s L%d · %s\n", label, html.EscapeString(row.Category), row.Line, html.EscapeString(row.Comment))
			}
			for _, f := range selected[id].Findings {
				if !matched[f.ID] {
					fmt.Fprintf(&report, "- M-Croche only · %s (%s) · %s %v · %s\n", f.ID, f.Status, f.Category, f.Lines, html.EscapeString(f.Evidence))
				}
			}
			if len(rows) == 0 && len(selected[id].Findings) == 0 {
				report.WriteString("Neither review reported a concern.\n")
			}
		}
	}
	return store.Write(filepath.Join(filepath.Dir(out), "editor_report.md"), []byte(report.String()))
}
