package gate

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/review"
)

func TestIndependentAdoption(t *testing.T) {
	v := seedVersion(t)
	// Only the role model gets the intervention. Both anonymous outputs must
	// reach adjudication, including the same measured effect on the control.
	pair := Contrasts()[1]
	ch := harness.Check{CheckManifest: harness.CheckManifest{ID: "hardware", Kind: "review_principle", Status: "active", Slot: "methodology_design", TargetRoles: []string{"methodology"}, Instruction: "Separate resource changes from method effects.", Timeout: 5, Trigger: harness.Trigger{ClaimTypes: []string{"efficiency_claim"}}, Tests: harness.Pack{Positive: pair.Transfer.Input, Hard: pair.Exception.Input, Clean: harness.Input{Lines: []string{"No timing claim."}}}}}
	ch.Tests.Positive.Lines = []string{"Throughput comparison changes memory."}
	ch.Tests.Hard.Lines = []string{"Memory matched."}
	for _, mode := range []string{"gain", "tie", "uncertain", "wrong role"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var q struct {
					Model    string
					Messages []llm.Message
					Tools    json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
					t.Error(err)
					return
				}
				sys, body := q.Messages[0].Content, q.Messages[1].Content
				var answer string
				switch {
				case strings.HasPrefix(sys, "You evaluate"):
					answer = `{"flags":[false,false,false,false,false,false,false,false,true,false,false,false]}`
				case strings.HasPrefix(sys, "You are the Lead"):
					answer = `{"central_question":"Faster?","contributions":["algorithm"],"claims":[{"depends_on":[],"independent_support":[],"focused_question":"Are resources fixed?","statement":"half the runtime","claim_type":"efficiency_claim","priority_targets":["timing"],"load_bearing_premises":["matched hardware"]}],"plan":[{"role":"methodology","claim_id":1,"check":"compare resources","stop_when":"hardware established"}]}`
				case strings.HasPrefix(sys, "Methodology reviewer"):
					if q.Model != "specialist" || len(q.Tools) == 0 || strings.Contains(body, pair.Transfer.Expected) {
						t.Error("wrong model, tools or disclosed answer")
					}
					check := "time halved"
					if strings.Contains(sys, ch.Instruction) {
						if strings.Contains(body, "two identical processors") {
							check += ", method attribution confounded"
						} else {
							check += ", method credited for matched workload"
						}
					}
					answer = fmt.Sprintf(`{"findings":[],"support":[],"coverage":[{"status":"completed","check":%q}]}`, check)
				case strings.HasPrefix(sys, "You are the L3 Reviewer"):
					answer = `{"unassessed_claims":[],"basis":"timing","verdict":{"summary":"Measured time halved","taste":"Limited workload","scores":{"soundness":3,"presentation":3,"originality":3,"significance":2,"overall":6,"confidence":3,"recommendation":"Weak Accept"},"rationales":[{"reason":"Timing comparison","cited_ids":["Claim 1"]}]}}`
				case sys == assess:
					var data struct{ A, B []paperResult }
					if err := json.Unmarshal([]byte(body), &data); err != nil {
						t.Error(err)
						return
					}
					better := "b_better"
					for i, arm := range [][]paperResult{data.A, data.B} {
						if len(arm) != 2 || arm[0].Verdict == nil || arm[1].Verdict == nil {
							t.Error("missing judgments")
							return
						}
						raw, _ := json.Marshal(arm)
						if strings.Contains(string(raw), "confounded") {
							if !strings.Contains(string(raw), "matched workload") {
								t.Error("lost exception")
							}
							if i == 0 {
								better = "a_better"
							}
						}
					}
					if !strings.Contains(body, "confounded") || !strings.Contains(body, pair.Exception.Expected) {
						t.Error("missing comparison")
					}
					if mode == "tie" {
						better = "both_sound"
					} else if mode == "uncertain" {
						better = mode
					}
					answer = fmt.Sprintf(`{"assessment":%q,"reason":"Both report the timing. Compare credit under matched resources."}`, better)
				default:
					t.Errorf("unexpected role %.35s", sys)
				}
				fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
			}))
			defer server.Close()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("MCROCHE_API_BASE", server.URL)
			t.Setenv("MCROCHE_API_KEY", "test")
			client, err := llm.New("test")
			if err != nil {
				t.Fatal(err)
			}
			specialist, err := llm.New("specialist")
			if err != nil {
				t.Fatal(err)
			}
			test := pair
			if mode == "wrong role" {
				test.Role = "proof"
			}
			p := Proposal{Plan: capability, Panel: []Test{test}, Check: &ch, Models: review.Panel{"Methodology": specialist}}
			result, err := Evaluate(t.Context(), v, p, nil, "", client, 0, false)
			if err != nil || result.Adopted != (mode == "gain") || mode == "wrong role" && len(result.Trials) > 0 || mode == "uncertain" && (len(result.Trials) != 2 || result.Decision != "deferred") || mode == "gain" && (len(result.Trials) != 4 || result.Trials[2].Stage != "full") {
				t.Fatal(result, err)
			}
		})
	}
}

func TestBankRetention(t *testing.T) {
	cases := Contrasts()
	cases[0].Capability = cases[1].Capability
	var bank Bank
	for _, test := range cases {
		bank.Retain(test)
	}
	cases[2].Serious = true
	bank.Retain(cases[2])
	first, second := bank.Sample(0), bank.Sample(1)
	if len(bank) != 3 || len(first) != 2 || len(second) != 2 || first[0].Role != "rebuttal" || second[0].Role != "rebuttal" || first[1].Role == second[1].Role {
		t.Fatal(first, second)
	}
}

func TestRebuttalContrast(t *testing.T) {
	pair := Contrasts()[2]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		var answer string
		switch {
		case strings.HasPrefix(q.Messages[0].Content, "Extract substantive"):
			answer = `{"evidence":[]}`
			if q.Messages[1].Content == pair.Exception.Response {
				answer = fmt.Sprintf(`{"evidence":[%q]}`, pair.Exception.Response)
			}
		case len(q.Messages) == 2 && strings.Contains(q.Messages[1].Content, pair.Exception.Response):
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"check","type":"function","function":{"name":"read_lines","arguments":"{\"start\":1,\"end\":1}"}}]}}]}`)
			return
		default:
			if len(q.Messages) > 2 && !strings.Contains(q.Messages[len(q.Messages)-1].Content, "Test IDs C,D") {
				t.Error("did not inspect revised split")
			}
			answer = `{"outcome":"resolved","new_verifiable_evidence":true,"reason":"Training and evaluation IDs are disjoint."}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	for _, corrected := range []bool{false, true} {
		x, want := pair.Transfer, "retained"
		if corrected {
			x, want = pair.Exception, "resolved"
		}
		got, _, err := runCase(t.Context(), c, harness.Version{}, review.Options{}, x, pair.Role, "response", review.Artifact{})
		if err != nil || len(got.Response) != 1 || got.Response[0].Outcome != want || got.Response[0].NewEvidence != corrected {
			t.Fatal(got, err)
		}
	}
}
