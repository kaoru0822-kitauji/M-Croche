package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestChat(t *testing.T) {
	t.Setenv("MCROCHE_REASONING_EFFORT", "low")
	for _, status := range []int{401, 403, 404, 408, 200, 429, 503, 400, 0} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("wrong path %s", r.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body["temperature"] != 0.3 || body["top_p"] != 0.95 || body["max_tokens"] != float64(16384) {
					t.Error("incorrect sampling parameters")
				}
				if calls.Add(1) == 1 {
					if status == 0 {
						return
					} // empty response (EOF)
					if status == 200 {
						fmt.Fprint(w, `{"choices":[]}`)
						return
					}
					http.Error(w, "unsupported response_format "+strings.Repeat("x", 512)+"tail", status)
					return
				}
				if status == 400 && body["response_format"] != nil {
					t.Error("did not drop unsupported JSON mode")
				}
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","reasoning_content":"logic","tool_calls":[{"id":"call","type":"function","function":{"name":"read_lines","arguments":"{}"}}]}}],"usage":{"cost":0.0042,"prompt_tokens":8,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":5},"completion_tokens_details":{"reasoning_tokens":2}}}`)
			}))
			defer s.Close()
			c, err := connect(endpoint{Model: "test", Base: s.URL, InputRate: 5}, "private key")
			if err != nil {
				t.Fatal(err)
			}
			var usage Usage
			m, err := c.Chat(t.Context(), nil, nil, &usage)
			if status == 408 || status == 200 || status == 429 || status >= 500 || status == 0 || status == 400 {
				if err != nil || calls.Load() != 2 || m.Reasoning != "logic" || len(m.Calls) != 1 || usage.Cached != 5 || usage.Reasoning != 2 || usage.Calls != 1 || usage.USD != 0.0042 {
					t.Fatalf("%v %+v %+v", err, m, usage)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unsupported") || strings.Contains(err.Error(), "tail") || calls.Load() != 1 {
				t.Fatal("permanent failure mishandled")
			}
		})
	}
}

func TestImagePayload(t *testing.T) {
	msg := Message{Role: "user", Content: "figure", Image: []byte("png")}
	b, err := json.Marshal(payload([]Message{msg, msg, {Role: "user", Content: "finish"}}))
	if err != nil || !strings.Contains(string(b), `"image_url":{"url":"data:image/png;base64,cG5n"}`) || strings.Count(string(b), `"role":"user"`) != 1 || strings.Count(string(b), `"text":"figure"`) != 2 || !strings.Contains(string(b), "finish") {
		t.Fatal(err, string(b))
	}
	trace, _ := json.Marshal(msg)
	if strings.Contains(string(trace), "cG5n") {
		t.Fatal("image bytes persisted in trace")
	}
}

func TestReviewerVisionPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TEST_VISION_KEY", "test")
	dir := filepath.Join(home, ".config", "m-croche")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "endpoints.json"), []byte(`{
 "other":{"endpoint":"https://example.invalid","key_env":"TEST_VISION_KEY"},
 "disabled":{"endpoint":"https://example.invalid","key_env":"TEST_VISION_KEY","vision":false},
 "enabled":{"endpoint":"https://example.invalid","key_env":"TEST_VISION_KEY","vision":true}
 }`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mode string
		want       bool
	}{
		{"other", "auto", true}, {"disabled", "auto", false}, {"enabled", "auto", true}, {"enabled", "off", false}, {"disabled", "on", true},
	} {
		c, err := NewReviewer(tc.name, tc.mode)
		if err != nil || c.Vision() != tc.want {
			t.Fatal(tc, err)
		}
	}
}

func TestDecodeSingleObject(t *testing.T) {
	for _, s := range []string{"```\n{\"n\":3}\n```", "```json\n{\"n\":3}\n```", "[1] {math} Result: {\"n\":3,\"text\":\"}\"} done."} {
		var v struct{ N int }
		if err := Decode(s, &v); err != nil || v.N != 3 {
			t.Fatal(s, err)
		}
	}
	for _, s := range []string{"broken", "result: {bad}", "{\"a\":{}", "{} {}", "[{}]", "{\"a\":1,}"} {
		if err := Decode(s, &struct{}{}); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestKeepAlivePool(t *testing.T) {
	pool := transport.Transport.(*http.Transport)
	if pool.DisableKeepAlives || pool.MaxIdleConns != 64 || pool.MaxIdleConnsPerHost != 32 || pool.IdleConnTimeout != 90*time.Second {
		t.Fatal("unexpected chat connection pool settings")
	}
}

func TestRateGuard(t *testing.T) {
	g := newRateGuard(2)
	if err := g.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := g.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.release()
	g.release()
	g.cool(40 * time.Millisecond)
	start := time.Now()
	if err := g.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.release()
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("cooldown did not pace acquire")
	}
	if d := parseRetryAfter("3", 30*time.Second); d != 3*time.Second {
		t.Fatal("retry-after", d)
	}
	if d := parseRetryAfter("999", 30*time.Second); d != 30*time.Second {
		t.Fatal("retry-after cap", d)
	}
}

