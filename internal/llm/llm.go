package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Mila/M-Croche/internal/store"
)

type Usage struct {
	Prompt     int     `json:"prompt_tokens"`
	Completion int     `json:"completion_tokens"`
	Reasoning  int     `json:"reasoning_tokens"`
	Cached     int     `json:"cached_tokens"`
	USD        float64 `json:"estimated_usd"`
	Calls      int     `json:"calls"`
	Seconds    float64 `json:"seconds"`
}

func (u *Usage) Add(v Usage) {
	u.Prompt += v.Prompt
	u.Completion += v.Completion
	u.Reasoning += v.Reasoning
	u.Cached += v.Cached
	u.USD += v.USD
	u.Calls += v.Calls
	u.Seconds += v.Seconds
}

type Call struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}
type Message struct {
	Image     []byte `json:"-"`
	Role      string `json:"role"`
	Content   string `json:"content"`
	Reasoning string `json:"reasoning_content,omitempty"`
	Calls     []Call `json:"tool_calls,omitempty"`
	ToolID    string `json:"tool_call_id,omitempty"`
}

type endpoint struct {
	Vision        *bool   `json:"vision"`
	ContextTokens int     `json:"context_tokens,omitempty"`
	Base          string  `json:"endpoint"`
	Model         string  `json:"model"`
	KeyFile       string  `json:"key_file"`
	KeyEnv        string  `json:"key_env"`
	InputRate     float64 `json:"input_usd_per_million"`
	OutputRate    float64 `json:"output_usd_per_million"`
}
type Client struct {
	Effort string
	pin    endpoint
	key    string
}

func New(name string) (*Client, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	for _, app := range []string{"m-croche", "soft2mcp"} {
		var pins map[string]endpoint
		err = store.Read(filepath.Join(home, ".config", app, "endpoints.json"), &pins)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("invalid %s endpoint configuration", app)
		}
		p, ok := pins[name]
		if !ok {
			continue
		}
		if p.Model == "" {
			p.Model = name
		}
		key := os.Getenv(p.KeyEnv)
		if key == "" && p.KeyFile != "" {
			path := p.KeyFile
			if strings.HasPrefix(path, "~/") {
				path = filepath.Join(home, path[2:])
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return nil, errors.New("cannot read endpoint key file")
			}
			key = string(b)
		}
		return connect(p, key)
	}
	return connect(endpoint{Base: os.Getenv("MCROCHE_API_BASE"), Model: name}, os.Getenv("MCROCHE_API_KEY"))
}

func connect(p endpoint, key string) (*Client, error) {
	key = strings.TrimSpace(key)
	if key == "" || p.Base == "" || p.Model == "" {
		return nil, errors.New("missing model, endpoint or API key")
	}
	p.Base = strings.TrimRight(p.Base, "/")
	if !strings.HasSuffix(p.Base, "/v1") {
		p.Base += "/v1"
	}
	return &Client{pin: p, key: key, Effort: os.Getenv("MCROCHE_REASONING_EFFORT")}, nil
}

var transport = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 64
	t.MaxIdleConnsPerHost = 32
	t.IdleConnTimeout = 90 * time.Second
	return &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}()

func NewReviewer(name, vision string) (*Client, error) {
	if vision != "auto" && vision != "on" && vision != "off" {
		return nil, errors.New("--vision must be auto, on or off")
	}
	c, err := New(name)
	if err != nil {
		return nil, err
	}
	if vision != "auto" {
		enabled := vision == "on"
		c.pin.Vision = &enabled
	}
	return c, nil
}

// Unspecified endpoints allow figure inspection. Text-only deployments can opt out.
func (c *Client) Vision() bool {
	return c.pin.Vision == nil || *c.pin.Vision
}

func ValidEffort(effort string) bool {
	return effort == "low" || effort == "medium" || effort == "high"
}

func (c *Client) maxTokens() int {
	if c.Effort == "high" {
		return 32768
	}
	return 16384
}

// ContextChars derives a conservative character budget from the model's context
// window, reserving headroom for the completion cap and math/code token density.
func (c *Client) ContextChars() int {
	tokens := c.pin.ContextTokens
	if tokens <= 0 {
		tokens = 200000
	}
	usable := max(16384, tokens-c.maxTokens()-8192)
	return usable * 3
}

