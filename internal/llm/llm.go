package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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
	Role      string `json:"role"`
	Content   string `json:"content"`
	Reasoning string `json:"reasoning_content,omitempty"`
	Calls     []Call `json:"tool_calls,omitempty"`
	ToolID    string `json:"tool_call_id,omitempty"`
}

type endpoint struct {
	Base       string  `json:"endpoint"`
	Model      string  `json:"model"`
	KeyFile    string  `json:"key_file"`
	KeyEnv     string  `json:"key_env"`
	InputRate  float64 `json:"input_usd_per_million"`
	OutputRate float64 `json:"output_usd_per_million"`
}
type Client struct {
	pin endpoint
	key string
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
	return &Client{p, key}, nil
}

var transport = &http.Client{Timeout: 4 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (c *Client) Chat(ctx context.Context, messages []Message, tools json.RawMessage, meter *Usage) (Message, error) {
	body := map[string]any{"model": c.pin.Model, "messages": messages, "max_tokens": 4096}
	if len(tools) > 0 {
		body["tools"] = tools
	} else {
		body["response_format"] = map[string]string{"type": "json_object"}
		body["max_tokens"] = 8192
	}
	b, err := json.Marshal(body)
	if err != nil {
		return Message{}, err
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, "POST", c.pin.Base+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return Message{}, errors.New("invalid endpoint URL")
		}
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("Content-Type", "application/json")
		start := time.Now()
		res, err := transport.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return Message{}, ctx.Err()
			}
			var e *url.Error
			if errors.As(err, &e) {
				return Message{}, fmt.Errorf("chat transport failed (%T, timeout=%t)", e.Err, e.Timeout())
			}
			return Message{}, fmt.Errorf("chat transport failed (%T)", err)
		}
		status := res.StatusCode
		if status == 200 {
			defer res.Body.Close()
			var reply struct {
				Choices []struct {
					Message Message `json:"message"`
				} `json:"choices"`
				Usage struct {
					Usage
					PromptDetails struct {
						Cached int `json:"cached_tokens"`
					} `json:"prompt_tokens_details"`
					CompletionDetails struct {
						Reasoning int `json:"reasoning_tokens"`
					} `json:"completion_tokens_details"`
				} `json:"usage"`
			}
			if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&reply); err != nil || len(reply.Choices) == 0 {
				return Message{}, errors.New("invalid chat response")
			}
			u := reply.Usage.Usage
			u.Cached = max(u.Cached, reply.Usage.PromptDetails.Cached)
			u.Reasoning = max(u.Reasoning, reply.Usage.CompletionDetails.Reasoning)
			u.Calls = 1
			u.Seconds = time.Since(start).Seconds()
			if c.pin.InputRate != 0 || c.pin.OutputRate != 0 {
				u.USD = (float64(u.Prompt)*c.pin.InputRate + float64(u.Completion)*c.pin.OutputRate) / 1e6
			}
			meter.Add(u)
			return reply.Choices[0].Message, nil
		}
		res.Body.Close()
		if attempt == 3 || (status != 429 && status < 500) {
			return Message{}, fmt.Errorf("chat HTTP %d", status)
		}
		select {
		case <-ctx.Done():
			return Message{}, ctx.Err()
		case <-time.After(time.Second << attempt):
		}
	}
}

func Decode(content string, dst any) error {
	s := strings.TrimSpace(content)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "```json"), "```")
	return json.Unmarshal([]byte(s), dst)
}
