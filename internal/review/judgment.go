package review

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"

	"github.com/Mila/Holmes/internal/llm"
)

const verifierConcurrency = 12

type judgmentPool struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	jobs      chan func(context.Context) error
	remaining int
	wg        sync.WaitGroup
}

func newJudgmentPool(ctx context.Context) (*judgmentPool, error) {
	limit := verifierConcurrency
	if raw := os.Getenv("HOLMES_VERIFIER_CONCURRENCY"); raw != "" {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 {
			return nil, fmt.Errorf("HOLMES_VERIFIER_CONCURRENCY must be a positive integer")
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	return &judgmentPool{ctx: ctx, cancel: cancel, jobs: make(chan func(context.Context) error), remaining: limit}, nil
}

// A single producer starts at most one worker per submitted job.
func (p *judgmentPool) submit(job func(context.Context) error) {
	if p.remaining > 0 {
		p.remaining--
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for job := range p.jobs {
				if p.ctx.Err() != nil {
					return
				}
				if err := job(p.ctx); err != nil {
					p.cancel(err)
					return
				}
			}
		}()
	}
	select {
	case p.jobs <- job:
	case <-p.ctx.Done():
	}
}

func (p *judgmentPool) wait() error {
	close(p.jobs)
	p.wg.Wait()
	defer p.cancel(nil)
	return context.Cause(p.ctx)
}

// Each job writes only its indexed result. Fold usage in submission order,
// including work completed before another judgment failed.
func judgeAll(ctx context.Context, n int, total *llm.Usage, run func(context.Context, int, *llm.Usage) error) error {
	pool, err := newJudgmentPool(ctx)
	if err != nil {
		return err
	}
	meters := make([]llm.Usage, n)
	for i := range n {
		pool.submit(func(ctx context.Context) error {
			return run(ctx, i, &meters[i])
		})
	}
	err = pool.wait()
	for _, meter := range meters {
		total.Add(meter)
	}
	return err
}
