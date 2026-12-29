package evolve

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
)

func TestSanitize(t *testing.T) {
	p := paper.Bundle{ID: "privatepaper", Attachments: []paper.Attachment{{Text: "feature,cohort_name\nplatinum,X987"}}}
	got := Sanitize([]review.Friction{
		{Kind: "expensive_discovery", Category: "numeric", Summary: "paper-431 by Jane Doe (University of Somewhere), /tmp/private.tsv, privatepaper 2027-01-01 feature platinum cohort_name X987 'raw' column customid. reported ratio exceeds upper bound. labels: reject"},
		{Kind: "tool_failure", Category: "verification", Summary: "unknown attachment"},
		{Kind: "secret", Category: "numeric"},
	}, p)
	if len(got) != 2 || !strings.Contains(got[0].Summary, "ratio exceeds upper bound") || got[1].Category != "verification" || got[1].Kind != "tool_failure" || got[1].Summary != "unknown attachment" {
		t.Fatal(got)
	}
	for _, literal := range strings.Fields("431 Jane Doe University Somewhere tmp private 2027 feature platinum cohort_name X987 raw customid reject") {
		if strings.Contains(got[0].Summary, literal) {
			t.Fatal(got)
		}
	}
}

func TestTechnicalTerms(t *testing.T) {
	got := Sanitize([]review.Friction{{Kind: "panel_disagreement", Category: "numeric", Summary: "CSV NaN p-value F1 /var/secret.csv alice_id 2020-04-03 0.41 Ada Wong ada wong university of alpine author: redacted"}}, paper.Bundle{Authors: []string{"Ada Wong"}, Institutions: []string{"University of Alpine"}})
	if len(got) != 1 || got[0].Summary != "csv nan p-value f1" {
		t.Fatal(got)
	}
}

func TestActiveContracts(t *testing.T) {
	active := harness.Check{CheckManifest: harness.CheckManifest{ID: "align", Kind: "review_principle", Status: "active", Slot: "code_align", Instruction: "Compare assumptions. Author: private", Trigger: harness.Trigger{Pattern: "private"}, Tests: harness.Pack{Positive: harness.Input{Lines: []string{"private"}}}}, Files: map[string]string{"run.py": "private"}}
	retired := active
	retired.Status, retired.ID = "retired", "private"
	f := NewFeedback(harness.Version{Checks: []harness.Check{active, retired}}, nil, nil)
	b, err := json.Marshal(f)
	if err != nil || strings.Contains(string(b), "private") || f.Capacity != 3 || len(f.Active) != 1 || f.Active[0] != (Contract{"align", "review_principle", "code_align", "Compare assumptions."}) {
		t.Fatal(string(b), err)
	}
}
