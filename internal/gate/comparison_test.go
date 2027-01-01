package gate

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/review"
)

func TestIndependentAdoption(t *testing.T) {
	v := seedVersion(t)
	// Only the role model gets the intervention. Both anonymous outputs must
	// reach adjudication, including the same measured effect on the control.
	pair := Contrasts()[1]
	pair.Transfer.Expected = "Incorrect: doubling processors isolates the method."
	ch := harness.Check{CheckManifest: harness.CheckManifest{ID: "hardware", Kind: "review_principle", Status: "active", Slot: "methodology_design", TargetRoles: []string{"methodology"}, Instruction: "Separate resource changes from method effects.", Trigger: harness.Trigger{ClaimTypes: []string{"efficiency_claim"}}, Tests: harness.Pack{Positive: pair.Transfer.Input, Hard: pair.Exception.Input, Clean: harness.Input{Lines: []string{"No timing claim."}}}}}
	ch.Tests.Positive.Lines = []string{"Throughput comparison changes memory."}
	ch.Tests.Hard.Lines = []string{"Memory matched."}
	for _, mode := range []string{"gain", "reversed", "tie", "uncertain", "wrong role", "skipped", "shared", "mandatory", "both meet", "only parent", "only candidate", "unknown contract", "loss", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			comparison, proofs := 0, 0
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
				case strings.HasPrefix(sys, "You are the Lead"):
					answer = `{"central_question":"Faster?","contributions":["algorithm"],"claims":[{"depends_on":[],"independent_support":[],"focused_question":"Are resources fixed?","statement":"half the runtime","claim_type":"efficiency_claim","priority_targets":["timing"],"load_bearing_premises":["matched hardware"]}],"plan":[{"role":"methodology","claim_id":1,"check":"compare resources","stop_when":"hardware established"}]}`
					if mode == "skipped" {
						answer = strings.Replace(answer, `"role":"methodology","claim_id":1`, `"role":"proof"`, 1)
					}
				case strings.HasPrefix(sys, "Proof reviewer"):
					proofs++
					check := "proof unchecked"
					if mode == "both meet" || (mode == "loss" || mode == "only parent") && proofs%2 == 1 || (mode == "skipped" || mode == "only candidate") && proofs%2 == 0 {
						check = "identified the sole proof error"
					}
					answer = fmt.Sprintf(`{"findings":[],"support":[],"coverage":[{"status":"completed","check":%q}]}`, check)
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
					answer = `{"unassessed_claims":[1],"basis":"timing","verdict":{"summary":"Measured time halved","taste":"Limited workload","scores":{"soundness":3,"presentation":3,"originality":3,"significance":2,"overall":6,"confidence":3,"recommendation":"Weak Accept"},"rationales":[{"reason":"Timing comparison","cited_ids":["Claim 1"]}]}}`
				case sys == assess:
					var data struct {
						A, B     []paperResult
						Required bool
						Cases    struct{ Role string }
						Goal     string
					}
					if err := json.Unmarshal([]byte(body), &data); err != nil {
						t.Error(err)
						return
					}
					comparison++
					if strings.Contains(body, pair.Transfer.Expected) || strings.Contains(body, "trusted fake answer") {
						t.Error("generated answer leaked to judge")
					}
					if mode == "skipped" {
						t.Error("unrelated review received credit")
					}
					changed := "b"
					var proof [2]bool
					for i, arm := range [][]paperResult{data.A, data.B} {
						if len(arm) != 2 || arm[0].Verdict == nil || arm[1].Verdict == nil || !slices.Equal(arm[0].Unassessed, []int{1}) {
							t.Error("missing judgments")
							return
						}
						raw, _ := json.Marshal(arm)
						proof[i] = strings.Contains(string(raw), "identified the sole proof error")
						if strings.Contains(string(raw), "confounded") {
							if !strings.Contains(string(raw), "matched workload") {
								t.Error("lost exception")
							}
							if i == 0 {
								changed = "a"
							}
						}
					}
					if comparison == 1 && (!strings.Contains(body, "confounded") || strings.Contains(body, pair.Exception.Expected)) {
						t.Error("missing comparison or leaked constructor solution")
					}
					j := Judgment{Benefit: known(true), Regression: known(false), Reasoning: "Catches confound, credits control. Warranted verdict unchanged."}
					if data.Required {
						if !strings.Contains(sys, "meets_contract") || strings.Contains(data.Goal, "benefit") {
							t.Error("conflicting contract instruction", data.Goal)
						}
						j.MeetsContract = known(true)
					}
					switch mode {
					case "mixed":
						j.Regression = known(true)
						j.Reasoning = "Correct attribution but lost a verified control."
					case "tie":
						j.Benefit = known(false)
					case "uncertain":
						j.Benefit = nil
					}
					other := Judgment{Benefit: known(false), Regression: known(true), Reasoning: "Misses the confound."}
					both := map[string]Judgment{"a": other, "b": other}
					both[changed] = j
					if data.Cases.Role == "proof" {
						if data.Required != (mode != "loss" && mode != "shared") {
							t.Error("wrong obligation")
						}
						for i, side := range []string{"a", "b"} {
							x := Judgment{Benefit: known(proof[i] && !proof[1-i]), Regression: known(!proof[i] && proof[1-i]), Reasoning: "Check whether the defect is confined to the extension."}
							if data.Required && mode != "unknown contract" {
								x.MeetsContract = known(proof[i])
							}
							both[side] = x
						}
					}
					raw, _ := json.Marshal(both)
					answer = string(raw)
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
			round := 0
			if mode == "reversed" {
				round = 1
			}
			if mode == "skipped" {
				p.Plan.Purpose = Efficiency
			}
			switch mode {
			case "shared", "loss", "mandatory", "both meet", "only candidate", "only parent", "unknown contract":
				history := Contrasts()[0]
				history.Required = mode != "shared" && mode != "loss"
				history.Transfer.Expected = "trusted fake answer"
				p.Panel = append(p.Panel, history)
			}
			cache := Parents{}
			result, err := Compare(t.Context(), t.Context(), v, p, nil, "", client, round, false, cache)
			want := "rejected"
			switch mode {
			case "gain", "reversed", "shared", "both meet", "only candidate":
				want = "adopted"
			case "uncertain", "skipped", "unknown contract":
				want = "deferred"
			}
			if len(p.Panel) > 1 && p.Panel[1].Required {
				contract := "passed"
				switch mode {
				case "mandatory", "only parent":
					contract = "failed"
				case "unknown contract":
					contract = "inconclusive"
				}
				if result.Contracts != contract || result.Benefit == nil || !*result.Benefit {
					t.Fatal(result.Contracts, result.Benefit)
				}
			}
			if mode == "gain" {
				if !result.Adopted || len(result.Trials[0].Comparison) == 0 {
					t.Fatal("missing adopted comparison")
				}
				repair := ch
				repair.Instruction += " Recheck hardware."
				p.Check = &repair
				repaired, err := Compare(t.Context(), t.Context(), v, p, nil, "", client, round, false, cache)
				if err != nil || repaired.Saved.Calls != result.Trials[0].Before.Calls || repaired.Saved.Calls == 0 || repaired.Offline.Calls+repaired.Saved.Calls != result.Offline.Calls {
					t.Fatal(repaired, err)
				}
				prior := p.Panel[0]
				prior.Required = true
				p.Panel[0].Exception.Input.Lines = append(slices.Clone(prior.Exception.Input.Lines), "The same timing was independently reproduced.")
				p.Panel.Include(prior)
				later, err := Compare(t.Context(), t.Context(), v, p, nil, "", client, round, false, nil)
				if err != nil || !later.Adopted || len(later.Trials) != 2 {
					t.Fatal(err, later.Decision)
				}
			}
			if err != nil || result.Decision != want || mode == "wrong role" && len(result.Trials) > 0 || mode == "uncertain" && (len(result.Trials) != 2 || result.Saved.Calls != 0) || mode == "mixed" && (!*result.Regression || !*result.Benefit) || mode == "loss" && result.Trials[1].Case != 1 || mode == "skipped" && result.Benefit != nil {
				t.Fatal(result, err)
			}
		})
	}
}

