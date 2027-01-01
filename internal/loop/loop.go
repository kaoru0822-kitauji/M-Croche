package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	v0 "github.com/Mila/M-Croche/checks/v0"
	"github.com/Mila/M-Croche/internal/evolve"
	"github.com/Mila/M-Croche/internal/gate"
	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

type State struct {
	review.Settings
	AsOf                string                   `json:"as_of"`
	Audits              []string                 `json:"processed_audits,omitempty"`
	OfflineWall         float64                  `json:"offline_wall_sec"`
	GraphOnly           bool                     `json:"graph_only"`
	HarnessOnly         bool                     `json:"harness_only"`
	FromVersion         string                   `json:"from_version,omitempty"`
	SeedDigest          string                   `json:"seed_digest,omitempty"`
	RejectedMaintenance map[string]bool          `json:"rejected_maintenance,omitempty"`
	Ungated             bool                     `json:"ungated"`
	AuditCost           llm.Usage                `json:"audit_cost"`
	Frozen              bool                     `json:"frozen"`
	Active              string                   `json:"active_version"`
	Block               int                      `json:"block_size"`
	Completed           []string                 `json:"completed_papers"`
	Contracts           []int                    `json:"contract_rounds,omitempty"`
	Bank                gate.Bank                `json:"test_bank,omitempty"`
	Memory              evolve.Memory            `json:"experience_memory,omitempty"`
	Pending             []review.Friction        `json:"pending_friction"`
	Versions            []string                 `json:"versions"`
	Ledger              map[string]harness.Stats `json:"check_ledger"`
	Online              llm.Usage                `json:"total_online_cost"`
	Offline             llm.Usage                `json:"total_offline_cost"`
	Round               int                      `json:"round"`
}

type Config struct {
	Review                 review.Options
	Stream                 bool
	Offline                bool
	GraphOnly, HarnessOnly bool
	FromVersion            string
	Ungated                bool
	Root                   string
	Block                  int
	Reviewer, Evolver      *llm.Client
}

func ReadPapers(dir string) ([]paper.Bundle, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var papers []paper.Bundle
	ids := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		p, err := paper.Load(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		if ids[p.ID] {
			return nil, errors.New("duplicate paper id")
		}
		ids[p.ID] = true
		papers = append(papers, p)
	}
	if len(papers) == 0 {
		return nil, errors.New("empty stream")
	}
	slices.SortFunc(papers, func(a, b paper.Bundle) int {
		if a.Date == b.Date {
			return strings.Compare(a.ID, b.ID)
		}
		return strings.Compare(a.Date, b.Date)
	})
	return papers, nil
}

func ReviewPath(root string, index int, id string) string {
	return filepath.Join(root, "reviews", fmt.Sprintf("%03d-%s", index+1, id), "review.json")
}

func checkSettings(saved, requested review.Settings) error {
	var changed []string
	if !reflect.DeepEqual(saved.Budget, requested.Budget) {
		changed = append(changed, "--budget")
	}
	if saved.FieldGraph != requested.FieldGraph {
		changed = append(changed, "--l3-field-graph")
	}
	if len(changed) > 0 {
		return fmt.Errorf("review settings changed (%s), use a separate --out directory", strings.Join(changed, ", "))
	}
	return nil
}

func freeze(ctx context.Context, c Config, p paper.Bundle, v harness.Version, g *graph.Graph, path string) (review.Artifact, error) {
	var a review.Artifact
	err := store.Read(path, &a)
	if err == nil {
		if a.ID != p.ID || a.Version != v.Name {
			return a, errors.New("frozen review mismatch")
		}
		if !c.Stream && a.SynthesisError == review.ErrWithheld.Error() {
			return a, review.ErrWithheld
		}
		return a, checkSettings(a.Settings, c.Review.Settings)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return a, err
	}
	a, trace, err := review.Run(ctx, c.Reviewer, p, v, g, c.Review)
	// An explicit abstention is an outcome in a chronological experiment.
	// Preserve its basis and null verdict. Never retry for a score.
	if c.Stream && errors.Is(err, review.ErrWithheld) {
		return a, writeReview(path, a, trace)
	}
	if err != nil {
		if a.SynthesisError == "" {
			return a, err
		}
		// Errors are never replayable stream outcomes.
		path = filepath.Join(filepath.Dir(path), "partial", "review.json")
	}
	return a, errors.Join(err, writeReview(path, a, trace))
}

