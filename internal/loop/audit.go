package loop

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Mila/Holmes/internal/evolve"
	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/review"
	"github.com/Mila/Holmes/internal/store"
)

type AuditInput struct {
	Events     []review.Friction `json:"corrections"`
	Tests      harness.Pack      `json:"tests"`
	Overturned []string          `json:"overturned_checks,omitempty"`
}

func Audit(ctx context.Context, c Config, path string) error {
	var a AuditInput
	if err := store.Read(path, &a); err != nil {
		return err
	}
	a.Events = evolve.Sanitize(a.Events)
	if len(a.Events) == 0 {
		return errors.New("missing expert correction")
	}
	var s State
	checkpoint := filepath.Join(c.Root, "state.json")
	if err := store.Read(checkpoint, &s); err != nil {
		return err
	}
	if s.Frozen || s.Ungated || s.GraphOnly {
		return errors.New("audit requires a gated stream with harness evolution")
	}
	v, err := harness.Load(c.Root, s.Active)
	if err != nil {
		return err
	}
	for _, id := range a.Overturned {
		stats, ok := s.Ledger[id]
		if !ok {
			return errors.New("unknown expert check")
		}
		stats.FalseAlarms++
		s.Ledger[id] = stats
	}
	if err := s.update(ctx, c, nil, v, "", nil, nil, &a); err != nil {
		return err
	}
	if err := store.JSON(filepath.Join(c.Root, "check_ledger.json"), s.Ledger); err != nil {
		return err
	}
	return store.JSON(checkpoint, s)
}
