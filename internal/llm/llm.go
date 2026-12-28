package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Mila/Holmes/internal/store"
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
	for _, app := range []string{"holmes", "soft2mcp"} {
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
	return connect(endpoint{Base: os.Getenv("HOLMES_API_BASE"), Model: name}, os.Getenv("HOLMES_API_KEY"))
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
	return &Client{pin: p, key: key, Effort: os.Getenv("HOLMES_REASONING_EFFORT")}, nil
}

var transport = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 64
	t.MaxIdleConnsPerHost = 32
	t.IdleConnTimeout = 90 * time.Second
	return &http.Client{
		Transport:     t,
		Timeout:       6 * time.Minute,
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
	out := make([]any, len(messages))
	for i, m := range messages {
		out[i] = m
		if len(m.Image) > 0 {
			out[i] = map[string]any{"role": m.Role, "content": []any{
				map[string]string{"type": "text", "text": m.Content},
				map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(m.Image)}},
			}}
		}
	}
	return out
}
func (c *Client) Chat(ctx context.Context, messages []Message, tools json.RawMessage, meter *Usage) (Message, error) {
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
	for attempt := 0; ; attempt++ {
		b, err := json.Marshal(body)
		if err != nil {
			return Message{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.pin.Base+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return Message{}, errors.New("invalid endpoint URL")
		}
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("Content-Type", "application/json")
		start := time.Now()
		msg, u, status, err := c.send(req)
		if err == nil {
			u.Seconds = time.Since(start).Seconds()
			meter.Add(u)
			return msg, nil
		}
		if ctx.Err() != nil {
			return Message{}, ctx.Err()
		}
		if (status == 400 || status == 422) && body["response_format"] != nil {
			delete(body, "response_format")
			continue
		}
		var netErr net.Error
		transient := status == 429 || status >= 500 || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.As(err, &netErr) && netErr.Timeout()
		if attempt >= 3 || !transient {
			if status != 0 && status != 200 {
				return Message{}, fmt.Errorf("chat HTTP %d", status)
			}
			return Message{}, fmt.Errorf("chat request or response failed (%T)", err)
		}
		select {
		case <-ctx.Done():
			return Message{}, ctx.Err()
		case <-time.After(time.Second << attempt):
		}
	}
}

func (c *Client) send(req *http.Request) (Message, Usage, int, error) {
	res, err := transport.Do(req)
	if err != nil {
		return Message{}, Usage{}, 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Message{}, Usage{}, res.StatusCode, errors.New("chat request rejected")
	}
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
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&reply); err != nil {
		return Message{}, Usage{}, 200, err
	}
	if len(reply.Choices) == 0 {
		return Message{}, Usage{}, 200, errors.New("no chat choices")
	}
	u := reply.Usage.Usage
	u.Cached = max(u.Cached, reply.Usage.PromptDetails.Cached)
	u.Reasoning = max(u.Reasoning, reply.Usage.CompletionDetails.Reasoning)
	u.Calls = 1
	u.USD = reply.Usage.Cost
	if u.USD == 0 {
		u.USD = (float64(u.Prompt)*c.pin.InputRate + float64(u.Completion)*c.pin.OutputRate) / 1e6
	}
	return reply.Choices[0].Message, u, 200, nil
}

func Decode(content string, dst any) error {
	s := strings.TrimSpace(content)
	// Decode the entire object, including nested braces. Multiple objects
	// and malformed payloads must still fail as a unit.
	start, end := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if start >= 0 && end >= start && !strings.ContainsAny(s[:start], "[]}") && !strings.ContainsAny(s[end+1:], "[]{") {
		s = s[start : end+1]
	}
	return json.Unmarshal([]byte(s), dst)
}

func (c *Client) Model() string { return c.pin.Model }
