package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
)

const validVerdict = `{"summary":"A proposed mechanism","taste":"Its scope exceeds the evidence.","scores":{"soundness":1,"presentation":4,"originality":3,"significance":2,"overall":4,"confidence":5,"recommendation":"Weak Reject"},"rationales":[{"reason":"The premise is unsupported.","cited_ids":["Claim 1"]}]}`

func judgmentWith(verdict string) string {
	return `{"unassessed_claims":[],"basis":"The premise was checked against the proof.","verdict":` + verdict + `}`
}

var validSynthesis = judgmentWith(validVerdict)
var majorSynthesis = judgmentWith(`{"consequences":[{"finding_id":"F1","loses_support":{"reason":"Bound fails","cited_ids":["F1"]},"remains_defensible":{"reason":"Separate evidence","cited_ids":["Claim 1"]}}],` + validVerdict[1:])

func TestUnresolvedConsequenceRepair(t *testing.T) {
	a := Artifact{Claims: ClaimMap{{}}, Findings: []harness.Finding{{ID: "F1", Status: "verified", Impact: "substantive"}, {ID: "F2", Status: "unresolved"}}}
	extra := strings.ReplaceAll(majorSynthesis, "F1", "F2")
	if _, err := a.parseSynthesis(extra); err == nil || !strings.Contains(err.Error(), `remove the extra consequence for "F2"`) {
		t.Fatal(err)
	}
	missing := strings.Replace(majorSynthesis, `["F1"]`, `["Claim 1"]`, 1)
	if _, err := a.parseSynthesis(missing); err == nil || !strings.Contains(err.Error(), `include "F1"`) {
		t.Fatal(err)
	}
	if _, err := a.parseSynthesis(majorSynthesis); err != nil {
		t.Fatal(err)
	}
}

func TestSynthesisSchema(t *testing.T) {
	a := Artifact{Support: []Support{{ID: "S1"}}, Claims: ClaimMap{{}, {}}, Findings: []harness.Finding{{ID: "F1", Status: "verified"}, {ID: "F2", Status: "unresolved"}}, Clarity: []harness.Finding{{ID: "Q1", Status: "clarity"}}, PriorIDs: []string{"prior-id"}}
	grounded := strings.Replace(validSynthesis, `"Claim 1"`, `"Claim 2","F1","F2","Q1","prior-id","S1"`, 1)
	if _, err := a.parseSynthesis(grounded); err != nil {
		t.Fatal(err)
	}
	if _, err := a.parseSynthesis("[2] {note} ```json\n" + grounded + "\n``` [source] {ok}"); err != nil {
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
			if tc.field == "overall" && n >= 1 && n <= 10 {
				input = strings.Replace(input, "Weak Reject", recommendationByScore[n-1], 1)
			}
			_, err := a.parseSynthesis(input)
			if (err == nil) != (n == 1 || n == tc.max) {
				t.Errorf("%s=%d: %v", tc.field, n, err)
			}
		}
	}
	for _, change := range [][2]string{
		{`"Claim 1"`, `"F1","F3"`}, {`"Claim 1"`, `"S2"`}, {`"Claim 1"`, `"Q2"`}, {`"Claim 1"`, `"Claim 3"`},
		{`"Claim 1"`, `"prior-id","unknown"`}, {`"Claim 1"`, ""}, {"Weak Reject", "Perhaps"}, {"Weak Reject", "Reject"},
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
				if (len(req.Tools) > 0) != (len(req.Messages) == 2) || req.Messages[0].Content != synthesisPrompt {
					t.Error("missing manuscript tools")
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
				answer := strings.Replace(validSynthesis, "Claim 1", "prior arXiv:1403.4514v2 L2", 1)
				if n := len(req.Messages); n > 2 {
					for _, id := range []string{"F1", "Q1", "Claim 1", "arXiv:1403.4514v2"} {
						if !strings.Contains(req.Messages[n-1].Content, fmt.Sprintf("%q", id)) {
							t.Errorf("missing bare citation %q in %s", id, req.Messages[n-1].Content)
						}
					}
					if repair && n == 6 {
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
			a := Artifact{Findings: []harness.Finding{{ID: "F1", Status: "verified"}}, Clarity: []harness.Finding{{ID: "Q1", Status: "clarity"}}, PriorIDs: []string{"arXiv:1403.4514v2"}, ID: "paper-id", Title: s.p.Title, VenueRules: []string{"venue rule"}, Claims: ClaimMap{{Statement: "Author Name premise"}}, Dossier: "timeline", Comparisons: []Comparison{{Quote: "prior quote"}}, Verification: []Decision{{Reason: "hidden decision"}}}
			tr, err := s.synthesize(t.Context(), client, &a)
			if len(a.Friction) != 2 || a.Friction[0].Kind != "synthesis_repair" || (err == nil) != repair || (a.Synthesis != nil) != repair || tr.Usage.Calls != 3 || a.Online.Calls != 3 {
				t.Fatal(err, a.Synthesis, tr.Usage, a.Online)
			}
		})
	}
}

