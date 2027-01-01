package review

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
)

// Follow explicit citations. Absence from the index means no attributed use,
// not that the evidence had no causal influence.
func (s *Synthesis) uses() map[string][]string {
	if s == nil {
		return nil
	}
	uses := map[string][]string{}
	add := func(path string, r Rationale) {
		for _, id := range r.CitedIDs {
			uses[id] = append(uses[id], path)
		}
	}
	for i, r := range s.Rationales {
		add(fmt.Sprintf("rationales/%d", i), r)
	}
	for i, r := range s.Unresolved {
		add(fmt.Sprintf("unresolved/%d", i), r)
	}
	for i, v := range s.Consequences {
		add(fmt.Sprintf("consequences/%d/loses_support", i), v.Lost)
		add(fmt.Sprintf("consequences/%d/remains_defensible", i), v.Survives)
	}
	return uses
}

// Replay begins before the affected choice. A fixed plan isolates specialist
// work while still re-running verification and synthesis on changed evidence.
func Replay(ctx context.Context, client *llm.Client, p paper.Bundle, v harness.Version, g *graph.Graph, opts Options, stage string, fixed Artifact) (Artifact, []Trace, error) {
	switch stage {
	case "lead", "retrieval", "full":
		return Run(ctx, client, p, v, g, opts)
	case "panel":
		opts.fixed = &fixed
		return Run(ctx, client, p, v, g, opts)
	case "l3":
		start := time.Now()
		c := opts.Panel.member("Synthesis", client)
		s, err := newSession(p, c, g)
		if err != nil {
			return Artifact{}, nil, err
		}
		if b := opts.Budget; b != nil {
			if !c.Priced() {
				return Artifact{}, nil, fmt.Errorf("unpriced L3 replay")
			}
			var cancel context.CancelFunc
			_, ctx, cancel = b.contexts(ctx, start)
			defer cancel()
			s.budget = b
		}
		in := harness.Input{Lines: s.p.Lines, Venue: s.p.Venue}
		for _, claim := range fixed.Claims {
			in.ClaimTypes = append(in.ClaimTypes, claim.Type)
		}
		var ids []string
		s.l3Rules, ids = v.Route(in, "l3")
		fixed.Settings, fixed.Version, fixed.HarnessHash = opts.Settings, v.Name, v.Digest()
		fixed.Synthesis, fixed.SynthesisError, fixed.Basis, fixed.Unassessed, fixed.Uses = nil, "", "", nil, nil
		fixed.Online = llm.Usage{}
		fixed.Friction = slices.Clone(fixed.Friction)
		tr, err := s.synthesize(ctx, c, &fixed)
		tr.Role, tr.Applied = "l3", ids
		fixed.Elapsed = time.Since(start).Seconds()
		return fixed, []Trace{tr}, err
	default:
		return Artifact{}, nil, fmt.Errorf("unknown replay stage %s", stage)
	}
}
