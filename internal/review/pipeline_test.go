package review

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mila/Holmes/internal/graph"
	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

func reviewClient(t *testing.T, handler http.HandlerFunc) *llm.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOLMES_API_BASE", srv.URL)
	t.Setenv("HOLMES_API_KEY", "test")
	client, err := llm.New("test")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

const validMap = `{"claims":[{"statement":"Claim","claim_type":"other","priority_targets":["results"],"load_bearing_premises":["premise"]}]}`

func TestStreamingPanelOrder(t *testing.T) {
	started := make(chan struct{})
	var checked atomic.Int32
	lines := []string{"First claim", "Second claim", "Third claim", "Fourth claim"}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Effort   string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		system := req.Messages[0].Content
		answer := validMap
		if system == mapPrompt {
			if req.Effort != "medium" {
				t.Error("claim map effort", req.Effort)
			}
		} else {
			if req.Effort != "high" {
				t.Error("panel effort", req.Effort)
			}
			if strings.HasPrefix(system, challenge) || strings.HasPrefix(system, critic) {
				_, tail, _ := strings.Cut(req.Messages[1].Content, "\nCandidate ")
				var f harness.Finding
				if err := json.NewDecoder(strings.NewReader(tail)).Decode(&f); err != nil {
					t.Error(err)
					return
				}
				if checked.Add(1) == 1 {
					if f.Claim != lines[2] {
						t.Error("first verifier did not receive first completed specialist")
					}
					close(started)
				}
				outcome := "unresolved"
				if f.Claim == lines[1] || f.Claim == lines[3] {
					outcome = "clarity"
				}
				answer = fmt.Sprintf(`{"outcome":%q,"reason":%q}`, outcome, f.Claim)
			} else {
				i := 0
				for j, role := range specialists {
					if strings.HasPrefix(system, role.name+" reviewer") {
						i = j
					}
				}
				if i != 2 {
					select {
					case <-started:
					case <-r.Context().Done():
						return
					case <-time.After(3 * time.Second):
						t.Error("verification waited for all specialists")
					}
				}
				item := fmt.Sprintf(`{"category":%q,"claim":%q,"line_refs":[%d],"severity":"major","evidence_type":"quote","status":"verified","evidence":"gap"}`, []string{"citation", "math", "code_align", "methodology"}[i], lines[i], i+1)
				if i == 1 {
					item += `,{"category":"code_align","claim":"Third claim","line_refs":[3],"severity":"major","evidence_type":"quote","status":"verified","evidence":"gap"}`
				}
				answer = `{"findings":[` + item + `]}`
			}
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"prompt_tokens":1}}`, answer)
	})
	client.Effort = "high"
	a, traces, err := Run(t.Context(), client, paper.Bundle{Lines: lines}, harness.Version{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if checked.Load() != 4 || len(traces) != 9 || a.Online.Calls != 9 || a.Online.Prompt != 9 || len(a.Verification) != 4 {
		t.Fatal(checked.Load(), len(traces), a.Online, a.Verification)
	}
	for i, line := range lines {
		if traces[i+1].Specialist != specialists[i].name || !strings.Contains(traces[i+5].Messages[1].Content, `"claim":"`+line+`"`) || a.Verification[i].Claim != line {
			t.Fatal("submission order", i, a.Verification)
		}
	}
	if len(a.Friction) != 2 || len(a.Findings) != 2 || len(a.Clarity) != 2 {
		t.Fatal(a)
	}
	for i := range 2 {
		if a.Friction[i].Summary != lines[i*2] || a.Findings[i].Claim != lines[i*2] || a.Clarity[i].Claim != lines[i*2+1] {
			t.Fatal(a)
		}
	}
	pinned, err := NewPanel("claimmap=mapper@high", "auto", "low")
	if err != nil || pinned.member("ClaimMap", client).Effort != "high" || pinned.member("ClaimMap", client).Model() != "mapper" {
		t.Fatal(pinned, err)
	}
}

type providerTransport func(*http.Request) (*http.Response, error)

func (f providerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConcurrentGroundAndMap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	g, err := graph.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := paper.Bundle{Date: "2024-01-01", Lines: []string{"Claim"}}
	for i := range 6 {
		p.References = append(p.References, paper.Reference{Title: fmt.Sprintf("Reference %d", i)})
	}
	var entered atomic.Int32
	ready := make(chan struct{})
	mapping := make(chan struct{})
	old := http.DefaultClient
	defer func() { http.DefaultClient = old }()
	http.DefaultClient = &http.Client{Transport: providerTransport(func(r *http.Request) (*http.Response, error) {
		body := "{}"
		if title := r.URL.Query().Get("query.bibliographic"); title != "" {
			if entered.Add(1) == 6 {
				close(ready)
			}
			select {
			case <-mapping:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			body = fmt.Sprintf(`{"message":{"items":[{"DOI":"source","title":[%q],"published":{"date-parts":[[2023]]}}]}}`, title)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		answer := `{"findings":[]}`
		if req.Messages[0].Content == mapPrompt {
			select {
			case <-ready:
				close(mapping)
			case <-ctx.Done():
				return
			}
			answer = validMap
		} else if !strings.Contains(req.Messages[1].Content, "Reference 5 source") {
			t.Error("specialist ran before grounding joined")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	})
	a, _, err := Run(ctx, client, p, harness.Version{}, g, nil)
	if err != nil || a.Grounding.Matches["crossref"] != 6 {
		t.Fatal(err, a.Grounding)
	}
}
