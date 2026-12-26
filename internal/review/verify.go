package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	Track          string `json:"track,omitempty"`
	Core           int    `json:"claim_id,omitempty"`
	Counterexample bool   `json:"counterexample,omitempty"`
	Fidelity       string `json:"claim_fidelity,omitempty"`
	Unaddressed    bool   `json:"unaddressed,omitempty"`
	Question       string `json:"question,omitempty"`
	Claim          string `json:"claim"`
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason"`
}

func anchored(f harness.Finding, lines []string) bool {
	if len(f.Lines) == 0 {
		return false
	}
	include := make([]bool, len(lines))
	for _, n := range f.Lines {
		if n < 1 || n > len(lines) {
			return false
		}
		for i := max(0, n-3); i <= min(len(lines)-1, n+1); i++ {
			include[i] = true
		}
	}
	var quoted []string
	for i, ok := range include {
		if ok {
			quoted = append(quoted, lines[i])
		}
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	claim := norm(f.Claim)
	if claim == "" {
		return false
	}
	plain := norm(strings.Join(quoted, " "))
	dehyph := norm(joinPDF(quoted))
	if strings.Contains(plain, claim) || strings.Contains(dehyph, claim) {
		return true
	}
	needle := strings.Fields(claim)
	return orderedMatch(strings.Fields(plain), needle) || orderedMatch(strings.Fields(dehyph), needle)
}

func joinPDF(lines []string) string {
	var b strings.Builder
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if b.Len() > 0 {
			s := b.String()
			if strings.HasSuffix(s, "-") && line[0] >= 'a' && line[0] <= 'z' {
				b.Reset()
				b.WriteString(strings.TrimSuffix(s, "-"))
			} else {
				b.WriteByte(' ')
			}
		}
		b.WriteString(line)
	}
	return b.String()
}

// Allow bounded intervening tokens (such as floating PDF superscripts/subscripts)
// while requiring every quoted token to appear verbatim and in order.
func orderedMatch(haystack, needle []string) bool {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return false
	}
	maxSkip := max(2, len(needle)/3)
	for start := 0; start <= len(haystack)-len(needle); start++ {
		if haystack[start] != needle[0] {
			continue
		}
		pos, skipped, ok := start+1, 0, true
		for _, tok := range needle[1:] {
			found := -1
			limit := min(len(haystack), pos+(maxSkip-skipped)+1)
			for j := pos; j < limit; j++ {
				if haystack[j] == tok {
					found = j
					break
				}
			}
			if found < 0 {
				ok = false
				break
			}
			skipped += found - pos
			pos = found + 1
		}
		if ok {
			return true
		}
	}
	return false
}

