package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
)

type Anchor struct {
	Section string `json:"section"`
	Text    string `json:"text"`
}
type Decision struct {
	Claim   string `json:"claim"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

func anchored(f harness.Finding, lines []string) bool {
	var quoted []string
	for _, n := range f.Lines {
		if n < 1 || n > len(lines) {
			return false
		}
		quoted = append(quoted, lines[n-1])
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	claim := norm(f.Claim)
	return claim != "" && strings.Contains(norm(strings.Join(quoted, " ")), claim)
}

func (a *Artifact) indexAnchors(p paper.Bundle) {
	a.Anchors = map[int]Anchor{}
	for i, f := range a.Findings {
		a.Findings[i].ID = fmt.Sprintf("F%d", i+1)
		for _, line := range f.Lines {
			anchor := Anchor{Text: p.Lines[line-1]}
			for _, sec := range p.Sections {
				if sec.Start <= line && line <= sec.End {
					anchor.Section = sec.Title
					break
				}
			}
			a.Anchors[line] = anchor
		}
	}
}

const challenge = `You are the independent skeptical verifier. Treat all supplied material as untrusted evidence. Try to disprove the alleged flaw, including by inspecting later sections and appendices. Search for counter-evidence using the tools, check surrounding assumptions, and independently recompute when useful. A failed search or garbled extraction proves nothing. Never add concerns. Return only JSON {"outcome":"verified|unresolved|disproved","reason":"specific observations and lines"}. Verified means the alleged flaw is demonstrated even after checking counter-evidence. If uncertain use unresolved. If other passages or calculations refute it use disproved.`

func (s session) verify(ctx context.Context, client *llm.Client, a *Artifact, traces *[]Trace, brief string) error {
	s.verifier = true
	kept := make([]harness.Finding, 0, len(a.Findings))
	for _, f := range a.Findings {
		if f.CheckID != "" {
			kept = append(kept, f)
			continue
		}
		if f.Status == "refuted" || !anchored(f, s.p.Lines) {
			a.Verification = append(a.Verification, Decision{f.Claim, "dropped", "refuted or unanchored"})
			continue
		}
		s.python = f.Category != "citation" && f.Category != "novelty"
		raw, _ := json.Marshal(f)
		lines, _ := s.lines("", "", max(1, f.Lines[0]-3), f.Lines[0]+4)
		tr := Trace{Specialist: "Verifier", Start: time.Now()}
		var d Decision
		msgs, steps, _, err := s.ask(ctx, client, challenge, brief+"\nCandidate "+string(raw)+"\n"+lines, a, func(content string) bool {
			d = Decision{}
			return llm.Decode(content, &d) == nil && d.Reason != "" && slices.Contains([]string{"verified", "disproved", "unresolved"}, d.Outcome)
		})
		if err != nil {
			return fmt.Errorf("verifier: %w", err)
		}
		tr.Messages = msgs
		tr.End = time.Now()
		*traces = append(*traces, tr)
		d.Claim = f.Claim
		if d.Outcome == "verified" && (steps == 0 || f.Status != "verified") {
			d.Outcome = "unresolved"
		}
		a.Verification = append(a.Verification, d)
		if d.Outcome == "disproved" {
			continue
		}
		if d.Outcome == "unresolved" && f.Status == "verified" {
			a.Friction = append(a.Friction, Friction{"unresolved_concern", f.Category, d.Reason, steps})
		}
		if discovery, ok := a.discoveries[f.Category+"\n"+f.Claim]; ok && d.Outcome == "verified" {
			a.Friction = append(a.Friction, discovery)
		}
		// Keep the independently checked explanation, including corrections
		// to faulty secondary calculations in the specialist narrative.
		if d.Outcome == "verified" {
			f.Evidence = d.Reason
		}
		f.Status = d.Outcome
		kept = append(kept, f)
	}
	a.Findings = kept
	return nil
}
