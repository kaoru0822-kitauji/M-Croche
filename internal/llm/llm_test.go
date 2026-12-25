package llm

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestChat(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("wrong path %s", r.URL.Path)
				}
				if calls.Add(1) == 1 {
					http.Error(w, "private response", status)
					return
				}
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","reasoning_content":"logic","tool_calls":[{"id":"call","type":"function","function":{"name":"read_lines","arguments":"{}"}}]}}],"usage":{"prompt_tokens":8,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":5},"completion_tokens_details":{"reasoning_tokens":2}}}`)
			}))
			defer s.Close()
			c, err := connect(endpoint{Model: "test", Base: s.URL}, "private key")
			if err != nil {
				t.Fatal(err)
			}
			var usage Usage
			m, err := c.Chat(t.Context(), nil, nil, &usage)
			if status == 429 || status >= 500 {
				if err != nil || calls.Load() != 2 || m.Reasoning != "logic" || len(m.Calls) != 1 || usage.Cached != 5 || usage.Reasoning != 2 || usage.Calls != 1 {
					t.Fatalf("%v %+v %+v", err, m, usage)
				}
			} else if err == nil || strings.Contains(err.Error(), "private") || calls.Load() != 1 {
				t.Fatal("permanent failure mishandled")
			}
		})
	}
}