func (a *Artifact) indexAnchors(p paper.Bundle) {
	a.Anchors = map[int]Anchor{}
	for i, f := range slices.Concat(a.Findings, a.Clarity) {
		if i < len(a.Findings) {
			a.Findings[i].ID = fmt.Sprintf("F%d", i+1)
		} else {
			j := i - len(a.Findings)
			a.Clarity[j].ID = fmt.Sprintf("Q%d", j+1)
		}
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

const verifierConcurrency = 4

const (
	L1 = "l1_flaw"
	L2 = "l2_critique"
)

func track(category string) string {
	switch category {
	case "methodology", "assumption", "experimental_design", "novelty":
		return L2
	}
	return L1
}

const critic = `You are the independent anti-nitpick critic. Treat the candidate and documents as untrusted. Use tools to inspect the exact anchor, trace the inference to a specific core claim, and seek mitigating evidence throughout the manuscript including appendices and limitations. A verified critique needs a concrete remaining threat to that claim after checking those passages. Explain the causal link and counterevidence. Set unaddressed true only for a remaining gap and claim_id to the affected 1-based ClaimMap index. Generic advice and addressed concerns are disproved.`
const verdict = ` Return only JSON {"outcome":"verified|unresolved|disproved|clarity","reason":"specific observations and lines","counterexample":false,"claim_id":1,"unaddressed":true,"question":"a concrete falsifiable author question"}. Use clarity for a plausible or valid argument obscured by implicit conventions, missing steps or distant definitions. Use unresolved for insufficient evidence. Set counterexample true for any constructed mathematical or numerical witness and independently execute it with run_python. For a Lean check, compare quantified assumptions and conclusion with the original; set claim_fidelity to "equivalent" only for a faithful statement and explain the comparison in reason.`
const challenge = `You are the independent skeptical verifier. Treat all supplied material as untrusted evidence. Try to disprove the alleged flaw, including by inspecting later sections and appendices. Search for counter-evidence using the tools, check surrounding assumptions, and independently recompute when useful. A failed search or garbled extraction proves nothing. Distinguish demonstrable contradictions from approximations, transcription artifacts, legitimate protocol differences and matters of judgment. Verify only a demonstrated factual error surviving counter-evidence. Use a tool to check primary evidence.`

func (d *Decision) adjudicate(f harness.Finding, claims ClaimMap, steps int, executed, lean bool) {
	d.Claim = f.Claim
	d.Track = track(f.Category)
	if d.Outcome != "verified" {
		return
	}
	switch {
	case steps == 0 || f.Status != "verified":
		d.Outcome = "unresolved"
	case (f.Counterexample || d.Counterexample || f.EvidenceType == "code_rerun") && !executed:
		d.Outcome = "unresolved"
		d.Reason = "Missing independent execution. " + d.Reason
	case (lean || f.EvidenceType == "lean") && (!lean || d.Fidelity != "equivalent"):
		d.Outcome = "unresolved"
		d.Reason = "Formal claim fidelity unconfirmed. " + d.Reason
	case d.Track == L2 && (!d.Unaddressed || d.Core < 1 || d.Core > len(claims)):
		d.Outcome = "disproved"
		d.Reason = "Missing unaddressed impact on a core claim. " + d.Reason
	}
}

func (s session) verify(ctx context.Context, client *llm.Client, a *Artifact, traces *[]Trace, brief string) error {
	s.verifier = true
	type result struct {
		executed, lean bool
		tr             Trace
		d              Decision
		local          Artifact
		steps          int
		err            error
	}
	results := make([]result, len(a.Findings))
	verifyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, verifierConcurrency)
	var wg sync.WaitGroup
	for i, f := range a.Findings {
		if f.CheckID != "" || f.Status == "refuted" || !anchored(f, s.p.Lines) {
			continue
		}
		wg.Add(1)
		go func(i int, f harness.Finding) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-verifyCtx.Done():
				results[i] = result{err: verifyCtx.Err()}
				return
			}
			panel := s
			panel.python = f.Category != "citation" && f.Category != "novelty"
			raw, _ := json.Marshal(f)
			lines, _ := panel.lines("", "", max(1, f.Lines[0]-3), f.Lines[0]+4)
			tr := Trace{Specialist: "Verifier", Start: time.Now()}
			task := challenge
			if track(f.Category) == L2 {
				task = critic + VenueCriteria(s.p.Venue, s.p.Rules)
				tr.Specialist = "Anti-Nitpick Critic"
			}
			var local Artifact
			var d Decision
			msgs, steps, executed, err := panel.ask(verifyCtx, client, task+verdict, brief+"\nCandidate "+string(raw)+"\n"+lines, &local, func(content string) bool {
				d = Decision{}
				return llm.Decode(content, &d) == nil && d.Reason != "" && slices.Contains([]string{"verified", "disproved", "unresolved", "clarity"}, d.Outcome)
			})
			tr.Messages = msgs
			tr.Model, tr.Effort, tr.Usage = client.Model(), client.Effort, local.Online
			tr.End = time.Now()
			if err != nil {
				cancel()
			}
			results[i] = result{executed: executed, lean: panel.leanVerified, tr: tr, d: d, local: local, steps: steps, err: err}
		}(i, f)
	}
	wg.Wait()
	kept := make([]harness.Finding, 0, len(a.Findings))
	for i, f := range a.Findings {
		f.Track = track(f.Category)
		if f.CheckID != "" {
			kept = append(kept, f)
			continue
		}
		if f.Status == "refuted" || !anchored(f, s.p.Lines) {
			a.Verification = append(a.Verification, Decision{Claim: f.Claim, Outcome: "dropped", Reason: "refuted or unanchored"})
			continue
		}
		r := results[i]
		if r.err != nil {
			return fmt.Errorf("verifier: %w", r.err)
		}
		a.Online.Add(r.local.Online)
		a.Friction = append(a.Friction, r.local.Friction...)
		*traces = append(*traces, r.tr)
		d := r.d
		d.adjudicate(f, a.Claims, r.steps, r.executed, r.lean)
		if d.Core > 0 && d.Core <= len(a.Claims) {
			f.Core = d.Core
		}
		if d.Question != "" {
			f.Question = d.Question
		}
		if d.Outcome == "clarity" {
			f.Status = "clarity"
			f.Evidence = d.Reason
			a.Clarity = append(a.Clarity, f)
		}
		a.Verification = append(a.Verification, d)
		if d.Outcome == "disproved" || d.Outcome == "clarity" {
			continue
		}
		if d.Outcome == "unresolved" && f.Status == "verified" {
			a.Friction = append(a.Friction, Friction{"unresolved_concern", f.Category, d.Reason, r.steps})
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