func TestAbstractRange(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lines      []string
		sections   []paper.Section
		start, end int
	}{
		{"explicit", []string{"Title", "ABSTRACT", "First result.", "Introduction"}, []paper.Section{{Title: "ABSTRACT", Start: 2, End: 3}, {Title: "Introduction", Start: 4, End: 4}}, 2, 3},
		{"headingless", []string{"Date", "Title", "[redacted]", "## 3 [redacted]", "", "We study a new question", "and characterize the solution.", "", "## 1. Introduction", "Body text."}, []paper.Section{{Title: "3 [redacted]", Start: 4, End: 8}, {Title: "1. Introduction", Start: 9, End: 10}}, 6, 7},
		{"numbered_affiliation", []string{"Title", "1 Department of CS", "", "We prove a sharper bound.", "", "1. Introduction", "Body."}, []paper.Section{{Title: "1 Department of CS", Start: 2, End: 5}, {Title: "1. Introduction", Start: 6, End: 7}}, 4, 4},
		{"unnumbered", []string{"Title", "[redacted]", "We measure the effect.", "Introduction"}, []paper.Section{{Title: "Introduction", Start: 4, End: 4}}, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := session{p: paper.Bundle{Title: "Title", Lines: tc.lines, Sections: tc.sections}}
			start, end := s.p.AbstractRange()
			if start != tc.start || end != tc.end {
				t.Fatalf("got lines %d–%d", start, end)
			}
		})
	}
}

