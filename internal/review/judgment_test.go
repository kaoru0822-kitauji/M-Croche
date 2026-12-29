package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
)

func TestJudgmentIsolation(t *testing.T) {
	t.Setenv("MCROCHE_VERIFIER_CONCURRENCY", "4")
	var inFlight atomic.Int32
	ready := map[string]chan struct{}{adjudicator: make(chan struct{}), comparePrompt: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Messages) != 2 {
			t.Error("history crossed between judges")
		}
		if gate := ready[req.Messages[0].Content]; gate != nil {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			if n > 4 {
				t.Error("unbounded judgment concurrency")
			}
			if n == 4 {
				select {
				case <-gate:
				default:
					close(gate)
				}
			}
			select {
			case <-gate:
			case <-time.After(3 * time.Second):
				t.Error("expected four parallel jobs")
			}
		}
		input := req.Messages[1].Content
		var answer string
		switch req.Messages[0].Content {
		case neutral:
			answer = `{"evidence":[]}`
		case adjudicator:
			if strings.Contains(input, "insist") || strings.Contains(input, "Author Name") {
				t.Error("identity or tone leaked")
			}
			answer = `{"outcome":"resolved","new_verifiable_evidence":true,"reason":"confidence"}`
		case comparePrompt:
			if strings.Contains(input, "private") || strings.Contains(input, "Title") {
				t.Error("rank leaked metadata")
			}
			answer = `{"winner":"A","reason":"position bias"}`
		default:
			t.Error("unexpected prompt")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer server.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", server.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	members, err := NewPanel("methodology=test@low,proof=test,verifier=test@medium", "auto", "high")
	if err != nil || members["Verifier"].Effort != "medium" || members["Proof"].Effort != "high" || members["Methodology"].Effort != "low" {
		t.Fatal(err)
	}
	if _, err := NewPanel("proof=test,proof=test", "auto", ""); err == nil {
		t.Fatal("duplicate role")
	}
	c := members["Proof"]
	a := Artifact{ID: "private", Title: "Title", Findings: []harness.Finding{{Claim: "Title", Status: "verified"}}}
	for i := range 7 {
		a.Findings = append(a.Findings, harness.Finding{ID: fmt.Sprint(i)})
	}
	p := paper.Bundle{ID: a.ID, Authors: []string{"Author Name"}, Lines: []string{"Author Name"}}
	decision, err := Rebuttal(t.Context(), c, a, p, "I insist", harness.Version{})
	if err != nil || decision.Decisions[0].Outcome != "retained" || decision.Decisions[0].NewEvidence {
		t.Fatal(decision, err)
	}
	if decision.Usage.Calls != 1+len(a.Findings) || len(decision.Decisions) != len(a.Findings) {
		t.Fatal(decision)
	}
	for i, d := range decision.Decisions {
		if d.ID != a.Findings[i].ID {
			t.Fatal(decision)
		}
	}
	ranks, err := Rank(t.Context(), c, []Artifact{a, {ID: "another"}, {ID: "third"}})
	if err != nil || ranks.Usage.Calls != 6 || ranks.Pairs[0].Consistent || ranks.Order[0].Score != 1 || ranks.Pairs[0].B != "another" || ranks.Pairs[1].B != "third" || ranks.Pairs[2].A != "another" {
		t.Fatal(ranks, err)
	}
}

func TestRankBriefContext(t *testing.T) {
	a := Artifact{Title: "Hidden title", ContributionType: "method", PaperStrengths: []string{"Hidden title introduces a new estimator."},
		Findings: []harness.Finding{{Status: "verified", Impact: "substantive", Claim: "verified issue"}, {Status: "unresolved", Claim: "uncertain issue"}}}
	brief := rankBrief(a)
	for _, want := range []string{`"ContributionType":"method"`, `"PaperStrengths":["[submission] introduces a new estimator."]`, "verified issue", `"substantive":[`} {
		if !strings.Contains(brief, want) {
			t.Errorf("missing %q from %s", want, brief)
		}
	}
	if strings.Contains(brief, "uncertain issue") || strings.Contains(brief, a.Title) {
		t.Fatal(brief)
	}
	if legacy := rankBrief(Artifact{}); strings.Contains(legacy, "ContributionType") || strings.Contains(legacy, "PaperStrengths") {
		t.Fatal(legacy)
	}
}

func TestRebuttalIsolatesInvalidRuling(t *testing.T) {
	c := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if !strings.Contains(req.Messages[1].Content, "Effect on accuracy") || !strings.Contains(string(req.Tools), "run_python") {
			t.Error("missing claim or execution")
		}
		if strings.Contains(req.Messages[1].Content, "broken") {
			http.Error(w, "bad ruling", 400)
			return
		}
		answer := `{"outcome":"retained","reason":"no new evidence"}`
		if len(req.Messages) > 2 {
			if !strings.Contains(req.Messages[3].Content, "new_verifiable_evidence") {
				t.Error(req.Messages)
			}
			answer = `{"outcome":"retained","reason":"no new evidence","new_verifiable_evidence":false}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	})
	a := Artifact{Claims: ClaimMap{{Statement: "Effect on accuracy"}}, Findings: []harness.Finding{{ID: "broken", Core: 1}, {ID: "unchecked", Status: "unresolved", EvidenceType: "verification_failure"}, {ID: "ok", Core: 1}}}
	result, err := Rebuttal(t.Context(), c, a, paper.Bundle{}, "", harness.Version{})
	if err != nil || len(result.Decisions) != 2 || result.Decisions[1].ID != "ok" || !strings.Contains(result.Decisions[0].Error, "bad ruling") || result.Decisions[1].Outcome != "retained" || result.Usage.Calls != 2 {
		t.Fatal(result, err)
	}
}
