package main

import (
	"errors"
	"fmt"
	"html"
	"math/rand"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/loop"
	"github.com/Mila/Holmes/internal/review"
	"github.com/Mila/Holmes/internal/store"
)

var smallCaps = regexp.MustCompile(`\b([A-Z]) ([A-Z]{2,})\b`)

func impact(f harness.Finding, claims review.ClaimMap) int {
	switch {
	case f.Status == "clarity":
		return 2
	case f.Status == "unresolved":
		return 1
	case f.Status == "verified" && f.Severity == "major" && (f.Track != review.L2 || f.Core > 0 && f.Core <= len(claims)):
		return 0
	case f.Track == review.L2:
		return 1
	default:
		return 3
	}
}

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
	for index, group := range []string{"Core-Claim Breakers", "Methodological, Assumption & Field-Positioning Concerns", "Clarity & Presentation Questions", "Minor Technical Issues"} {
		fmt.Fprintf(&b, "## %s\n\n", group)
		count := 0
		if index == 1 && a.Dossier != "" {
			fmt.Fprintf(&b, "### Domain & Baseline Dossier\n\n%s\n\n", html.EscapeString(a.Dossier))
			count++
		}
		for _, f := range slices.Concat(a.Findings, a.Clarity) {
			if impact(f, a.Claims) != index {
				continue
			}
			count++
			fmt.Fprintf(&b, "### %s · %s · %s\n\n", f.ID, f.Category, f.Status)
			if f.Core > 0 && f.Core <= len(a.Claims) {
				fmt.Fprintf(&b, "**Claim %d** %s\n\n", f.Core, html.EscapeString(a.Claims[f.Core-1].Statement))
			}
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
				section := anchor.Section
				// PDF small caps often separate the initial capital from the word.
				if strings.ToUpper(section) == section {
					section = smallCaps.ReplaceAllString(section, "$1$2")
				}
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
			if f.Question != "" {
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
	if k > len(state.Completed) {
		return errors.New("random sample exceeds completed papers")
	}
	q := queue{Random: []string{}, Disputed: []string{}}
	selected := map[string]review.Artifact{}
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
		selected[id] = a
	}
	if err := store.JSON(out, q); err != nil {
		return err
	}
	if expert == "" {
		return nil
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
	var report strings.Builder
	report.WriteString("# Editor comparison\n\nUse the random sample to check for weaknesses missed by the entire panel. Matches use category and shared line. Check the evidence before resolving disagreements.\n")
	for _, id := range slices.Concat(q.Random, q.Disputed) {
		fmt.Fprintf(&report, "\n## %s\n\n", id)
		rows, ok := notes[id]
		if !ok {
			report.WriteString("Awaiting independent review.\n")
			continue
		}
		matched := map[string]bool{}
		for _, row := range rows {
			if row.Line < 1 || row.Category == "" {
				return errors.New("expert annotation requires line and category")
			}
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
				fmt.Fprintf(&report, "- Holmes only · %s (%s) · %s %v · %s\n", f.ID, f.Status, f.Category, f.Lines, html.EscapeString(f.Evidence))
			}
		}
		if len(rows) == 0 && len(selected[id].Findings) == 0 {
			report.WriteString("Neither review reported a concern.\n")
		}
	}
	return store.Write(filepath.Join(filepath.Dir(out), "editor_report.md"), []byte(report.String()))
}