func TestBalancedSynthesis(t *testing.T) {
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		system, data := req.Messages[0].Content, req.Messages[1].Content
		answer := majorSynthesis
		if system == mapPrompt {
			if !strings.Contains(data, "4: We establish") {
				t.Error("missing abstract in claim map")
			}
			answer = strings.Replace(validMap, `{"claims"`, `{"contribution_type":"theory","paper_strengths":["L4: Bound established","L5: Scope restricted"],"claims"`, 1)
		} else {
			var evidence struct {
				Abstract         string
				Conclusion       string
				ContributionType string              `json:"contribution_type"`
				PaperStrengths   []string            `json:"paper_strengths"`
				Summary          verificationSummary `json:"verification_summary"`
			}
			if err := json.Unmarshal([]byte(data), &evidence); err != nil {
				t.Error(err)
				return
			}
			if !strings.HasPrefix(evidence.Abstract, "We establish") || len([]rune(evidence.Abstract)) != 3000 || strings.Contains(data, "private") {
				t.Error("wrong abstract or leaked verification notes")
			}
			if !strings.HasPrefix(evidence.Conclusion, "6. Conclusions\nResult.\nLimitations\n") || len([]rune(evidence.Conclusion)) != 2500 {
				t.Error("missing or unbounded closing sections")
			}
			if evidence.ContributionType != "theory" || len(evidence.PaperStrengths) != 2 || evidence.PaperStrengths[1] != "L5: Scope restricted" {
				t.Error("missing positive context")
			}
			v := evidence.Summary
			if v.Verified != 1 || v.Disproved != 2 || v.Unresolved != 1 || v.Clarity != 1 || len(v.ByClaim) != 1 || v.ByClaim[1]["disproved"] != 2 || v.ByClaim[1]["substantive"] != 1 || len(v.ByClaim[1]) != 2 {
				t.Error("unexpected counts", v)
			}
			for _, term := range []string{"paper_strengths", "contribution_type", "verification_summary", "root cause", "fatal", "localized_fixable", "conceptual departure"} {
				if !strings.Contains(system, term) {
					t.Error("missing calibration", term)
				}
			}
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer)
	})
	p := paper.Bundle{
		Title: "Title",
		Lines: []string{"Title", "private metadata", "", "We establish a bound.", "It holds under restrictions. " + strings.Repeat("α", 3000), "1. Background", "private body",
			"Discussion", "Scope.", "6. Conclusions", "Result.", "Limitations", strings.Repeat("β", 2500)},
		Sections: []paper.Section{
			{Title: "Abstract", Start: 4, End: 5},
			{Title: "1. Background", Start: 6, End: 7},
			{Title: "Discussion", Start: 8, End: 9},
			{Title: "6. Conclusions", Start: 10, End: 11},
			{Title: "Limitations", Start: 12, End: 13},
		},
	}
	s, err := newSession(p, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := Artifact{Title: p.Title, Findings: []harness.Finding{{ID: "F1", Status: "verified", Core: 1, CheckID: "check", Impact: "substantive"}, {Status: "unresolved"}}, Clarity: []harness.Finding{{Status: "clarity"}}, Verification: []Decision{
		{Outcome: "verified", Core: 1}, {Outcome: "verified", Core: 1}, {Outcome: "disproved", Core: 1, Reason: "private decision"}, {Outcome: "disproved", Core: 1},
		{Outcome: "unresolved"}, {Outcome: "clarity"}, {Outcome: "dropped", Core: 1},
	}}
	if _, err := a.mapClaims(t.Context(), client, s.brief()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.synthesize(t.Context(), client, &a); err != nil {
		t.Fatal(err)
	}
	if a.Online.Calls != 2 {
		t.Fatal(a.Online)
	}
}

func TestScoreAnchors(t *testing.T) {
	for _, anchor := range []string{
		"Originality (1–4)", "overturning assumptions", "Presentation (1–4)", "minor omissions",
		"Disproved attacks do not confirm claims", "failed_checks and missing comparisons are not established defects",
		"independent verified integrity defects", "apply Soundness 1–2 and Overall 2–3 even when independent results survive", "Exclude localized_fixable", "demonstrated dependencies",
		"verified fatal finding invalidates a central claim", "all central claims remain plausible", "1 fatal flaw", "3 solid core", "4 rigorous and well-supported",
		"2 narrow", "3 solid sub-area advance", "4 field-shifting insight",
		"1–2 Strong Reject", "3 Reject", "4 Weak Reject", "5 Borderline", "6 Weak Accept", "7 Accept", "8 Strong Accept", "9–10 Strong Accept",
	} {
		if !strings.Contains(synthesisPrompt, anchor) {
			t.Errorf("missing score anchor %q", anchor)
		}
	}
}

func TestTieredSynthesisInput(t *testing.T) {
	s := session{p: paper.Bundle{Lines: []string{"Concluding remarks", "Scope and limitations."}, Sections: []paper.Section{{Title: "Concluding remarks", Start: 1, End: 2}}}}
	long := strings.Repeat("界", 801) + " The local correction restores the proof."
	a := Artifact{Claims: ClaimMap{{Statement: "Claim"}}, Findings: []harness.Finding{
		{ID: "F1", Status: "verified", Severity: "major", Impact: "localized_fixable"},
		{ID: "F2", Status: "verified", Severity: "major", Track: L1, Impact: "fatal", Lines: []int{2}},
		{ID: "F3", Status: "verified", Severity: "minor", Track: L2},
		{ID: "F4", Status: "unresolved", Impact: "fatal"},
		{ID: "F5", Status: "verified", Severity: "minor", Track: L1},
	}, Clarity: []harness.Finding{{ID: "Q1", Category: "math", Claim: "omit this", Evidence: long, Core: 1}}}
	for i := range a.Findings {
		f := &a.Findings[i]
		f.Category, f.Claim, f.Evidence, f.Core = "math", "A quote", long, 1
	}
	in := s.synthesisInput(&a)
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	data := string(raw)
	for _, key := range strings.Fields("title venue venue_rules contribution_type abstract conclusion paper_strengths claims dossier comparisons verification_summary fatal_findings substantive_findings unresolved_concerns localized_fixable_findings clarity_questions") {
		var found bool
		_, data, found = strings.Cut(data, `"`+key+`":`)
		if !found {
			t.Fatalf("missing or out of order: %s", key)
		}
	}
	if !strings.Contains(string(raw), `"line_refs":[2]`) || strings.Contains(string(raw), `"severity"`) || strings.Contains(string(raw), "omit this") || !strings.Contains(in.Conclusion, "Scope and limitations.") {
		t.Fatal("unexpected synthesis fields")
	}
	counts := in.Summary.ByImpact
	if counts["fatal"] != 1 || counts["substantive"] != 1 || counts["localized_fixable"] != 2 {
		t.Fatal(counts)
	}
	for _, tc := range []struct {
		items []synthesisFinding
		id    string
	}{
		{in.Fatal, "F2"}, {in.Substantive, "F3"}, {in.Unresolved, "F4"}, {in.Localized, "F1"}, {in.Clarity, "Q1"},
	} {
		if len(tc.items) == 0 || tc.items[0].ID != tc.id || tc.items[0].Evidence != long {
			t.Errorf("wrong tier or missing evidence for %s", tc.id)
		}
	}
	if strings.Contains(string(raw), `"impact":`) || in.Summary.ByClaim[1]["fatal"] != 1 || in.Summary.ByClaim[1]["localized_fixable"] != 2 {
		t.Error("unverified impact leaked or incorrect per-claim counts")
	}
}

func TestRomanSmallCaps(t *testing.T) {
	s := session{p: paper.Bundle{Lines: []string{"Opening paragraph.", "I. I NTRODUCTION", strings.Repeat("Summary", 400), "V. C ONCLUSION", "Main result"}, Sections: []paper.Section{{Title: "I. I NTRODUCTION", Start: 2, End: 2}, {Title: "2.1 Summary of Contributions", Start: 3, End: 3}, {Title: "V. C ONCLUSION", Start: 4, End: 5}}}}
	in := s.synthesisInput(&Artifact{})
	if in.Abstract != "Opening paragraph." || !strings.Contains(in.Conclusion, "Main result") {
		t.Fatal(in.Abstract, clip(in.Conclusion, 40))
	}
}

func TestByClaimIncludesUnchallengedClaims(t *testing.T) {
	a := Artifact{Claims: ClaimMap{{}, {}}, Verification: []Decision{{Core: 1, Outcome: "disproved"}}}
	got := a.verificationSummary().ByClaim
	if got[1]["disproved"] != 1 || got[2] == nil || len(got[2]) != 0 {
		t.Fatal(got)
	}
}

func TestBlindHeadinglessAbstract(t *testing.T) {
	p := paper.Bundle{Title: "Study", Authors: []string{"Author Name"}, Lines: []string{"Study", "Author Name", "1 Research Institute", "", "We establish a new result.", "It improves the bound.", "", "1. Introduction"}, Sections: []paper.Section{{Title: "1 Research Institute", Start: 3, End: 7}, {Title: "1. Introduction", Start: 8, End: 8}}}
	blind, _ := p.Blind()
	start, end := blind.AbstractRange()
	s := session{p: blind}
	if start != 5 || end != 6 || blind.Lines[2] != "" || len(blind.Sections) != 1 || !strings.Contains(s.brief(), "5: We establish") || !strings.Contains(s.synthesisInput(&Artifact{}).Abstract, "It improves the bound.") {
		t.Fatal(blind.Lines, start, end)
	}
}

func TestManuscriptOnlySynthesis(t *testing.T) {
	var calls int
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Tools    []llm.Call
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		calls++
		if calls == 1 {
			var names []string
			for _, v := range req.Tools {
				names = append(names, v.Function.Name)
			}
			if strings.Join(names, ",") != "read_section,read_lines,search_text" {
				t.Error(names)
			}
			raw, _ := json.Marshal([]llm.Call{toolCall("a", "read_lines", `{"file":"code/private"}`), toolCall("b", "run_python", `{}`), toolCall("c", "read_section", `{"title":"Results"}`)})
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":%s}}]}`, raw)
			return
		}
		if len(req.Tools) != 0 || req.Messages[3].Content != "manuscript only" || req.Messages[4].Content != "tool unavailable" || !strings.Contains(req.Messages[5].Content, "1: result") {
			t.Error("tool restriction failed")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, judgmentWith(`{"unresolved":[{"reason":"new question","cited_ids":["Claim 1"]}],`+validVerdict[1:]))
	})
	s, err := newSession(paper.Bundle{Lines: []string{"result"}, Sections: []paper.Section{{Title: "Results", Start: 1, End: 1}}}, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.budget = &Budget{}
	s.budget.Rounds.Synthesis = 1
	s.files["code/private"] = "hidden"
	a := Artifact{Claims: ClaimMap{{}}}
	if _, err = s.synthesize(t.Context(), client, &a); err != nil || calls != 2 || len(a.Synthesis.Unresolved) != 1 || len(a.Findings) != 0 {
		t.Fatal(err, a.Synthesis)
	}
}

