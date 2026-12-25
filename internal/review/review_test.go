package review

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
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
	if len(a.Findings) != 1 || a.Findings[0].Status != "verified" || len(a.Friction) != 1 || a.Friction[0].Kind != "panel_disagreement" {
		t.Fatal(a)
	}
}

func TestMergeDistinctCategories(t *testing.T) {
	var a Artifact
	f := harness.Finding{Category: "math", Claim: "Reported estimate", Lines: []int{2}, Status: "unresolved"}
	merge(&a, f)
	f.Category = "code_align"
	f.Status, f.EvidenceType = "verified", "code_rerun"
	merge(&a, f)
	if len(a.Findings) != 2 || len(a.Friction) != 0 || a.Findings[1].Category != "code_align" {
		t.Fatal(a)
	}
	f.Lines = []int{7}
	f.Status, f.EvidenceType = "unresolved", "quote"
	merge(&a, f)
	f.Category = "math"
	f.Status, f.CheckID = "verified", "numeric-check"
	merge(&a, f)
	if len(a.Findings) != 2 || len(a.Friction) != 2 || a.Findings[0].CheckID != f.CheckID || a.Findings[1].EvidenceType != "code_rerun" || a.Findings[1].Status != "verified" {
		t.Fatal(a)
	}
}

func TestSpecialistToolTurns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		n := len(req.Messages)
		if n == 2 || n == 4 {
			if !strings.Contains(string(req.Tools), "query_graph") || !strings.Contains(string(req.Tools), "search_text") {
				t.Error("missing read-only tools")
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"%d","type":"function","function":{"name":"search_text","arguments":"{\"q\":\"claim\"}"}}]}}]}`, n)
			return
		}
		if n != 6 || len(req.Tools) != 0 {
			t.Error("expected final JSON-only turn")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"{\"findings\":[]}"}}]}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	a, traces, err := Run(t.Context(), client, paper.Bundle{Lines: []string{"Claim"}}, harness.Version{}, nil)
	if err != nil || len(traces) != 3 || len(a.Friction) != 0 {
		t.Fatal(err, a)
	}
	for _, tr := range traces {
		if len(tr.Messages) != 7 || tr.Messages[3].Role != "tool" || tr.Messages[5].Content != "1: Claim\n" {
			t.Error(tr)
		}
	}
}