// Keep image bytes out of durable conversation traces.
func payload(messages []Message) []any {
	out := make([]any, 0, len(messages))
	for i := 0; i < len(messages); i++ {
		m := messages[i]
		if m.Role != "user" || (len(m.Image) == 0 && (i+1 == len(messages) || messages[i+1].Role != "user")) {
			out = append(out, m)
			continue
		}
		var parts []any
		for {
			m = messages[i]
			parts = append(parts, map[string]string{"type": "text", "text": m.Content})
			if len(m.Image) > 0 {
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(m.Image)}})
			}
			if i+1 == len(messages) || messages[i+1].Role != "user" {
				break
			}
			i++
		}
		out = append(out, map[string]any{"role": "user", "content": parts})
	}
	return out
}

var chatLimit = newRateGuard(12)

type rateGuard struct {
	once     sync.Once
	def      int
	sem      chan struct{}
	mu       sync.Mutex
	cooldown time.Time
}

func newRateGuard(def int) *rateGuard { return &rateGuard{def: def} }

func (g *rateGuard) slots() chan struct{} {
	g.once.Do(func() {
		n := g.def
		if raw := os.Getenv("MCROCHE_LLM_CONCURRENCY"); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil && v >= 1 {
				n = v
			}
		}
		g.sem = make(chan struct{}, n)
	})
	return g.sem
}

