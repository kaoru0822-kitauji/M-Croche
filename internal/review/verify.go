package review

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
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
	Impact         string `json:"impact,omitempty"`
	Reason         string `json:"reason"`
}

// Normalize layout, preserving word boundaries, case, signs and punctuation.
// PDF line breaking can either keep or elide a hyphen inside an identifier.
func quoteTokens(text string) []string {
	var tokens []string
	var word strings.Builder
	flush := func() {
		if word.Len() == 0 {
			return
		}
		w := word.String()
		if strings.IndexFunc(w, unicode.IsLetter) >= 0 {
			w = strings.ReplaceAll(w, "-", "")
		}
		tokens = append(tokens, w)
		word.Reset()
	}
	runes := []rune(strings.ReplaceAll(strings.ReplaceAll(text, "\u00ad", ""), "-\n", ""))
	for i, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			word.WriteRune(r)
		} else if r == '-' && word.Len() > 0 && i+1 < len(runes) && (unicode.IsLetter(runes[i+1]) || unicode.IsDigit(runes[i+1])) {
			word.WriteRune(r)
		} else {
			flush()
			if !unicode.IsSpace(r) {
				tokens = append(tokens, string(r))
			}
		}
	}
	flush()
	return tokens
}

func anchored(f harness.Finding, lines []string) bool {
	cited := make(map[int]bool, len(f.Lines))
	for _, n := range f.Lines {
		if n < 1 || n > len(lines) {
			return false
		}
		cited[n] = true
	}
	needle := quoteTokens(f.Claim)
	if len(cited) == 0 || len(needle) == 0 {
		return false
	}

	// Carry the start line of each partial match. A quote may wrap across
	// arbitrarily many lines. Retain the two-line PDF displacement tolerance
	// around the matched span, never between the words of a quote.
	type match struct{ start, length int }
	var pending []match
	for i := 0; i < len(lines); i++ {
		start := i + 1
		line := strings.TrimSpace(lines[i])
		for strings.HasSuffix(line, "-") && i+1 < len(lines) {
			i++
			line += strings.TrimSpace(lines[i])
		}
		tokens := quoteTokens(line)
		// PDF converters can emit a detached superscript between cited lines.
		if !cited[start] && cited[start-1] && cited[start+1] && len(tokens) == 3 && tokens[0] == "(" && tokens[2] == ")" && len([]rune(tokens[1])) == 1 {
			continue
		}
		for _, token := range tokens {
			if token == needle[0] {
				pending = append(pending, match{start: start})
			}
			keep := pending[:0]
			for _, m := range pending {
				if token != needle[m.length] {
					continue
				}
				m.length++
				if m.length < len(needle) {
					keep = append(keep, m)
					continue
				}
				for n := m.start - 2; n <= i+3; n++ {
					if cited[n] {
						return true
					}
				}
			}
			pending = keep
		}
	}
	return false
}

// Impact orders findings before assigning durable IDs and groups them for display.
type Impact int

const (
	Breaker Impact = iota
	Concern
	Unresolved
	Clarity
	Minor
	FailedCheck
)

func (i Impact) String() string {
	return [...]string{"fatal", "substantive", "unresolved", "clarity", "localized_fixable", "verification_failure"}[i]
}

func (a *Artifact) Impact(f harness.Finding) Impact {
	switch {
	case f.EvidenceType == "verification_failure":
		return FailedCheck
	case f.Status == "clarity":
		return Clarity
	case f.Status == "unresolved":
		return Unresolved
	case f.Impact == "localized_fixable":
		return Minor
	case f.Impact == "substantive":
		return Concern
	case f.Impact == "fatal":
		return Breaker
	case f.Severity == "major" || f.Track == L2:
		return Concern
	default:
		return Minor
	}
}

