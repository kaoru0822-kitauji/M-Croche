package gate

import (
	"os"
	"testing"

	v0 "github.com/Mila/Holmes/checks/v0"
	"github.com/Mila/Holmes/internal/harness"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "_check" {
		if err := harness.Plugin(os.Args[2], os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestThreeAxes(t *testing.T) {
	v := harness.Version{Name: "v0", Checks: []harness.Check{v0.Seed}}
	check := harness.Check{Rule: harness.Rule{ID: "separation", Category: "data_split", Trigger: harness.Trigger{Pattern: "unseen", Suffix: ".csv"}, Key: "entity", Group: "part", Left: "train", Right: "test"}, Timeout: 3,
		Tests: harness.Pack{
			Positive: harness.Case{Line: "unseen people", CSV: "entity,part\nx,train\nx,test"},
			Hard:     harness.Case{Line: "unseen people", CSV: "entity,part\nx,train\ny,test"},
			Clean:    harness.Case{Line: "known people", CSV: "entity,part\nx,train\nx,test"},
		}}
	run := func(c harness.Check) Result { return Verify(t.Context(), v, Proposal{Check: &c}, nil, "") }
	if r := run(v0.Seed); r.Adopted || r.Identity != "unchanged" || r.Targeted != "passed" || r.Regression != "passed" {
		t.Fatal(r)
	}
	if r := run(check); !r.Adopted || r.Candidate != "v1" {
		t.Fatal(r)
	}
	for _, pattern := range []string{"never", "people"} {
		bad := check
		bad.Trigger.Pattern = pattern
		if r := run(bad); r.Adopted || r.Targeted != "failed" || r.Regression != "passed" {
			t.Fatal(r)
		}
	}
	invalid := check
	invalid.Category = "subject_level"
	if r := run(invalid); r.Targeted != "failed" || r.Adopted {
		t.Fatal(r)
	}
	eager := check
	eager.Key = ""
	eager.Group = ""
	eager.Left = ""
	eager.Right = ""
	if r := run(eager); r.Adopted || r.Targeted != "failed" {
		t.Fatal(r)
	}
	check.ID = v0.Seed.ID
	if r := run(check); r.Adopted || r.Targeted != "passed" || r.Regression != "regressed" {
		t.Fatal(r)
	}
}