func TestLeadReadingAndDependencies(t *testing.T) {
	s := session{p: paper.Bundle{Title: "Work", Lines: []string{"first", strings.Repeat("x", 100), "last"}, Sections: []paper.Section{{Start: 3, End: 3}}}}
	text, omitted := s.leadText(50)
	if len(text) > 50 || !strings.Contains(text, "1: first") || !strings.Contains(text, "3: last") || len(omitted) != 1 || omitted[0] != (LineRange{2, 2}) {
		t.Fatal(text, omitted)
	}
	for _, c := range []ClaimMap{{{DependsOn: []int{2}}}, {{DependsOn: []int{2}}, {DependsOn: []int{1}}}} {
		if c.dependencies() == nil {
			t.Fatal("accepted invalid dependency", c)
		}
	}
}

func TestCitedJudgmentCorrection(t *testing.T) {
	a := Artifact{Claims: ClaimMap{{}}, Support: []Support{{ID: "S1", Kind: "specialist_check"}}}
	response := `{"basis":"The independent proof has not been checked.","unassessed_claims":[1],"change":{"kind":"judgment_correction","category":"math","reason":"Inspect the independent proof before rejecting the theorem.","cited_ids":["S1"]},"verdict":null}`
	if j, err := a.parseSynthesis(response); err != nil || j.Change == nil {
		t.Fatal(j, err)
	}
	if _, err := a.parseSynthesis(strings.Replace(response, "S1", "S2", 1)); err == nil {
		t.Fatal("accepted nonexistent evidence")
	}
}
