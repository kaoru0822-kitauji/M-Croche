package llm

import (
	"context"
	"errors"
	"sync"
)

var ErrBudget = errors.New("review budget exhausted")

func (c *Client) Priced() bool {
	return c.pin.InputRate > 0 && c.pin.OutputRate > 0
}

func (c *Client) estimate(bytes int) float64 {
	return (float64(bytes)/3*c.pin.InputRate + float64(c.maxTokens())*c.pin.OutputRate) / 1e6
}

// InputBytes bounds the next prompt using the same prices and completion
// reservation as dispatch. The actual encoded request is charged at dispatch.
func (c *Client) InputBytes(ctx context.Context) int {
	size := c.ContextChars()
	if l, ok := ctx.Value(limitKey{}).(limit); ok && c.Priced() {
		size = min(size, int((l.ceiling-c.estimate(0))*3e6/c.pin.InputRate))
	}
	return size
}

type allowance struct {
	outer          limit
	mu             sync.Mutex
	slots          chan struct{}
	spent, pending float64
	active         int
	changed        chan struct{}
}

type limit struct {
	*allowance
	ceiling float64
}

type limitKey struct{}

// WithBudget returns the working and synthesis contexts for one paper.
// Both debit the same account, but only synthesis can use the reserve.
func WithBudget(ctx context.Context, concurrent int, cost, reserve float64) (context.Context, context.Context) {
	outer, _ := ctx.Value(limitKey{}).(limit)
	a := &allowance{outer: outer, slots: make(chan struct{}, min(concurrent, cap(chatLimit.slots()))), changed: make(chan struct{})}
	return context.WithValue(ctx, limitKey{}, limit{a, cost - reserve}), context.WithValue(ctx, limitKey{}, limit{a, cost})
}

func (l limit) reserve(ctx context.Context, estimate float64) error {
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		l.mu.Lock()
		if l.spent+l.pending+estimate <= l.ceiling {
			l.pending += estimate
			l.active++
			l.mu.Unlock()
			if l.outer.allowance != nil {
				if err := l.outer.reserve(ctx, estimate); err != nil {
					l.release(estimate, 0)
					return err
				}
			}
			return nil
		}
		// Wait for outstanding estimates to settle before skipping a check.
		wait := l.changed
		possible := l.active > 0 && l.spent+estimate <= l.ceiling
		l.mu.Unlock()
		if !possible {
			<-l.slots
			return ErrBudget
		}
		select {
		case <-wait:
		case <-ctx.Done():
			<-l.slots
			return ctx.Err()
		}
	}
}

func (l limit) settle(estimate, actual float64) {
	if l.outer.allowance != nil {
		l.outer.settle(estimate, actual)
	}
	l.release(estimate, actual)
}

func (l limit) release(estimate, actual float64) {
	l.mu.Lock()
	l.spent += actual
	l.pending -= estimate
	l.active--
	if l.active == 0 {
		l.pending = 0
	}
	<-l.slots
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
}
