package gate

import (
	"fmt"

	"strings"

	"testing"

	v0 "github.com/Mila/M-Croche/checks/v0"
	"github.com/Mila/M-Croche/internal/evolve"
	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"

	"github.com/Mila/M-Croche/internal/paper"
)

func seedVersion(t *testing.T) harness.Version {
	t.Helper()
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	return harness.Version{Name: "v0", Prompts: map[string]string{"reviewer": "review"}, Checks: checks}
}

func TestForensicSuites(t *testing.T) {
	v := seedVersion(t)
	for _, c := range v.Checks {
		t.Run(c.ID, func(t *testing.T) {
			if failures, _ := suite(t.Context(), c, c.Tests); len(failures) > 0 {
				t.Fatal(failures)
			}
			if c.ID == "invalid-probability" {
				out, err := c.Run(t.Context(), harness.Input{Lines: []string{"p = 16 and p = 657.", "Pr(event) = -0.2", "P(event) = 2", "p_val = 4", "Probability = 25%", `p-value = 2.3 \times 10^{-5}`, "p-value = 2.3 × 10^-3", `Probability = 50\%`, "p(x) = 2.5", "P(n) = 4", "p-value = 2.3e-5"}})
				if err != nil || len(out.Findings) != 2 || out.Findings[0].Status != "unresolved" {
					t.Fatal(out, err)
				}
			}
			if c.ID == "refchecker" {
				out, err := c.Run(t.Context(), harness.Input{Lines: []string{"doi.org/10.12", "345/abc", "doi:bad"}})
				if err != nil || len(out.Findings) != 0 {
					t.Fatal(out, err)
				}
			}
			if c.ID == "paperconan" || c.ID == "rngdetect" {
				in := c.Tests.Positive
				in.Lines = []string{"", " ", "Measurements follow."}
				out, err := c.Run(t.Context(), in)
				if err != nil || len(out.Findings) == 0 || out.Findings[0].Lines[0] != 3 || out.Findings[0].Claim != in.Lines[2] {
					t.Fatal(out, err)
				}
			}
			if c.ID == "paperconan" {
				for _, column := range []string{"same", "scaled", "tails"} {
					in := c.Tests.Positive
					var b strings.Builder
					b.WriteString("a,b\n")
					for i := 1; i <= 8; i++ {
						switch column {
						case "same":
							fmt.Fprintf(&b, "%d,%d\n", i*i, i*i)
						case "scaled":
							fmt.Fprintf(&b, "%d,%d\n", i, 3*i)
						case "tails":
							fmt.Fprintf(&b, "%d,%d.%02d81\n", i, i*i, i)
						}
					}
					in.Attachments[0].Text = b.String()
					result, err := c.Run(t.Context(), in)
					want := 1
					if column == "scaled" {
						want = 0
					}
					if err != nil || len(result.Findings) != want {
						t.Fatal(column, result, err)
					}
				}
			}
		})
	}
}

func TestMaintenance(t *testing.T) {
	v := seedVersion(t)
	ledger := map[string]harness.Stats{"rngdetect": {Triggers: 5}}
	c := evolve.Maintenance(v, ledger, nil)
	if c == nil || c.Trigger.MinLines == 0 {
		t.Fatal("did not narrow")
	}
	p := Proposal{Plan: capability, Check: c}
	if r := Verify(t.Context(), v, p, nil, ""); r.Adopted || r.Decision != "deferred" {
		t.Fatal(r)
	}
	v = p.Next(v)
	ledger[c.ID] = harness.Stats{Hits: 2, FalseAlarms: 2}
	retired := evolve.Maintenance(v, ledger, nil)
	if retired == nil || retired.Status != "retired" {
		t.Fatal("did not retire")
	}
	p = Proposal{Plan: capability, Check: retired}
	if r := Verify(t.Context(), v, p, nil, ""); r.Adopted || r.Decision != "deferred" {
		t.Fatal(r)
	}
	v.Checks[0].Tests.Positive = v.Checks[0].Tests.Clean
	if r := Verify(t.Context(), v, p, nil, ""); r.Adopted || r.Contracts != "failed" {
		t.Fatal("remaining check skipped", r)
	}
}

func TestMergePreservesBothSuites(t *testing.T) {
	v := seedVersion(t)
	// Two versions of the same detector can consolidate. An unrelated
	// detector cannot retire one simply by listing it as a merge source.
	first := v.Checks[0]
	second := first
	second.ID = "older"
	v.Checks = []harness.Check{first, second}
	first.Replaces = []string{second.ID}
	p := Proposal{Plan: capability, Check: &first}
	if r := Verify(t.Context(), v, p, nil, ""); r.Adopted || r.Decision != "deferred" || p.Next(v).Checks[1].Status != "retired" {
		t.Fatal(r)
	}
	v.Checks[1].Tests.Positive = v.Checks[1].Tests.Clean
	if r := Verify(t.Context(), v, p, nil, ""); r.Adopted || r.Contracts != "failed" {
		t.Fatal(r)
	}
}

func TestBibliographyGrounding(t *testing.T) {
	v := seedVersion(t)
	for _, c := range v.Checks {
		if c.ID != "refchecker" {
			continue
		}
		title := "A rigorous experiment with controls"
		in := harness.Input{Lines: []string{"References", "Smith. " + title + ". Journal, 2019."}, Bibliography: []paper.Reference{{Line: 2, Title: title, Authors: "Smith", Year: "2019"}}}
		for _, tc := range []struct {
			record graph.Node
			want   int
		}{
			{graph.Node{}, 0},
			{graph.Node{Title: title, Authors: []string{"Smith"}, PubDate: "2019-01-01"}, 0},
			{graph.Node{Title: title, Authors: []string{"SmithJames"}, PubDate: "2019-01-01"}, 0},
			{graph.Node{Title: title, Authors: []string{"Смит"}, PubDate: "2019-01-01"}, 0},
			{graph.Node{Title: title, Authors: []string{"Other"}, PubDate: "2005-01-01"}, 0},
			{graph.Node{Title: title, Authors: []string{"Jones"}, PubDate: "2019-01-01"}, 0},
			{graph.Node{Title: title, PubDate: "2019-01-01", Retracted: true}, 1},
		} {
			if tc.record.Title != "" {
				in.References = []graph.Node{tc.record}
				if tc.want == 1 {
					second := tc.record
					second.Provider = "openalex"
					in.References[0].Provider = "crossref"
					in.References = append(in.References, second)
				}
			}
			out, err := c.Run(t.Context(), in)
			if err != nil || len(out.Findings) != tc.want || tc.want == 1 && out.Findings[0].Severity != "major" {
				t.Fatal(out, err)
			}
		}
		return
	}
	t.Fatal("missing plugin")
}
