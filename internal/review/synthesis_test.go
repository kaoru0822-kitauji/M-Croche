package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

const validSynthesis = `{"summary":"A proposed mechanism","taste":"Its scope exceeds the evidence.","scores":{"soundness":1,"presentation":4,"originality":3,"significance":2,"overall":4,"confidence":5,"recommendation":"Weak Reject"},"rationales":[{"reason":"The premise is unsupported.","cited_ids":["Claim 1"]}]}`

func TestSynthesisSchema(t *testing.T) {
	a := Artifact{Claims: ClaimMap{{}, {}}, Findings: []harness.Finding{{ID: "F1", Status: "verified"}, {ID: "F2", Status: "unresolved"}}, Clarity: []harness.Finding{{ID: "Q1", Status: "clarity"}}, PriorIDs: []string{"prior-id"}}
	grounded := strings.Replace(validSynthesis, `"Claim 1"`, `"Claim 2","F1","F2","Q1","prior-id"`, 1)
	if _, err := a.parseSynthesis(grounded); err != nil {
		t.Fatal(err)
	}
	if _, err := a.parseSynthesis("```json\n" + grounded + "\n```"); err != nil {
		t.Fatal("fenced JSON rejected:", err)
	}
	for _, tc := range []struct {
		field      string
		value, max int
	}{
		{"soundness", 1, 4}, {"presentation", 4, 4}, {"originality", 3, 4}, {"significance", 2, 4}, {"overall", 4, 10}, {"confidence", 5, 5},
	} {
		for _, n := range []int{0, 1, tc.max, tc.max + 1} {
			input := strings.Replace(validSynthesis, fmt.Sprintf("%q:%d", tc.field, tc.value), fmt.Sprintf("%q:%d", tc.field, n), 1)
			_, err := a.parseSynthesis(input)
			if (err == nil) != (n == 1 || n == tc.max) {
				t.Errorf("%s=%d: %v", tc.field, n, err)
			}
		}
	}
	for _, change := range [][2]string{
		{`"Claim 1"`, `"F1","F3"`}, {`"Claim 1"`, `"Q2"`}, {`"Claim 1"`, `"Claim 3"`},
		{`"Claim 1"`, `"prior-id","unknown"`}, {`"Claim 1"`, ""}, {"Weak Reject", "Perhaps"},
		{"A proposed mechanism", " "}, {"Its scope exceeds the evidence.", ""}, {"The premise is unsupported.", " "},
		{`"rationales":[{"reason":"The premise is unsupported.","cited_ids":["Claim 1"]}]`, `"rationales":[]`},
		{`"soundness":1,`, ""}, {`"confidence":5`, `"confidence":2.5`}, {`"overall":4`, `"overall":4,"extra":1`},
		{`}]}`, `}]} {}`},
	} {
		if _, err := a.parseSynthesis(strings.Replace(validSynthesis, change[0], change[1], 1)); err == nil {
			t.Errorf("accepted substitution %q", change)
		}
	}
}

func TestSynthesisRepair(t *testing.T) {
	for _, repair := range []bool{true, false} {
		t.Run(fmt.Sprintf("success=%t", repair), func(t *testing.T) {
			client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []llm.Message
					Tools    json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				if len(req.Tools) != 0 || req.Messages[0].Content != synthesisPrompt {
					t.Error("expected tool-free synthesis")
				}
				data := req.Messages[1].Content
				for _, private := range []string{"Author Name", "private line", "hidden decision", "private file", "paper-id"} {
					if strings.Contains(data, private) {
						t.Error("leaked", private)
					}
				}
				for _, want := range []string{"[redacted] result", "[redacted] title", "[redacted] premise", "venue rule", "timeline", "prior quote"} {
					if !strings.Contains(data, want) {
						t.Error("missing", want)
					}
				}
				answer := strings.Replace(validSynthesis, "Claim 1", "F9", 1)
				if len(req.Messages) > 2 {
					if len(req.Messages) != 4 || req.Messages[2].Content != answer || !strings.Contains(req.Messages[3].Content, "F9") {
						t.Error("missing repair context")
					}
					if repair {
						answer = validSynthesis
					}
				}
				fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
			})
			p := paper.Bundle{Authors: []string{"Author Name"}, Title: "Author Name title", Lines: []string{"Author Name result", "private line"}, Sections: []paper.Section{{Title: "Abstract", Start: 1, End: 1}}, Attachments: []paper.Attachment{{Name: "private file"}}}
			s, err := newSession(p, client, nil)
			if err != nil {
				t.Fatal(err)
			}
			a := Artifact{ID: "paper-id", Title: s.p.Title, VenueRules: []string{"venue rule"}, Claims: ClaimMap{{Statement: "Author Name premise"}}, Dossier: "timeline", Comparisons: []Comparison{{Quote: "prior quote"}}, Verification: []Decision{{Reason: "hidden decision"}}}
			tr, err := s.synthesize(t.Context(), client, &a)
			if (err == nil) != repair || (a.Synthesis != nil) != repair || tr.Usage.Calls != 2 || a.Online.Calls != 2 {
				t.Fatal(err, a.Synthesis, tr.Usage, a.Online)
			}
		})
	}
}