func (g *rateGuard) acquire(ctx context.Context) error {
	for {
		g.mu.Lock()
		wait := time.Until(g.cooldown)
		g.mu.Unlock()
		if wait <= 0 {
			break
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	select {
	case g.slots() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *rateGuard) release() { <-g.slots() }

func (g *rateGuard) cool(d time.Duration) {
	if d <= 0 {
		return
	}
	until := time.Now().Add(d)
	g.mu.Lock()
	if until.After(g.cooldown) {
		g.cooldown = until
	}
	g.mu.Unlock()
}

func parseRetryAfter(h string, capDur time.Duration) time.Duration {
	if sec, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && sec > 0 {
		return min(time.Duration(sec)*time.Second, capDur)
	}
	return 0
}

func (c *Client) Chat(ctx context.Context, messages []Message, tools json.RawMessage, meter *Usage) (Message, error) {
	return c.chat(ctx, messages, tools, meter, 0)
}

// Inspect leaves room for the enlarged conversation and one final answer.
// The reduced ceiling applies to every attempt, including provider retries.
func (c *Client) Inspect(ctx context.Context, messages []Message, tools json.RawMessage, meter *Usage, toolBytes int, finalTime time.Duration) (Message, error) {
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		if left <= finalTime {
			return Message{}, ErrBudget
		}
		// Leave the configured window or half the remaining time, whichever is greater.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, min(left/2, left-finalTime), ErrBudget)
		defer cancel()
	}
	msg, err := c.chat(ctx, messages, tools, meter, 3*c.maxTokens()+toolBytes)
	if err != nil && context.Cause(ctx) == ErrBudget {
		return Message{}, ErrBudget
	}
	return msg, err
}

func (c *Client) chat(ctx context.Context, messages []Message, tools json.RawMessage, meter *Usage, finalExtra int) (Message, error) {
	body := map[string]any{"model": c.pin.Model, "messages": payload(messages), "max_tokens": c.maxTokens(), "temperature": 0.3, "top_p": 0.95}
	// Optional for OpenAI-compatible reasoning endpoints with costly tool turns.
	if effort := c.Effort; effort != "" {
		body["reasoning_effort"] = effort
	}
	if len(tools) > 0 {
		body["tools"] = tools
	} else {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	b, err := json.Marshal(body)
	if err != nil {
		return Message{}, err
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.pin.Base+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return Message{}, errors.New("invalid endpoint URL")
		}
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("Content-Type", "application/json")
		l, limited := ctx.Value(limitKey{}).(limit)
		estimate := c.estimate(len(b))
		if limited {
			if !c.Priced() {
				return Message{}, errors.New("a budget requires positive input and output prices")
			}
			if finalExtra > 0 {
				l.ceiling -= c.estimate(len(b) + finalExtra)
			}
			if err := l.reserve(ctx, estimate); err != nil {
				return Message{}, err
			}
		}
		if err := chatLimit.acquire(ctx); err != nil {
			if limited {
				l.settle(estimate, 0)
			}
			return Message{}, err
		}
		start := time.Now()
		msg, u, status, retryAfter, err := c.send(req)
		chatLimit.release()
		if limited {
			if status == 200 && u.USD == 0 {
				u.USD, u.Calls = estimate, 1
			}
			l.settle(estimate, u.USD)
		}
		if err == nil || limited && u.Calls > 0 {
			u.Seconds = time.Since(start).Seconds()
			meter.Add(u)
		}
		if err == nil {
			return msg, nil
		}
		if ctx.Err() != nil {
			return Message{}, ctx.Err()
		}
		if (status == 400 || status == 422) && body["response_format"] != nil && strings.Contains(err.Error(), "response_format") {
			log.Printf("JSON mode rejected: %v", err)
			delete(body, "response_format")
			b, err = json.Marshal(body)
			if err != nil {
				return Message{}, err
			}
			continue
		}
		var netErr net.Error
		transient := status == 408 || errors.Is(err, errEmptyChoices) || errors.Is(err, syscall.EPIPE) || status == 429 || status >= 500 || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.As(err, &netErr) && netErr.Timeout()
		// A service outage or rate-limit cooldown affects concurrent reviewers.
		// Back off together within the original request deadline, including any Retry-After.
		cooldown := status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests
		limit := 4
		if cooldown {
			limit = 8
		}
		if attempt >= limit || !transient {
			if status != 0 && status != 200 {
				return Message{}, fmt.Errorf("chat HTTP %d: %w", status, err)
			}
			return Message{}, fmt.Errorf("chat request or response failed: %w", err)
		}
		delay := max(retryAfter, min(time.Minute, time.Second<<attempt)) + rand.N(500*time.Millisecond)
		log.Printf("chat request failed (HTTP %d), retry %d/%d in %s: %v", status, attempt+1, limit, delay.Round(time.Millisecond), err)
		if cooldown {
			chatLimit.cool(delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Message{}, ctx.Err()
		case <-timer.C:
		}
	}
}

var errEmptyChoices = errors.New("no chat choices")

func (c *Client) send(req *http.Request) (Message, Usage, int, time.Duration, error) {
	res, err := transport.Do(req)
	if err != nil {
		return Message{}, Usage{}, 0, 0, err
	}
	defer res.Body.Close()
	var reply struct {
		Choices []struct {
			Message Message `json:"message"`
		} `json:"choices"`
		Usage struct {
			Usage
			Cost          float64 `json:"cost"`
			PromptDetails struct {
				Cached int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CompletionDetails struct {
				Reasoning int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	var rejected error
	var ra time.Duration
	if res.StatusCode != 200 {
		if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable {
			ra = parseRetryAfter(res.Header.Get("Retry-After"), 30*time.Second)
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		rejected = errors.Join(fmt.Errorf("request rejected: %s", strings.TrimSpace(string(data[:min(len(data), 512)]))), err)
		if json.Unmarshal(data, &reply) != nil {
			return Message{}, Usage{}, res.StatusCode, ra, rejected
		}
	} else if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&reply); err != nil {
		return Message{}, Usage{}, 200, 0, err
	}
	u := reply.Usage.Usage
	u.Cached = max(u.Cached, reply.Usage.PromptDetails.Cached)
	u.Reasoning = max(u.Reasoning, reply.Usage.CompletionDetails.Reasoning)
	u.Calls = 1
	u.USD = reply.Usage.Cost
	if u.USD <= 0 {
		u.USD = (float64(u.Prompt)*c.pin.InputRate + float64(u.Completion)*c.pin.OutputRate) / 1e6
	}
	if rejected != nil {
		if u.USD == 0 {
			u = Usage{}
		}
		return Message{}, u, res.StatusCode, ra, rejected
	}
	if len(reply.Choices) == 0 {
		return Message{}, u, 200, 0, errEmptyChoices
	}
	return reply.Choices[0].Message, u, 200, 0, nil
}

var objectStart = regexp.MustCompile(`\{\s*["}]`)

// Object extracts one JSON object without accepting arrays or concatenated answers.
func Object(content string) (string, error) {
	s := strings.TrimSpace(content)
	start := objectStart.FindStringIndex(s)
	if start == nil {
		return "", errors.New("expected a JSON object")
	}
	if strings.HasPrefix(s, "[") && json.Valid([]byte(s)) {
		return "", errors.New("expected an object, got an array")
	}
	s = s[start[0]:]
	dec := json.NewDecoder(strings.NewReader(s))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return "", err
	}
	if objectStart.MatchString(s[dec.InputOffset():]) {
		return "", errors.New("expected a single JSON object")
	}
	return string(raw), nil
}

func Decode(content string, dst any) error {
	raw, err := Object(content)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), dst)
}

func (c *Client) Model() string { return c.pin.Model }