type chatTransport func(*http.Request) (*http.Response, error)

func (f chatTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRetryDeadline(t *testing.T) {
	previous := transport
	defer func() { transport = previous }()
	var deadline time.Time
	transport = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
		end, ok := req.Context().Deadline()
		if !ok || time.Until(end) > 6*time.Minute {
			t.Fatal("unbounded chat")
		}
		if deadline.IsZero() {
			deadline = end
			return nil, syscall.EPIPE
		}
		if end != deadline {
			t.Error("retry extended deadline")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"}}]}`))}, nil
	})}
	c, err := connect(endpoint{Base: "https://example.invalid", Model: "test"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if m, err := c.Chat(t.Context(), nil, nil, &Usage{}); err != nil || m.Content != "ok" {
		t.Fatal(m, err)
	}
}

func TestServiceUnavailableRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, status, delay, err := new(Client).send(req)
	if err == nil || status != http.StatusServiceUnavailable || delay != 12*time.Second {
		t.Fatal(status, delay, err)
	}
}

func TestBudgetDebitsRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":"unsupported response_format","usage":{"cost":0.10}}`)
	}))
	defer srv.Close()
	c, err := connect(endpoint{Model: "test", Base: srv.URL, InputRate: 2, OutputRate: 10}, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, _ := WithBudget(t.Context(), 1, 0.4, 0.2)
	var u Usage
	if _, err := c.Chat(ctx, nil, nil, &u); err != ErrBudget || u.USD != 0.1 || calls.Load() != 1 {
		t.Fatal(err, u, calls.Load())
	}
}

func TestInspectReservesExpandedFinalCall(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"cost":0.10}}`)
	}))
	defer srv.Close()
	c, err := connect(endpoint{Model: "test", Base: srv.URL, InputRate: 2, OutputRate: 10}, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, synthesis := WithBudget(ctx, 1, 0.40, 0.20)
	var u Usage
	// Two short calls fit, but a large tool result would crowd out the verdict.
	if _, err := c.Inspect(synthesis, nil, nil, &u, 120000, 0); err != ErrBudget {
		t.Fatal(err)
	}
	if _, err := c.Inspect(synthesis, nil, nil, &u, 100, time.Minute); err != ErrBudget {
		t.Fatal(err)
	}
	if _, err := c.Inspect(synthesis, nil, nil, &u, 100, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(synthesis, nil, nil, &u); err != nil || calls.Load() != 2 {
		t.Fatal(err, calls.Load())
	}
}

func TestUpdateSpendingIncludesNestedReplays(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"cost":0.10}}`)
	}))
	defer srv.Close()
	c, err := connect(endpoint{Model: "test", Base: srv.URL, InputRate: 2, OutputRate: 10}, "test")
	if err != nil {
		t.Fatal(err)
	}
	work, judge := WithBudget(t.Context(), 2, 0.64, 0.2)
	var u Usage
	ask := func(ctx context.Context, want error) {
		t.Helper()
		if _, err := c.Chat(ctx, nil, nil, &u); err != want {
			t.Fatal(err, want, calls.Load())
		}
	}
	ask(work, nil)
	for range 2 {
		_, synthesis := WithBudget(work, 1, 3, 1)
		ask(synthesis, nil)
	}
	_, repair := WithBudget(work, 1, 3, 1)
	ask(repair, ErrBudget)
	ask(judge, nil)
	ask(work, ErrBudget)
	if calls.Load() != 4 {
		t.Fatal(u)
	}
}
