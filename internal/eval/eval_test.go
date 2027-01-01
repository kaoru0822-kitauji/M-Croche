package eval

import (
	"io"
	"path/filepath"
	"testing"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

func TestRangesAndCostSplit(t *testing.T) {
	root := t.TempDir()
	s := loop.State{Completed: []string{"demo"}, Online: llm.Usage{Prompt: 10, Completion: 6, USD: 2}, Offline: llm.Usage{Prompt: 4, USD: 1}}
	a := review.Artifact{ID: "demo", Findings: []harness.Finding{
		{Category: "math", Status: "verified", Lines: []int{2}},
		{Category: "citation", Status: "verified", Lines: []int{5, 6}},
		{Category: "citation", Status: "verified", Lines: []int{6}},
	}}
	truth := map[string][]label{"demo": {{Category: "math", Line: 2}, {Category: "citation", Start: 3, End: 5}}}
	labels := filepath.Join(root, "truth.json")
	for path, v := range map[string]any{labels: truth, filepath.Join(root, "state.json"): s, loop.ReviewPath(root, 0, a.ID): a} {
		if err := store.JSON(path, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := Score(root, labels); err != nil {
		t.Fatal(err)
	}
	var scores map[string]any
	if err := store.Read(filepath.Join(root, "eval", "scores.json"), &scores); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]float64{"precision": 1, "recall": 1, "tokens_per_finding": 10, "online_tokens_per_finding": 8, "cost_per_finding_usd": 1.5, "online_cost_per_finding_usd": 1} {
		if scores[k] != want {
			t.Errorf("%s got %v want %v", k, scores[k], want)
		}
	}
}

func TestVenueInvariance(t *testing.T) {
	roots := []string{t.TempDir(), t.TempDir()}
	labels := filepath.Join(roots[0], "labels.json")
	if err := store.JSON(labels, map[string][]label{"study": {{Category: "numeric", Line: 3}}}); err != nil {
		t.Fatal(err)
	}
	a := review.Artifact{ID: "study", ManuscriptHash: "same", HarnessHash: "same", Findings: []harness.Finding{{Track: review.L1, Category: "numeric", Status: "verified", Lines: []int{3}}}}
	for i, root := range roots {
		a.Venue = []string{"first", "second"}[i]
		a.VenueRules = []string{a.Venue + " criterion"}
		path := loop.ReviewPath(root, 0, a.ID)
		tr := review.Trace{Specialist: []string{"Methodology", "Methodology (Claim 1)"}[i], Messages: []llm.Message{{Content: review.VenueCriteria(a.Venue, a.VenueRules)}}}
		for name, v := range map[string]any{path: a, filepath.Join(root, "state.json"): loop.State{Completed: []string{a.ID}}, filepath.Join(filepath.Dir(path), "trace.jsonl"): tr} {
			if err := store.JSON(name, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := VenueInvariance(io.Discard, roots, labels); err != nil {
		t.Fatal(err)
	}
	a.Findings = nil
	if err := store.JSON(loop.ReviewPath(roots[1], 0, a.ID), a); err != nil {
		t.Fatal(err)
	}
	if err := VenueInvariance(io.Discard, roots, labels); err == nil {
		t.Fatal("lost fact")
	}
}

func TestFrozenStreamReport(t *testing.T) {
	root := t.TempDir()
	s := loop.State{Completed: []string{"study"}, Online: llm.Usage{USD: 2, Seconds: 20}, Offline: llm.Usage{USD: 3}, OfflineWall: 7, AuditCost: llm.Usage{USD: 1}, Round: 1}
	a := review.Artifact{ID: "study", Version: "v0", Elapsed: 9, PriorIDs: []string{"previous"}, Synthesis: &review.Synthesis{Summary: "The control still establishes the narrower claim."}}
	for path, v := range map[string]any{"state.json": s, loop.ReviewPath("", 0, a.ID): a, "evolve/round-1/proposal.json": map[string]bool{}, "evolve/round-1/gate.json": map[string]string{"decision": "deferred"}} {
		if err := store.JSON(filepath.Join(root, path), v); err != nil {
			t.Fatal(err)
		}
	}
	if err := StreamReport(root); err != nil {
		t.Fatal(err)
	}
	var report streamReport
	if err := store.Read(filepath.Join(root, "eval", "stream.json"), &report); err != nil || report.OnlineWall != 9 || report.OfflineWall != 7 || report.Offline.USD != 4 || report.Updates[0].Decision != "deferred" || report.Reviews[0].Verdict.Summary != a.Synthesis.Summary {
		t.Fatal(err, report)
	}
}
