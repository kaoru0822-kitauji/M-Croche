package review

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Mila/M-Croche/internal/llm"
)

type Budget struct {
	Update struct {
		Cost    float64 `json:"max_cost_usd"`
		Seconds int     `json:"max_wall_time_seconds"`
	} `json:"update"`
	Cost       float64 `json:"max_cost_usd"`
	Seconds    int     `json:"max_wall_time_seconds"`
	Concurrent int     `json:"max_concurrent_calls"`
	Reserve    struct {
		Cost    float64 `json:"cost_usd"`
		Seconds int     `json:"seconds"`
	} `json:"synthesis_reserve"`
	Rounds struct {
		Proof       int `json:"proof"`
		Methodology int `json:"methodology"`
		Verifier    int `json:"verifier"`
		Synthesis   int `json:"synthesis"`
	} `json:"max_tool_rounds"`
}

// Only block mappings with plain decimal scalars and two-space nesting.
func LoadBudget(path string) (*Budget, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var b Budget
	fields := map[string]any{
		"max_cost_usd": &b.Cost, "max_wall_time_seconds": &b.Seconds, "max_concurrent_calls": &b.Concurrent,
		"synthesis_reserve": nil, "synthesis_reserve.cost_usd": &b.Reserve.Cost, "synthesis_reserve.seconds": &b.Reserve.Seconds,
		"max_tool_rounds": nil, "max_tool_rounds.proof": &b.Rounds.Proof, "max_tool_rounds.methodology": &b.Rounds.Methodology,
		"max_tool_rounds.verifier": &b.Rounds.Verifier, "max_tool_rounds.synthesis": &b.Rounds.Synthesis,
	}
	entry := regexp.MustCompile(`^(  )?([a-z_]+):( +([0-9]+(\.[0-9]+)?))?( +#.*)? *$`)
	update := false
	parent := ""
	scan := bufio.NewScanner(f)
	for line := 1; scan.Scan(); line++ {
		raw := scan.Text()
		if t := strings.TrimLeft(raw, " "); t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		m := entry.FindStringSubmatch(raw)
		if m == nil {
			return nil, fmt.Errorf("budget line %d: expected a mapping with a decimal value", line)
		}
		key, value := m[2], m[4]
		if m[1] != "" {
			key = parent + "." + key
		} else {
			parent = ""
		}
		if key == "update" && !update {
			update = true
			fields["update"] = nil
			fields["update.max_cost_usd"] = &b.Update.Cost
			fields["update.max_wall_time_seconds"] = &b.Update.Seconds
		}
		dst, ok := fields[key]
		if !ok {
			return nil, fmt.Errorf("budget line %d: unknown or duplicate key %q", line, key)
		}
		delete(fields, key)
		switch v := dst.(type) {
		case nil:
			if value != "" {
				return nil, fmt.Errorf("budget %s requires a mapping", key)
			}
			parent = key
		case *float64:
			*v, err = strconv.ParseFloat(value, 64)
		case *int:
			var n int64
			n, err = strconv.ParseInt(value, 10, 32)
			*v = int(n)
		}
		if err != nil {
			return nil, fmt.Errorf("budget %s: %w", key, err)
		}
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	for k := range fields {
		return nil, fmt.Errorf("budget missing %s", k)
	}
	if update && (b.Update.Cost <= b.Reserve.Cost || b.Update.Seconds <= b.Reserve.Seconds) {
		return nil, errors.New("update budget must exceed judgment reserve")
	}
	if b.Cost <= b.Reserve.Cost || b.Seconds <= b.Reserve.Seconds || b.Concurrent == 0 || b.Rounds.Proof == 0 || b.Rounds.Methodology == 0 || b.Rounds.Verifier == 0 {
		return nil, errors.New("budget limits must be positive and exceed reserves (synthesis rounds may be zero)")
	}
	return &b, nil
}

var errTime = errors.New("review work deadline reached")

func exhausted(ctx context.Context, err error) bool {
	return errors.Is(err, llm.ErrBudget) || errors.Is(context.Cause(ctx), errTime) && errors.Is(err, context.DeadlineExceeded)
}

type Incomplete struct {
	Check  string `json:"check"`
	Reason string `json:"reason"`
}

func (a *Artifact) incomplete(check string, err error) {
	a.Incomplete = append(a.Incomplete, Incomplete{check, err.Error()})
	a.ConfidenceLimit = "Confidence is limited to completed checks. Unchecked claims remain unassessed."
}

func (b *Budget) contexts(ctx context.Context, start time.Time) (context.Context, context.Context, context.CancelFunc) {
	full, cancel := context.WithDeadline(ctx, start.Add(time.Duration(b.Seconds)*time.Second))
	work, synthesis := llm.WithBudget(full, b.Concurrent, b.Cost, b.Reserve.Cost)
	work, stop := context.WithDeadlineCause(work, start.Add(time.Duration(b.Seconds-b.Reserve.Seconds)*time.Second), errTime)
	return work, synthesis, func() { stop(); cancel() }
}

// UpdateContexts shares one account across proposal, test construction,
// matched replays and repair. Only the judge can draw on the reserve.
func (b *Budget) UpdateContexts(ctx context.Context) (context.Context, context.Context, context.CancelFunc) {
	if b == nil {
		return ctx, ctx, func() {}
	}
	limits := *b
	if b.Update.Cost > 0 {
		limits.Cost, limits.Seconds = b.Update.Cost, b.Update.Seconds
	}
	return limits.contexts(ctx, time.Now())
}
