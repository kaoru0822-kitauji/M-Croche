package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

func TestJudgmentIsolation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Messages) != 2 {
			t.Error("history crossed between judges")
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
	t.Setenv("HOLMES_API_BASE", server.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	members, err := NewPanel("methodology=test@low,proof=test@high", "auto")
	if err != nil || members["Proof"].Effort != "high" || members["Methodology"].Effort != "low" {
		t.Fatal(err)
	}
	if _, err := NewPanel("proof=test,proof=test", "auto"); err == nil {
		t.Fatal("duplicate role")
	}
	c := members["Proof"]
	a := Artifact{ID: "private", Title: "Title", Findings: []harness.Finding{{Claim: "Title", Status: "verified"}}}
	p := paper.Bundle{ID: a.ID, Authors: []string{"Author Name"}, Lines: []string{"Author Name"}}
	decision, err := Rebuttal(t.Context(), c, a, p, "I insist", harness.Version{})
	if err != nil || decision.Decisions[0].Outcome != "retained" || decision.Decisions[0].NewEvidence {
		t.Fatal(decision, err)
	}
	ranks, err := Rank(t.Context(), c, []Artifact{a, {ID: "another"}, {ID: "third"}})
	if err != nil || ranks.Usage.Calls != 6 || ranks.Pairs[0].Consistent || ranks.Order[0].Score != 1 {
		t.Fatal(ranks, err)
	}
}
