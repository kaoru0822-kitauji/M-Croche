package review

import (
	"testing"

	"github.com/Mila/Holmes/internal/harness"
)

func TestPanelDisagreement(t *testing.T) {
	a := Artifact{}
	f := harness.Finding{Category: "math", Claim: "Consistency", Lines: []int{3, 4}, Status: "verified"}
	merge(&a, f)
	f.Lines = []int{4}
	f.Claim = "same claim paraphrased"
	merge(&a, f)
	f.Status = "refuted"
	merge(&a, f)
	if len(a.Findings) != 1 || a.Findings[0].Status != "unresolved" || len(a.Friction) != 1 || a.Friction[0].Kind != "panel_disagreement" {
		t.Fatal(a)
	}
}
