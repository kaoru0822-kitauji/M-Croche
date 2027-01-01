package loop

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/Mila/M-Croche/internal/evolve"
	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

type AuditInput struct {
	Revision   *graph.Edge       `json:"revision,omitempty"`
	Events     []review.Friction `json:"corrections"`
	Tests      harness.Pack      `json:"tests"`
	Overturned []string          `json:"overturned_checks,omitempty"`
}

// QueueAudit can run while a review is in progress. Only the stream
// consumes the inbox and changes the active version at paper boundaries.
func QueueAudit(root, path string) error {
	var a AuditInput
	if err := store.Read(path, &a); err != nil {
		return err
	}
	a.Events = evolve.Sanitize(a.Events)
	if len(a.Events) == 0 && len(a.Overturned) == 0 && a.Revision == nil {
		return errors.New("missing expert correction")
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return store.Write(filepath.Join(root, "audits", fmt.Sprintf("%x.json", sha256.Sum256(raw))), raw)
}

// Audit applies pending corrections to a stopped stream.
func Audit(ctx context.Context, c Config, path string) error {
	var s State
	if err := store.Read(filepath.Join(c.Root, "state.json"), &s); err != nil {
		return err
	}
	if err := QueueAudit(c.Root, path); err != nil {
		return err
	}
	g, err := graph.Open(filepath.Join(c.Root, "graph"))
	if err != nil {
		return err
	}
	return s.drain(ctx, c, g)
}

func (s *State) drain(ctx context.Context, c Config, g *graph.Graph) error {
	files, err := os.ReadDir(filepath.Join(c.Root, "audits"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, file := range files {
		if filepath.Ext(file.Name()) != ".json" || slices.Contains(s.Audits, file.Name()) {
			continue
		}
		var a AuditInput
		if err := store.Read(filepath.Join(c.Root, "audits", file.Name()), &a); err != nil {
			return err
		}
		if err := s.audit(ctx, c, g, a); err != nil {
			return err
		}
		s.Audits = append(s.Audits, file.Name())
		if err := store.JSON(filepath.Join(c.Root, "state.json"), s); err != nil {
			return err
		}
	}
	return nil
}

func (s *State) audit(ctx context.Context, c Config, g *graph.Graph, a AuditInput) error {
	if s.Frozen || s.Ungated || s.HarnessOnly && a.Revision != nil || s.GraphOnly && (a.Revision == nil || len(a.Overturned) > 0) {
		return errors.New("correction incompatible with stream controls")
	}
	v, err := harness.Load(c.Root, s.Active)
	if err != nil {
		return err
	}
	if a.Revision != nil {
		if err := s.update(ctx, c, g, v, s.AsOf, a.Revision, nil, &a); err != nil {
			return err
		}
	}
	for _, id := range a.Overturned {
		stats, ok := s.Ledger[id]
		if !ok {
			return errors.New("unknown expert check")
		}
		stats.FalseAlarms++
		s.Ledger[id] = stats
		edit := evolve.Maintenance(v, map[string]harness.Stats{id: stats}, nil)
		if edit == nil {
			return errors.New("overturned check not eligible for maintenance")
		}
		if err := s.update(ctx, c, nil, v, "", nil, edit, &a); err != nil {
			return err
		}
		if s.Active == v.Name {
			continue
		}
		v, err = harness.Load(c.Root, s.Active)
		if err != nil {
			return err
		}
	}
	if len(a.Events) > 0 && a.Revision == nil {
		if err := s.update(ctx, c, nil, v, "", nil, nil, &a); err != nil {
			return err
		}
	}
	if len(a.Events) > 0 {
		s.Memory = append(s.Memory, evolve.Experience{Events: a.Events})
	}
	return store.JSON(filepath.Join(c.Root, "check_ledger.json"), s.Ledger)
}
