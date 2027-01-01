package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

func TestRenderSampleAndCompare(t *testing.T) {
	root := t.TempDir()
	state := loop.State{Completed: []string{"one", "two", "three"}}
	if err := store.JSON(filepath.Join(root, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	for i, id := range state.Completed {
		a := review.Artifact{Dossier: "Sources", Claims: review.ClaimMap{{Statement: "test"}}, Clarity: []harness.Finding{{ID: "Q1", Status: "clarity"}}, ID: id, Title: "Study", Anchors: map[int]review.Anchor{4: {Text: "Result.", Section: "Results"}, 3: {Text: "The mean was five.", Section: "Results"}}, Findings: []harness.Finding{
			{ID: "F9", Status: "unresolved", EvidenceType: "verification_failure", Evidence: "service unavailable", Question: "unchecked question"},
			{ID: "F1", Severity: "minor", Category: "numeric", Lines: []int{4, 3, 3}, Status: "unresolved"},
			{ID: "F3", Impact: "fatal", Track: review.L2, Severity: "major", Core: 1, Status: "verified"},
			{ID: "F4", Track: review.L2, Severity: "major", Status: "verified"},
			{ID: "F5", Track: review.L2, Severity: "major", Status: "unresolved"},
			{ID: "F6", Track: review.L1, Severity: "minor", Status: "verified"},
			{ID: "F7", Track: review.L2, Severity: "major", Category: "assumption", Core: 1, Status: "verified", Impact: "localized_fixable"},
			{ID: "F8", Track: review.L1, Severity: "major", Category: "code_align", Status: "verified", Impact: "substantive"},
			{ID: "F2", Severity: "major", Impact: "fatal", Category: "math", Lines: []int{3}, EvidenceType: "code_rerun", Status: "verified"},
		}}
		if err := store.JSON(loop.ReviewPath(root, i, id), a); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if err := run([]string{"render", "--review", loop.ReviewPath(root, 0, "one"), "--out", filepath.Join(root, "report.md")}); err != nil {
		t.Fatal(err)
	}
	report := read("report.md")
	for _, heading := range []string{"Core-Claim Breakers", "Substantive Findings & Unresolved Concerns", "Clarity & Presentation Questions", "Minor Technical Issues"} {
		if !strings.Contains(report, "## "+heading) {
			t.Fatal(report)
		}
	}
	if !strings.Contains(report, "> The mean was five.") || !strings.Contains(report, "Results L3–4") || strings.Count(report, "> Result.") != 1 || !strings.Contains(report, "code_rerun") || strings.Index(report, "F2") > strings.Index(report, "F1") {
		t.Fatal(report)
	}
	scientific, failed, found := strings.Cut(report, "## Failed Verification Checks")
	if !found || strings.Contains(scientific, "F9") || !strings.Contains(failed, "service unavailable") || strings.Contains(report, "unchecked question") {
		t.Fatal(report)
	}
	groups := strings.Split(report, "\n## ")
	for i, items := range [][]string{{"### F2 · math · verified · fatal", "### F3"}, {"### Domain & Baseline Dossier", "### F1 · numeric · unresolved", "### F4", "### F5", "### F8 · code_align · verified · substantive"}, {"### Q1"}, {"### F6", "### F7 · assumption · verified · localized_fixable"}} {
		for _, item := range items {
			if !strings.Contains(groups[i+1], item) {
				t.Fatal(report)
			}
		}
	}
	path := filepath.Join(root, "queue.json")
	args := []string{"sample", "--run", root, "--random", "1", "--disputed", "1", "--out", path}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	first := read("queue.json")
	var q queue
	if err := store.Read(path, &q); err != nil || len(q.Random) != 1 || len(q.Disputed) != 1 || slices.Contains(q.Random, q.Disputed[0]) || strings.Contains(first, "mean") {
		t.Fatal(err, q)
	}
	notes := filepath.Join(root, "expert.json")
	if err := store.JSON(notes, map[string][]annotation{q.Disputed[0]: {}, q.Random[0]: {{Category: "math", Line: 3, Comment: "counterexample"}, {Category: "citation", Line: 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := run(append(args, "--expert", notes)); err != nil {
		t.Fatal(err)
	}
	comparison := read("editor_report.md")
	if !strings.Contains(comparison, "## Random sample") || !strings.Contains(comparison, "## Disputed sample") {
		t.Fatal("mixed samples")
	}
	if err := store.JSON(notes, map[string][]annotation{q.Random[0]: {}, q.Disputed[0]: {}}); err != nil {
		t.Fatal(err)
	}
	if err := run(append(args, "--expert", notes)); err == nil {
		t.Fatal("revised after disclosure")
	}
	if first != read("queue.json") || !strings.Contains(comparison, "Shared with F2") || !strings.Contains(comparison, "Expert only") || !strings.Contains(comparison, "M-Croche only") {
		t.Fatal(comparison)
	}
}

func TestRenderSynthesis(t *testing.T) {
	dir := t.TempDir()
	path, out := filepath.Join(dir, "review.json"), filepath.Join(dir, "report.md")
	a := review.Artifact{Synthesis: &review.Synthesis{
		Summary: "Contribution & scope", Taste: "A <limited> advance.",
		Scores:     review.Scores{Soundness: 1, Presentation: 2, Originality: 3, Significance: 4, Overall: 5, Confidence: 3, Recommendation: "Borderline"},
		Rationales: []review.Rationale{{Reason: "Missing support", CitedIDs: []string{"F1", "Claim 1"}}, {Reason: "Unclear scope", CitedIDs: []string{"Q1"}}},
	}}
	if err := store.JSON(path, a); err != nil {
		t.Fatal(err)
	}
	if err := render(path, out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Overall Assessment & Scores", "Contribution &amp; scope", "| Soundness | 1/4 |", "| Presentation | 2/4 |", "| Originality | 3/4 |", "| Significance | 4/4 |", "| Overall | 5/10 |", "| Confidence | 3/5 |", "| Recommendation | Borderline |", "A &lt;limited&gt; advance.", "Missing support (F1, Claim 1)", "Unclear scope (Q1)"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %q", want)
		}
	}
}
