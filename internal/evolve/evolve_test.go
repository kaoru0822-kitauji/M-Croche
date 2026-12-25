package evolve

import (
	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/review"
	"strings"
	"testing"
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
