package evolve

import (
	"reflect"
	"testing"

	"github.com/Mila/Holmes/internal/review"
)

func TestSanitize(t *testing.T) {
	leak := "paper-431 by Jane Doe (University of Somewhere), /tmp/table.csv, patient identifier patient_id=X987, 2027-01-01, labels: reject"
	got := Sanitize([]review.Friction{
		{Kind: "expensive_discovery", Category: "data_split", Summary: leak, Steps: 431},
		{Kind: "tool_failure", Category: leak, Summary: leak},
		{Kind: leak, Category: "numeric"},
	})
	want := Summary{"data_split": {"expensive_discovery": 1, "subject_level": 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected information crossed boundary: %v", got)
	}
}
