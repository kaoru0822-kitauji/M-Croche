package review

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/Mila/Holmes/internal/llm"
)

// Each job writes only its indexed result. Fold usage in submission order,
// including work completed before another judgment failed.
func judgeAll(ctx context.Context, n int, total *llm.Usage, run func(context.Context, int, *llm.Usage) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	meters := make([]llm.Usage, n)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, verifierConcurrency) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if err := run(ctx, i, &meters[i]); err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	for _, meter := range meters {
		total.Add(meter)
	}
	return context.Cause(ctx)
}
