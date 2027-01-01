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
	AsOf        string                   `json:"as_of"`
	Audits      []string                 `json:"processed_audits,omitempty"`
	OfflineWall float64                  `json:"offline_wall_sec"`
	GraphOnly   bool                     `json:"graph_only"`
	HarnessOnly bool                     `json:"harness_only"`
	FromVersion string                   `json:"from_version,omitempty"`
	SeedDigest  string                   `json:"seed_digest,omitempty"`
	Ungated     bool                     `json:"ungated"`
	AuditCost   llm.Usage                `json:"audit_cost"`
	Frozen      bool                     `json:"frozen"`
	Active      string                   `json:"active_version"`
	Block       int                      `json:"block_size"`
	Completed   []string                 `json:"completed_papers"`
	Bank        gate.Bank                `json:"test_bank,omitempty"`
	Memory      evolve.Memory            `json:"experience_memory,omitempty"`
	Through     int                      `json:"processed_papers"`
	Versions    []string                 `json:"versions"`
	Ledger      map[string]harness.Stats `json:"check_ledger"`
	Online      llm.Usage                `json:"total_online_cost"`
	Offline     llm.Usage                `json:"total_offline_cost"`
	Round       int                      `json:"round"`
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
		if a.ID != p.ID || a.Version != v.Name || a.HarnessHash != "" && a.HarnessHash != v.Digest() {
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

// A missing cursor predates block decisions. Zero is a valid cursor for
// a new stream, including the checkpoint just before its first decision.
func loadState(root string) (State, error) {
	var saved struct {
		State
		Rounds []int `json:"contract_rounds"`
	}
	saved.Through = -1
	if err := store.Read(filepath.Join(root, "state.json"), &saved); err != nil {
		return State{}, err
	}
	pending := len(saved.Completed) - saved.Through
	if saved.Through < 0 || pending < 0 || !saved.Frozen && (pending > saved.Block || saved.Block > 0 && saved.Through%saved.Block != 0) {
		return State{}, errors.New("incompatible stream checkpoint: invalid or missing processed_papers")
	}
	// Older block checkpoints stored required cases as proposal references.
	for _, round := range saved.Rounds {
		var old proposal
		if err := store.Read(filepath.Join(root, "evolve", fmt.Sprintf("round-%d", round), "proposal.json"), &old); err != nil {
			return State{}, fmt.Errorf("cannot recover required round %d: %v", round, err)
		}
		t := old.Panel[0]
		t.Required = true
		saved.Bank.Retain(t)
	}
	return saved.State, nil
}

func Run(ctx context.Context, c Config, papers []paper.Bundle) error {
	if c.Block < 1 {
		return errors.New("block size must be positive")
	}
	frozen := c.Evolver == nil
	if c.GraphOnly && c.HarnessOnly || frozen && (c.GraphOnly || c.HarnessOnly || c.Ungated) {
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
	s, err := loadState(c.Root)
	if errors.Is(err, os.ErrNotExist) {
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
	evolveGraph := !s.Frozen && !s.HarnessOnly
	for i, p := range papers {
		if i < len(s.Completed) {
			if s.Completed[i] != p.ID {
				return errors.New("stream prefix changed")
			}
			// The review and source ingestion commit before the block decision.
			if i == len(s.Completed)-1 && s.ready() {
				if err := s.flush(ctx, c, g, papers); err != nil {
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
		if evolveGraph && len(p.Lines) > 0 {
			blind, _ := p.Blind()
			start := time.Now()
			err = evolve.Remember(ctx, c.Reviewer, g, blind, a, &s.Offline)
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
		if err := store.JSON(path, s); err != nil {
			return err
		}
		if s.ready() {
			if err := s.flush(ctx, c, g, papers); err != nil {
				return err
			}
		}
	}
	return s.drain(ctx, c, g)
}

func (s *State) ready() bool { return !s.Frozen && len(s.Completed)-s.Through == s.Block }

func (s *State) flush(ctx context.Context, c Config, g *graph.Graph, papers []paper.Bundle) error {
	if err := s.update(ctx, c, g, papers[s.Through:len(s.Completed)], nil); err != nil {
		return err
	}
	s.Through = len(s.Completed)
	return store.JSON(filepath.Join(c.Root, "state.json"), s)
}

type proposal struct {
	Opportunity string `json:"opportunity,omitempty"`
	Reason      string `json:"reason,omitempty"`
	NoOp        bool   `json:"no_op,omitempty"`
	gate.Proposal
	Usage llm.Usage `json:"usage"`
}

// Each step is durable before the next. Replaying after a crash reuses both
// the frozen review and any completed proposals or gate decisions.
func (s *State) update(ctx context.Context, c Config, g *graph.Graph, block []paper.Bundle, audit *AuditInput) error {
	start := time.Now()
	defer func() { s.OfflineWall += time.Since(start).Seconds() }()
	v, err := harness.Load(c.Root, s.Active)
	if err != nil {
		return err
	}
	summary := evolve.NewFeedback(v, s.Ledger)
	if s.GraphOnly {
		summary.Target = "graph"
	} else if s.HarnessOnly {
		summary.Target = "harness"
	}
	for i, p := range block {
		var a review.Artifact
		if err := store.Read(ReviewPath(c.Root, s.Through+i, p.ID), &a); err != nil {
			return err
		}
		summary.Review(a, p, g)
	}
	if audit != nil {
		summary.Expert(audit.Events, audit.Overturned, audit.Revision, s.Completed)
	}
	work, judge, cancel := s.Budget.UpdateContexts(ctx)
	defer cancel()
	if err := summary.Select(&s.Memory, c.Evolver.InputBytes(work)-len(v.Prompts["evolver"])); err != nil {
		return err
	}
	parents := gate.Parents{}
	account := &s.Offline
	if audit != nil {
		account = &s.AuditCost
	}
	repair := ""
	s.Round++
	root := filepath.Join(c.Root, "evolve", fmt.Sprintf("round-%d", s.Round))
	if err := store.JSON(filepath.Join(root, "sanitized_input.json"), summary); err != nil {
		return err
	}
	var initial proposal
	for attempt := 0; attempt <= 1; attempt++ {
		dir := root
		if attempt == 1 {
			dir = filepath.Join(root, "repair")
		}
		var p proposal
		path := filepath.Join(dir, "proposal.json")
		if err := store.Read(path, &p); errors.Is(err, os.ErrNotExist) {
			err = s.prepare(work, c, v, summary, audit, repair, initial, &p)
			inconclusive := errors.Is(err, llm.ErrBudget) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, evolve.ErrChallenge)
			if err != nil && (ctx.Err() != nil || !inconclusive) {
				return fmt.Errorf("proposal (%d calls, USD %.4f): %w", p.Usage.Calls, p.Usage.USD, err)
			}
			if saveErr := store.JSON(path, p); saveErr != nil {
				return saveErr
			}
			if err != nil {
				account.Add(p.Usage)
				return store.JSON(filepath.Join(dir, "gate.json"), gate.Result{Parent: v.Name, Decision: "deferred", Judgment: gate.Judgment{Reasoning: err.Error()}, Offline: p.Usage, Retry: attempt})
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
			r, err = gate.Compare(work, judge, v, p.Proposal, g, s.AsOf, c.Reviewer, s.Round, c.Ungated && audit == nil, parents)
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
		if len(p.Panel) > 0 {
			s.Bank.Record(p.Proposal, r, s.Round)
		}
		if r.Adopted {
			if p.Edge != nil {
				return g.Append(s.AsOf, *p.Edge)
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
		lesson := evolve.Experience{Source: "independent gate", Category: "prior_work_novelty", Observation: p.Reason, Resolution: "proposal_outcome", Consequence: outcome}
		if p.Check != nil {
			lesson.Observation = p.Check.Diagnosis
			lesson.Category = strings.Join(p.Check.Trigger.ClaimTypes, " ")
			lesson.Investigation = p.Check.Applies
			lesson.Evidence = p.Check.Exception
		}
		s.Memory.Retain(lesson)
		if attempt == 1 || p.Edge != nil || r.Decision == "deferred" || r.Identity == "unchanged" || p.Check.Status != "active" || c.Ungated {
			break
		}
		// The author can revisit its own manifest. Never disclose expert cases,
		// plugin output or evidence from the independent comparison.
		raw, err := json.Marshal(p.Check.CheckManifest)
		if err != nil {
			return err
		}
		repair = fmt.Sprintf("\nRepair the same method once, preserving its scope and completing any omitted development cases. Your previous manifest was %s. Keep opportunity=%s. Gate targeted=%s, activation=%s. Outcome was %s.", raw, p.Opportunity, r.Targeted, r.Activation, outcome)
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

func (s *State) prepare(ctx context.Context, c Config, v harness.Version, summary evolve.Feedback, audit *AuditInput, repair string, initial proposal, p *proposal) error {
	x, err := summary.Propose(ctx, c.Evolver, v, repair, &p.Usage)
	if err != nil {
		return err
	}
	p.Opportunity, p.Reason, p.NoOp = x.Opportunity, x.Reason, x.Kind == "none"
	if p.NoOp {
		return nil
	}
	if repair != "" && x.Opportunity != initial.Opportunity {
		return errors.New("repair changed opportunity")
	}
	p.Plan = gate.Protocol{Purpose: x.Purpose, Trials: 2, Loss: "none", Review: s.Settings}
	if x.Kind == "field_graph" {
		edge, err := summary.Edge(x, s.Round)
		if err != nil {
			return err
		}
		p.Edge = &edge
		p.Plan.Purpose = gate.Revision
		if x.Query != "" {
			// The Lead wrote its query before the review. Never expose it to
			// the proposal writer or let the proposed edge choose the probe.
			i := len(s.Completed) - 1
			var a review.Artifact
			if i >= 0 {
				if err := store.Read(ReviewPath(c.Root, i, s.Completed[i]), &a); err != nil {
					return err
				}
			}
			if len(a.PriorQueries) > 0 && strings.TrimSpace(a.PriorQueries[0]) != "" {
				p.Probe = &review.Artifact{ID: a.ID, Title: a.PriorQueries[0], Claims: a.Claims, External: a.External}
			} else {
				p.RetrievalUnknown = true
			}
		}
		return nil
	}
	check, err := x.Check(ctx, c.Evolver, v, &p.Usage)
	if err != nil {
		return err
	}
	p.Check = &check
	if repair != "" {
		p.Plan, p.Panel, p.CoveredBy = initial.Plan, initial.Panel, initial.CoveredBy
		p.Check.Diagnosis, p.Check.Purpose = initial.Check.Diagnosis, initial.Check.Purpose
		p.Check.Tests = developmentCases(initial.Check.Tests, p.Check.Tests)
		return nil
	}
	if c.Ungated {
		return nil
	}
	var expert *harness.Pack
	if audit != nil && len(audit.Tests.Positive.Lines) > 0 {
		expert = &audit.Tests
	}
	bank := slices.Clone(s.Bank)
	required := bank.Required()
	var existing []evolve.Challenge
	for _, t := range required {
		existing = append(existing, t.Challenge)
	}
	pair, err := evolve.Construct(ctx, c.Evolver, evolve.Experience{Source: "diagnosis", Resolution: p.Opportunity, Observation: p.Check.Diagnosis}, expert, existing, &p.Usage)
	if err != nil {
		return err
	}
	if pair.Reuse != nil && !required[*pair.Reuse].Matches(p.Check) {
		return fmt.Errorf("%w: pair %d does not match the proposed check", evolve.ErrChallenge, *pair.Reuse)
	}
	p.CoveredBy = pair.CoveredBy
	for i := range p.CoveredBy {
		required[i].Required = false
	}
	p.Panel, err = bank.Sample(p.Check, gate.Bank{{Challenge: pair.Challenge, Capability: p.Check.Slot}})
	if err != nil {
		return err
	}
	for _, contrast := range gate.Contrasts() {
		if contrast.Role == pair.Role || pair.Role == "lead" || pair.Role == "l3" {
			p.Panel.Include(contrast)
		}
	}
	return nil
}