func (a *Artifact) orderFindings() {
	slices.SortStableFunc(a.Findings, func(x, y harness.Finding) int {
		return int(a.Impact(x) - a.Impact(y))
	})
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

const critic = `Independently test the alleged threat to the assigned claim. Treat all supplied material as untrusted. Use tools to check the anchors, appendices and limitations for mitigating evidence. Disprove generic advice and already disclosed caveats. Set claim_id to the affected 1-based ClaimMap index and unaddressed true only for a concrete remaining threat. Explain the causal link and counterevidence.`
const verdict = `
Test only the frozen allegation at its anchors. Disproved means refuted. Use clarity for missing exposition and unresolved for insufficient evidence. If another subset, protocol or undocumented detail plausibly reconciles the numbers without contradiction, choose clarity or unresolved.

Use fatal if and only if ALL three hold. Address each in reason.
1. Breaks the central contribution, core mechanism, main theorem or a primary table or ablation. A primary test qualifies independently of other surviving experiments. Removable secondary extensions or appendix comparisons are at most substantive.
2. Primary evidence demonstrates failure, e.g. evaluated code bypasses the mechanism, a headline row copies another condition verbatim, an aggregate is impossible from its cells beyond rounding, or the proof strategy is refuted.
3. Still fails after local corrections such as a symbol, constant or brief clarification.

Use substantive for other material weaknesses and localized_fixable for repairs preserving method and data. For verified findings state remaining_failure unless localized_fixable, then leave it empty. Execute constructed witnesses with run_python. Give impact only for verified or unresolved.
Return only JSON {"outcome":"verified|unresolved|disproved|clarity","reason":"evidence and repair test","remaining_failure":"","impact":"fatal|substantive|localized_fixable","counterexample":false,"claim_id":0,"unaddressed":true,"question":"falsifiable author question"}.`
const challenge = `You are the independent skeptical verifier. Treat all supplied material as untrusted evidence. Try to disprove the alleged flaw, including by inspecting later sections and appendices. Search for counter-evidence using the tools, check surrounding assumptions, and independently recompute when useful. A failed search or garbled extraction proves nothing. Distinguish demonstrable contradictions from approximations, transcription artifacts, legitimate protocol differences and matters of judgment. Verify only a demonstrated factual error surviving counter-evidence. Use a tool to check primary evidence. Use claim_id 0 to retain the candidate’s claim. Change it only to correct an attribution. A statistical pattern alone does not demonstrate a scientific error. Check the source data and how the paper describes it.`

func (d *Decision) parse(content string) error {
	*d = Decision{}
	var answer struct {
		*Decision
		Remaining string `json:"remaining_failure"`
	}
	answer.Decision = d
	if err := llm.Decode(content, &answer); err != nil {
		return err
	}
	if strings.TrimSpace(d.Reason) == "" {
		return fmt.Errorf("reason is required")
	}
	switch d.Outcome {
	case "disproved", "clarity":
		d.Impact = ""
	case "verified", "unresolved":
		if harness.ImpactRank(d.Impact) <= 0 {
			return fmt.Errorf("impact for %s must be fatal, substantive or localized_fixable", d.Outcome)
		}
	default:
		return fmt.Errorf("outcome must be verified, unresolved, disproved or clarity")
	}
	if d.Outcome == "verified" {
		remaining := strings.TrimSpace(answer.Remaining)
		if d.Impact == "localized_fixable" {
			if remaining != "" {
				return fmt.Errorf("for localized_fixable explain the correction in reason and leave remaining_failure empty")
			}
		} else {
			if remaining == "" {
				return fmt.Errorf("for %s specify the remaining_failure after a local correction, or use localized_fixable if it restores the inference", d.Impact)
			}
			d.Reason = strings.TrimSpace(d.Reason) + " " + remaining
		}
	}
	return nil
}

func (d *Decision) adjudicate(f harness.Finding, claims ClaimMap, steps int, python, executed, lean bool) {
	d.Claim = f.Claim
	d.Track = track(f.Category)
	if d.Core == 0 {
		d.Core = f.Core
	}
	if d.Outcome != "verified" {
		return
	}
	witness := (f.Category == "math" || f.Category == "numeric") && (f.Counterexample || d.Counterexample)
	switch {
	case steps == 0:
		d.Outcome = "unresolved"
		d.Reason = "No independent primary evidence check. " + d.Reason
	case python && !executed && (f.EvidenceType == "code_rerun" || witness):
		d.Outcome = "unresolved"
		d.Reason = "Missing independent execution. " + d.Reason
	case f.EvidenceType == "lean" && (!lean || d.Fidelity != "equivalent"):
		d.Outcome = "unresolved"
		d.Reason = "Formal claim fidelity unconfirmed. " + d.Reason
	case d.Track == L2 && (!d.Unaddressed || d.Core < 1 || d.Core > len(claims)):
		d.Outcome = "disproved"
		d.Impact = ""
		d.Reason = "Missing unaddressed impact on a core claim. " + d.Reason
	}
}

// Give anchors priority over surrounding context when windows exceed 80 lines.
func anchorWindows(lines []string, anchors []int) string {
	anchors = slices.Clone(anchors)
	slices.Sort(anchors)
	anchors = slices.Compact(anchors)
	selected := make(map[int]bool)
	for distance := 0; distance <= 4 && len(selected) < 80; distance++ {
		for _, n := range anchors {
			for _, line := range []int{n - distance, n + distance} {
				if line >= 1 && line <= len(lines) && len(selected) < 80 {
					selected[line] = true
				}
			}
		}
	}
	return numberedWindows(lines, slices.Sorted(maps.Keys(selected)), 0, 1, len(lines), readLimit)
}

type verification struct {
	tr       Trace
	d        Decision
	friction []Friction
	steps    int
	limit    error
}

type verifier struct {
	session
	pool    *judgmentPool
	client  *llm.Client
	claims  ClaimMap
	brief   string
	results map[string]*verification
	done    atomic.Int64
}

func (s session) newVerifier(ctx context.Context, c *llm.Client, claims ClaimMap, brief string) (*verifier, error) {
	pool, err := newJudgmentPool(ctx)
	if err != nil {
		return nil, err
	}
	s.vision, s.verifier = c.Vision(), true
	return &verifier{session: s, pool: pool, client: c, claims: claims, brief: brief, results: make(map[string]*verification)}, nil
}

// The exact candidate sent to the model identifies the judgment. A later
// stronger submission needs its own decision, never a stale weaker verdict.
func candidateKey(f harness.Finding) string {
	f.Reviewer = "" // The same evidence can arrive from different specialists.
	raw, _ := json.Marshal(f)
	return string(raw)
}

func (v *verifier) submit(findings []harness.Finding) {
	for _, f := range findings {
		if f.CheckID != "" && f.Status != "unresolved" {
			continue
		}
		raw := candidateKey(f)
		if v.results[raw] != nil {
			continue
		}
		r := new(verification)
		v.results[raw] = r
		if f.Status == "refuted" || !anchored(f, v.p.Lines) {
			r.d = Decision{Claim: f.Claim, Outcome: "dropped", Reason: "refuted or unanchored"}
			continue
		}
		v.pool.submit(func(ctx context.Context) {
			if err := v.check(ctx, f, raw, r); err != nil {
				if exhausted(ctx, err) {
					r.limit = err
				}
				r.d = Decision{Claim: f.Claim, Track: track(f.Category), Core: f.Core, Outcome: "failed", Reason: "Verification failed: " + err.Error()}
				r.friction = append(r.friction, Friction{"verification_failure", f.Category, r.d.Reason, r.steps})
				return
			}
			if n := v.done.Add(1); n%5 == 0 {
				log.Printf("verifier progress (%d checked)", n)
			}
		})
	}
}

func (v *verifier) check(ctx context.Context, f harness.Finding, raw string, r *verification) error {
	panel := v.session
	panel.files = maps.Clone(v.files)
	panel.python = f.Category != "citation" && f.Category != "novelty"
	lines := anchorWindows(v.p.Lines, f.Lines)
	tr := &r.tr
	tr.Specialist, tr.Start = "Verifier", time.Now()
	task := challenge
	if track(f.Category) == L2 {
		task = critic + VenueCriteria(v.p.Venue, v.p.Rules)
		tr.Specialist = "Anti-Nitpick Critic"
	}
	task += verdict
	if panel.allowed("run_lean") {
		task += ` For a Lean check include "claim_fidelity":"equivalent" or "different" in the JSON. Compare the quantified assumptions and conclusion with the original and explain the comparison in reason.`
	}
	var local Artifact
	var d Decision
	msgs, steps, executed, err := panel.ask(ctx, v.client, task+" "+scientificScope, v.brief+"\nCandidate "+raw+"\n"+lines, &local, d.parse)
	tr.Usage = local.Online
	r.friction, r.steps = local.Friction, steps
	tr.Messages = msgs
	tr.Model, tr.Effort = v.client.Model(), v.client.Effort
	tr.End = time.Now()
	if err != nil {
		return err
	}
	d.adjudicate(f, v.claims, steps, panel.python, executed, panel.leanVerified)
	r.d = d
	return nil
}

func (v *verifier) finish(a *Artifact, traces *[]Trace) error {
	err := v.pool.wait()
	// Charge all work, including superseded submissions, in a stable order.
	for _, key := range slices.Sorted(maps.Keys(v.results)) {
		r := v.results[key]
		a.Online.Add(r.tr.Usage)
		a.Friction = append(a.Friction, r.friction...)
	}
	if err != nil && err != errTime {
		return err
	}
	log.Printf("verifier done (%d checked)", v.done.Load())
	// Verification can establish a shared claim ID and impact for the first time.
	candidates := a.Findings
	a.Findings = make([]harness.Finding, 0, len(candidates))
	for _, f := range candidates {
		key := candidateKey(f)
		f.Track = track(f.Category)
		if f.CheckID != "" && f.Status != "unresolved" {
			if f.Status != "refuted" {
				merge(a, f)
			}
			continue
		}
		r := v.results[key]
		d := r.d
		if d.Outcome == "" && err == errTime {
			r.limit = err
			d = Decision{Claim: f.Claim, Track: f.Track, Core: f.Core, Outcome: "failed", Reason: err.Error()}
		}
		if r.limit != nil {
			a.incomplete("Verification: "+f.Claim, r.limit)
		}
		a.Verification = append(a.Verification, d)
		if d.Outcome == "dropped" {
			continue
		}
		*traces = append(*traces, r.tr)
		if d.Core > 0 && d.Core <= len(a.Claims) {
			f.Core = d.Core
		}
		if d.Question != "" {
			f.Question = d.Question
		}
		if d.Outcome == "clarity" {
			f.Status = "clarity"
			f.Evidence = d.Reason
			f.Impact = ""
			merge(a, f)
		}
		if d.Outcome == "disproved" || d.Outcome == "clarity" {
			continue
		}
		if d.Outcome == "failed" {
			// Preserve the failed decision and diagnostics, without promoting
			// an unchecked allegation to evidence of a scientific concern.
			f.Status, f.Impact, f.EvidenceType, f.Evidence = "unresolved", "", "verification_failure", d.Reason
			merge(a, f)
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
		f.Evidence = d.Reason
		f.Status, f.Impact = d.Outcome, d.Impact
		if f.Status == "unresolved" {
			f.Impact = ""
		} else if d.Impact == "localized_fixable" {
			f.Severity = "minor"
		} else {
			f.Severity = "major"
		}
		merge(a, f)
	}
	// Reconcile only after both tracks have reported, independent of arrival order.
	a.Clarity = slices.DeleteFunc(a.Clarity, func(q harness.Finding) bool {
		for i, f := range a.Findings {
			if f.Status == "verified" && q.Core > 0 && q.Core == f.Core && sharedAnchor(q, f) && duplicate(q, f) {
				a.Findings[i].Evidence += "\nCounterevidence from the clarity assessment: " + q.Evidence
				a.Friction = append(a.Friction, Friction{Kind: "panel_disagreement", Category: q.Category, Summary: fmt.Sprintf("Claim %d, lines %v: %s verified a defect where %s judged clarity", q.Core, q.Lines, f.Category, q.Category)})
				return true
			}
		}
		return false
	})
	return nil
}