func writeReview(path string, a review.Artifact, trace []review.Trace) error {
	var b bytes.Buffer
	for _, m := range trace {
		if err := json.NewEncoder(&b).Encode(m); err != nil {
			return err
		}
	}
	if err := store.Write(filepath.Join(filepath.Dir(path), "trace.jsonl"), b.Bytes()); err != nil {
		return err
	}
	return store.JSON(path, a)
}

func Run(ctx context.Context, c Config, papers []paper.Bundle) error {
	if c.Block < 1 {
		return errors.New("block size must be positive")
	}
	frozen := c.Evolver == nil && !c.GraphOnly
	if c.GraphOnly && c.HarnessOnly || frozen && (c.HarnessOnly || c.Ungated) {
		return errors.New("incompatible stream controls")
	}
	var seed harness.Version
	var digest string
	if c.FromVersion != "" {
		dir, err := filepath.Abs(c.FromVersion)
		if err != nil {
			return err
		}
		c.FromVersion = dir
		seed, err = harness.LoadDir(dir)
		if err != nil {
			return fmt.Errorf("load --from-version: %w", err)
		}
		digest = seed.Digest()
		seed.Name, seed.Parent = "v0", ""
	}
	path := filepath.Join(c.Root, "state.json")
	var s State
	if err := store.Read(path, &s); errors.Is(err, os.ErrNotExist) {
		if c.FromVersion == "" {
			checks, err := v0.Checks()
			if err != nil {
				return err
			}
			seed = harness.Version{Name: "v0", Checks: checks, Prompts: map[string]string{"reviewer": review.Prompt, "evolver": evolve.Prompt, "script": evolve.ScriptPrompt}}
		}
		s = State{
			Settings:  c.Review.Settings,
			GraphOnly: c.GraphOnly, HarnessOnly: c.HarnessOnly, FromVersion: c.FromVersion, SeedDigest: digest,
			Ungated: c.Ungated, Frozen: frozen, Block: c.Block, Active: "v0",
			Versions: []string{"v0"}, Ledger: map[string]harness.Stats{},
		}
		for _, check := range seed.Checks {
			s.Ledger[check.ID] = harness.Stats{}
		}
		if err := seed.Publish(c.Root, s.Ledger); err != nil {
			return err
		}
		if err := store.JSON(path, s); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := checkSettings(s.Settings, c.Review.Settings); err != nil {
		return err
	}
	if s.GraphOnly != c.GraphOnly || s.HarnessOnly != c.HarnessOnly || s.FromVersion != c.FromVersion || s.SeedDigest != digest ||
		s.Ungated != c.Ungated || s.Frozen != frozen || s.Block != c.Block || len(s.Completed) > len(papers) {
		return errors.New("incompatible stream checkpoint")
	}
	g, err := graph.Open(filepath.Join(c.Root, "graph"))
	if err != nil {
		return err
	}
	g.Offline = c.Offline
	evolveHarness := !s.Frozen && !s.GraphOnly
	evolveGraph := !s.Frozen && !s.HarnessOnly
	for i, p := range papers {
		if i < len(s.Completed) {
			if s.Completed[i] != p.ID {
				return errors.New("stream prefix changed")
			}
			// A checkpoint after 4a may still have a full block awaiting 4b.
			if i == len(s.Completed)-1 && s.ready() {
				if err := s.flush(ctx, c, g, p.Date); err != nil {
					return err
				}
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := os.Stat(ReviewPath(c.Root, i, p.ID)); errors.Is(err, os.ErrNotExist) {
			if err := s.drain(ctx, c, g); err != nil {
				return err
			}
		}
		v, err := harness.Load(c.Root, s.Active)
		if err != nil {
			return err
		}
		a, err := freeze(ctx, c, p, v, g, ReviewPath(c.Root, i, p.ID))
		if err != nil {
			return fmt.Errorf("review %s: %w", p.ID, err)
		}
		var edges []graph.Edge
		if evolveGraph && len(p.Lines) > 0 {
			blind, _ := p.Blind()
			start := time.Now()
			edges, err = evolve.Remember(ctx, c.Reviewer, g, blind, a, &s.Offline)
			s.OfflineWall += time.Since(start).Seconds()
			if err != nil {
				return errors.Join(fmt.Errorf("graph extraction %s: %w", p.ID, err), store.JSON(path, s))
			}
		}
		s.Online.Add(a.Online)
		for id, delta := range a.Stats {
			stats := s.Ledger[id]
			stats.Skipped += delta.Skipped
			stats.Triggers += delta.Triggers
			stats.Hits += delta.Hits
			stats.Errors += delta.Errors
			stats.Seconds += delta.Seconds
			s.Ledger[id] = stats
		}
		s.Completed = append(s.Completed, p.ID)
		s.AsOf = p.Date
		if err := store.JSON(filepath.Join(c.Root, "check_ledger.json"), s.Ledger); err != nil {
			return err
		}
		if evolveHarness {
			lessons := evolve.Lessons(a, p)
			s.Memory.Retain(lessons...)
			for _, event := range lessons {
				if (event.Kind == "capability_gap" || event.Kind == "judgment_correction") && !slices.Contains(s.Pending, event) {
					s.Pending = append(s.Pending, event)
				}
			}
		}
		if evolveGraph && a.Edge != nil {
			edges = append(edges, *a.Edge)
		}
		for i := range edges {
			if err := s.update(ctx, c, g, v, p.Date, &edges[i], nil, nil); err != nil {
				return err
			}
		}
		if evolveHarness && len(s.Completed)%s.Block == 0 {
			if len(edges) > 0 {
				if err := store.JSON(path, s); err != nil {
					return err
				}
			}
			if err := s.flush(ctx, c, g, p.Date); err != nil {
				return err
			}
		} else if err := store.JSON(path, s); err != nil {
			return err
		}
	}
	return s.drain(ctx, c, g)
}

func (s *State) ready() bool {
	return !s.GraphOnly && !s.Frozen && len(s.Completed)%s.Block == 0 && len(s.Pending) > 0
}

func (s *State) flush(ctx context.Context, c Config, g *graph.Graph, date string) error {
	v, err := harness.Load(c.Root, s.Active)
	if err != nil {
		return err
	}
	if edit := evolve.Maintenance(v, s.Ledger, s.RejectedMaintenance); edit != nil {
		if err := s.update(ctx, c, g, v, date, nil, edit, nil); err != nil {
			return err
		}
		// Remember the exact rejected candidate alongside the round checkpoint.
		if s.Active == v.Name {
			if s.RejectedMaintenance == nil {
				s.RejectedMaintenance = map[string]bool{}
			}
			s.RejectedMaintenance[v.Next(*edit).Digest()] = true
		}
		if err := store.JSON(filepath.Join(c.Root, "state.json"), s); err != nil {
			return err
		}
		if s.Active != v.Name {
			v, err = harness.Load(c.Root, s.Active)
			if err != nil {
				return err
			}
		}
	}
	if s.ready() {
		if err := s.update(ctx, c, g, v, date, nil, nil, nil); err != nil {
			return err
		}
		s.Pending = nil
	}
	return store.JSON(filepath.Join(c.Root, "state.json"), s)
}

type proposal struct {
	NoOp bool `json:"no_op,omitempty"`
	gate.Proposal
	Usage llm.Usage `json:"usage"`
}

// Each step is durable before the next. Replaying after a crash reuses both
// the frozen review and any completed proposals or gate decisions.
func (s *State) update(ctx context.Context, c Config, g *graph.Graph, v harness.Version, date string, edge *graph.Edge, edit *harness.Check, audit *AuditInput) error {
	start := time.Now()
	defer func() { s.OfflineWall += time.Since(start).Seconds() }()
	var summary evolve.Feedback
	if edge == nil {
		events := s.Pending
		if audit != nil {
			events = audit.Events
		}
		summary = evolve.NewFeedback(v, events, s.Ledger)
		summary.History = s.Memory.Related(events)
	}
	work, judge, cancel := s.Budget.UpdateContexts(ctx)
	defer cancel()
	parents := gate.Parents{}
	account := &s.Offline
	if audit != nil {
		account = &s.AuditCost
	}
	repair := ""
	s.Round++
	root := filepath.Join(c.Root, "evolve", fmt.Sprintf("round-%d", s.Round))
	var initial proposal
	for attempt := 0; attempt <= 1; attempt++ {
		dir := root
		if attempt == 1 {
			dir = filepath.Join(root, "repair")
		}
		if err := store.JSON(filepath.Join(dir, "sanitized_input.json"), summary); err != nil {
			return err
		}
		var p proposal
		interrupted := func(err error) error {
			if ctx.Err() != nil || !errors.Is(err, llm.ErrBudget) && !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if saveErr := store.JSON(filepath.Join(dir, "proposal.json"), p); saveErr != nil {
				return saveErr
			}
			account.Add(p.Usage)
			return store.JSON(filepath.Join(dir, "gate.json"), gate.Result{Parent: v.Name, Decision: "deferred", Judgment: gate.Judgment{Reasoning: err.Error()}, Offline: p.Usage, Retry: attempt})
		}
		path := filepath.Join(dir, "proposal.json")
		if err := store.Read(path, &p); errors.Is(err, os.ErrNotExist) {
			p.Edge = edge
			if edit != nil {
				p.Check = edit
			} else if edge == nil {
				var check harness.Check
				var err error
				if audit != nil {
					check, p.Usage, err = evolve.Rule(work, c.Evolver, summary, audit.Tests, repair)
				} else {
					check, p.Usage, err = evolve.Propose(work, c.Evolver, v.Prompts, summary, repair)
				}
				if err != nil {
					return interrupted(err)
				}
				if check.Kind == "none" {
					p.NoOp = true
				} else {
					p.Check = &check
				}
			}
			if !p.NoOp {
				if attempt == 0 {
					p.Plan = gate.Protocol{Purpose: gate.Capability, Trials: 2, Loss: "none", Review: s.Settings}
					switch {
					case edge != nil:
						p.Plan.Purpose = gate.Revision
					case edit != nil:
						p.Plan.Purpose = gate.Efficiency
						if edit.Status != "active" {
							p.Plan.Purpose = gate.Consolidate
						}
					case p.Check.Purpose != "":
						p.Plan.Purpose = p.Check.Purpose
					}
					if edge == nil && !c.Ungated {
						diagnosis := summary.Events
						if p.Check.Diagnosis != "" {
							kind := "diagnosis"
							if len(summary.Events) == 1 {
								kind = summary.Events[0].Kind
							}
							diagnosis = evolve.Sanitize([]review.Friction{{Kind: kind, Summary: p.Check.Diagnosis}})
						}
						if edit == nil {
							pair, err := evolve.Construct(work, c.Evolver, diagnosis, &p.Usage)
							if err != nil {
								return interrupted(err)
							}
							p.Panel = []gate.Test{{Challenge: pair, Capability: p.Check.Slot}}
							for _, t := range s.Bank.Sample(p.Check) {
								p.Panel.Include(t)
							}
						} else {
							var err error
							p.Panel, err = s.maintenancePanel(work, c, edit, diagnosis, &p.Usage)
							if err != nil {
								return interrupted(err)
							}
						}
						for _, round := range s.Contracts {
							var old proposal
							if err := store.Read(filepath.Join(c.Root, "evolve", fmt.Sprintf("round-%d", round), "proposal.json"), &old); err != nil {
								return err
							}
							t := old.Panel[0]
							t.Required = true
							p.Panel.Include(t)
						}
						if len(p.Panel) > 0 {
							for _, contrast := range gate.Contrasts() {
								if contrast.Role == p.Panel[0].Role || p.Panel[0].Role == "lead" || p.Panel[0].Role == "l3" {
									p.Panel.Include(contrast)
								}
							}
						}
					}
				} else {
					p.Plan, p.Panel = initial.Plan, initial.Panel
					p.Check.Tests = developmentCases(initial.Check.Tests, p.Check.Tests)
				}
			}
			if err := store.JSON(path, p); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if p.NoOp {
			account.Add(p.Usage)
			return nil
		}
		if attempt == 0 {
			initial = p
		}
		p.Models = c.Review.Panel
		var r gate.Result
		path = filepath.Join(dir, "gate.json")
		if err := store.Read(path, &r); errors.Is(err, os.ErrNotExist) {
			r, err = gate.Compare(work, judge, v, p.Proposal, g, date, c.Reviewer, s.Round, c.Ungated && audit == nil, parents)
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			r.Retry = attempt
			r.Offline.Add(p.Usage)
			if err := store.JSON(path, r); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		account.Add(r.Offline)
		if len(p.Panel) > 0 && edit == nil {
			t := p.Panel[0]
			t.LastUsed = s.Round
			s.Bank.Retain(t)
			if r.Adopted {
				s.Contracts = append(s.Contracts, s.Round)
			}
		}
		if p.Edge == nil {
			s.Bank.Record(p.Panel, r.Trials, s.Round)
		}
		if r.Adopted {
			if p.Edge != nil {
				return g.Append(date, *p.Edge)
			}
			next := p.Next(v)
			if _, ok := s.Ledger[p.Check.ID]; !ok {
				s.Ledger[p.Check.ID] = harness.Stats{}
			}
			if err := store.JSON(filepath.Join(c.Root, "check_ledger.json"), s.Ledger); err != nil {
				return err
			}
			if err := next.Publish(c.Root, s.Ledger); err != nil {
				return err
			}
			s.Active = next.Name
			s.Versions = append(s.Versions, next.Name)
			return nil
		}
		if p.Edge != nil {
			return nil
		}
		// Only the diagnosis and disposition may enter future prompts. Case
		// details and the judge's reasoning stay in the frozen round.
		outcome := r.Decision
		switch {
		case r.Regression != nil && *r.Regression:
			outcome += " material loss"
		case r.Contracts == "failed":
			outcome += " failed required contract"
		case r.Benefit != nil && !*r.Benefit:
			outcome += " no intended gain"
		case r.Targeted == "failed":
			outcome += " failed development or routing checks"
		}
		for _, e := range summary.Events {
			s.Memory.Retain(evolve.Sanitize([]review.Friction{{Kind: "proposal_outcome", Category: e.Category, Summary: p.Check.Diagnosis + " " + outcome}})...)
		}
		if r.Decision == "deferred" || r.Identity == "unchanged" || edit != nil || c.Ungated {
			break
		}
		if attempt == 0 {
			// The author can revisit its own manifest. Never disclose expert cases,
			// plugin output or evidence from the independent comparison.
			own := p.Check.CheckManifest
			if audit != nil {
				own.Tests = harness.Pack{}
			}
			raw, err := json.Marshal(own)
			if err != nil {
				return err
			}
			repair = fmt.Sprintf("\nRepair the same method once, preserving its scope and completing any omitted development cases. Your previous manifest was %s. Gate targeted=%s, activation=%s. Outcome was %s.", raw, r.Targeted, r.Activation, outcome)
		}
	}
	return nil
}

// A repair may supply an omitted author example, never replace one that ran.
func developmentCases(original, repair harness.Pack) harness.Pack {
	keep := func(old, next harness.Input) harness.Input {
		if len(old.Lines) > 0 {
			return old
		}
		return next
	}
	return harness.Pack{Positive: keep(original.Positive, repair.Positive), Hard: keep(original.Hard, repair.Hard), Clean: keep(original.Clean, repair.Clean)}
}

func (s *State) maintenancePanel(ctx context.Context, c Config, edit *harness.Check, diagnosis []review.Friction, usage *llm.Usage) ([]gate.Test, error) {
	sampled := s.Bank.Sample(edit)
	var panel gate.Bank
	if edit.Status == "active" {
		for _, t := range sampled {
			if t.Matches(edit) {
				panel.Include(t)
				break
			}
		}
		if len(panel) == 0 && c.Evolver != nil {
			if len(diagnosis) == 0 {
				diagnosis = evolve.Sanitize([]review.Friction{{Kind: "maintenance", Summary: edit.ID + " " + edit.Instruction}})
			}
			pair, err := evolve.Construct(ctx, c.Evolver, diagnosis, usage)
			if err != nil {
				return nil, err
			}
			panel.Include(gate.Test{Challenge: pair, Capability: edit.Slot})
		}
	}
	for _, t := range sampled {
		panel.Include(t)
	}
	if edit.Status != "active" && len(panel) == 0 {
		for _, contrast := range gate.Contrasts() {
			if len(edit.TargetRoles) == 0 || slices.Contains(edit.TargetRoles, contrast.Role) || slices.Contains(edit.TargetRoles, "lead") || slices.Contains(edit.TargetRoles, "l3") {
				panel.Include(contrast)
			}
		}
	}
	return panel, nil
}