func TestRequiredComparisonBudget(t *testing.T) {
	pair := Contrasts()[1]
	pair.Required = true
	ch := harness.Check{CheckManifest: harness.CheckManifest{ID: "control", Kind: "review_principle", Status: "active", Slot: "methodology_design", TargetRoles: []string{"methodology"}, Instruction: "Check matched hardware.", Trigger: harness.Trigger{ClaimTypes: []string{"efficiency_claim"}}, Tests: harness.Pack{Positive: pair.Transfer.Input, Hard: pair.Exception.Input, Clean: harness.Input{Lines: []string{"No latency claim."}}}}}
	p := Proposal{Plan: capability, Check: &ch, Panel: Bank{pair}}
	b := review.Budget{Cost: 1, Seconds: 1, Concurrent: 1}
	p.Plan.Review.Budget = &b
	c := &llm.Client{}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	r, err := Compare(ctx, ctx, seedVersion(t), p, nil, "", c, 0, false, nil)
	if err != nil || r.Decision != "deferred" || r.Contracts != "inconclusive" || !strings.Contains(r.Reasoning, "attribution") {
		t.Fatal(err, r.Decision, r.Reasoning)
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
	edit := &harness.Check{CheckManifest: harness.CheckManifest{TargetRoles: []string{"rebuttal"}}}
	used := map[string]bool{}
	for n := 1; n <= 20; n++ {
		panel, err := bank.Sample(edit, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(panel) != 2 || panel[0].Role != "rebuttal" {
			t.Fatal(panel)
		}
		for _, x := range panel {
			x.LastUsed = n
			bank.Retain(x)
			used[x.Role] = true
		}
		next := cases[1]
		next.Transfer.Input.Lines = []string{fmt.Sprint(n)}
		next.LastUsed = n
		bank.Retain(next)
	}
	if !used["proof"] || !used["methodology"] || !slices.ContainsFunc(bank, func(x Test) bool { return x.Role == "proof" }) || len(bank) > harness.AnchorCount+1 {
		t.Fatal(used, len(bank))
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
		got, err := runCase(t.Context(), c, harness.Version{}, review.Options{}, x, pair, "response", review.Artifact{})
		if err != nil || len(got.Response) != 1 || got.Response[0].Outcome != want || got.Response[0].NewEvidence != corrected {
			t.Fatal(got, err)
		}
	}
}

func TestMatchedLiterature(t *testing.T) {
	test := Contrasts()[1]
	test.Role = "literature"
	test.Date = "2024-02-01"
	test.Sources = []graph.Node{{ID: "eligible", Text: "earlier latency study", PubDate: "2024-01-01"}, {ID: "later", Text: "future latency study", PubDate: "2024-02-01"}}
	test.Transfer.Title = "Latency"
	test.Exception.Title = "Latency"
	seen := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		sys, body := q.Messages[0].Content, q.Messages[1].Content
		if strings.Contains(body, "future latency study") {
			t.Error("cutoff leak")
		}
		var answer string
		switch {
		case strings.HasPrefix(sys, "You are the Lead"):
			answer = `{"central_question":"Earlier work?","contributions":["algorithm"],"claims":[{"depends_on":[],"independent_support":[],"focused_question":"Is it new?","statement":"latency reduction","claim_type":"efficiency_claim","priority_targets":["latency"],"load_bearing_premises":["comparable setting"]}],"plan":[{"role":"literature","claim_id":1,"check":"compare resources","stop_when":"hardware established"}]}`
		case strings.Contains(sys, "baseline scout"):
			if !strings.Contains(body, "earlier latency study") {
				t.Error("missing comparison or leaked constructor solution")
			}
			seen++
			answer = `{"timeline":"prior latency study","baseline_audit":"hardware","characterization":"related","comparisons":[]}`
		case strings.HasPrefix(sys, "Literature reviewer"):
			answer = `{"findings":[],"support":[],"coverage":[{"status":"completed","check":"checked prior"}]}`
		case strings.HasPrefix(sys, "You are the L3"):
			answer = `{"basis":"Insufficient evidence","unassessed_claims":[1],"verdict":null}`
		case sys == assess:
			answer = `{"a":{"benefit":false,"regression":false,"reasoning":"same prior"},"b":{"benefit":false,"regression":false,"reasoning":"same prior"}}`
		default:
			t.Errorf("unexpected role %.42s", sys)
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
	ch := harness.Check{CheckManifest: harness.CheckManifest{ID: "lit", Kind: "review_principle", Status: "active", Slot: "prior_work_baseline", TargetRoles: []string{"literature"}, Instruction: "Verify earlier methods.", Trigger: harness.Trigger{ClaimTypes: []string{"efficiency_claim"}}, Tests: harness.Pack{Positive: test.Transfer.Input, Hard: test.Exception.Input, Clean: harness.Input{Lines: []string{"No claim."}}}}}
	r, err := Evaluate(t.Context(), harness.Version{Name: "v0"}, Proposal{Check: &ch, Plan: capability, Panel: []Test{test}}, nil, "", c, 0, false)
	if err != nil || seen != 4 || r.Decision != "rejected" || len(r.Trials) != 1 || len(r.Trials[0].Applied) != 2 {
		t.Fatal(err, seen, r)
	}
}

func TestBankRecordsOnlyLostCase(t *testing.T) {
	cases := Contrasts()
	cases[0].Capability = cases[1].Capability
	var bank Bank
	bank.Record(Proposal{Panel: cases}, Result{Trials: []Trial{{Case: 0, Judgment: Judgment{Benefit: known(false), Regression: known(false)}}, {Case: 1, Judgment: Judgment{Regression: known(true)}}}}, 3)
	if len(bank) != 2 || bank[0].Serious || !bank[1].Serious {
		t.Fatal(bank)
	}
}
func TestGraphGainRequiresSelectedSource(t *testing.T) {
	nodes := []graph.Node{{ID: "a", PubDate: "2020-01-01", Title: "A", Text: "latency control"}, {ID: "b", PubDate: "2019-01-01", Title: "B", Text: "latency baseline"}}
	g, err := graph.Fixture(nodes)
	if err != nil {
		t.Fatal(err)
	}
	e := graph.Edge{ID: "ab", From: "a", To: "b", FromClaim: "control", ToClaim: "baseline", Relation: "extends", Scope: "fixed hardware", FromQuote: "latency control", Quote: "latency baseline", SourceDate: nodes[1].PubDate}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		if !strings.Contains(q.Messages[1].Content, "latency baseline") || !strings.Contains(q.Messages[1].Content, "latency control") {
			t.Error("missing sources")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, `{"a":{"benefit":false,"regression":false,"reasoning":"unlinked"},"b":{"benefit":true,"regression":false,"reasoning":"connects the control to the baseline"}}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MCROCHE_API_BASE", srv.URL)
	t.Setenv("MCROCHE_API_KEY", "test")
	c, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	p := Proposal{Edge: &e, Plan: Protocol{Purpose: Revision, Trials: 1, Loss: "none"}}
	for _, probe := range []*review.Artifact{nil, {Title: "Latency"}} {
		p.Probe = probe
		r, err := Evaluate(t.Context(), harness.Version{Name: "v0"}, p, g, "2021-01-01", c, 0, false)
		if err != nil || r.Adopted != (probe == nil) {
			t.Fatal(err, r)
		}
		if probe != nil {
			selected := r.Trials[0].Selected
			if len(selected[0]) != 2 || len(selected[1]) != 2 {
				t.Fatal(selected)
			}
		}
	}
}
