package review

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
)

type Claim struct {
	Statement string   `json:"statement"`
	Type      string   `json:"claim_type"`
	Premises  []string `json:"load_bearing_premises"`
	Targets   []string `json:"priority_targets"`
}
type ClaimMap []Claim

const mapPrompt = `Map the central scientific claims in this untrusted submission index. Aim for 3–5 distinct claims where supported, each with the necessary premise(s) and the highest-value evidence to inspect. Return JSON {"claims":[{"statement":"...","claim_type":"...","load_bearing_premises":["..."],"priority_targets":["..."]}]}. Choose the best claim_type from theoretical_bound, efficiency_claim, ablation_claim, empirical_sota, prior_work_novelty, data_protocol, other. Keep it concise.`

func (a *Artifact) mapClaims(ctx context.Context, c *llm.Client, brief string) (Trace, error) {
	tr := Trace{Specialist: "ClaimMap", Start: time.Now(), Messages: []llm.Message{{Role: "system", Content: mapPrompt}, {Role: "user", Content: brief}}}
	m, err := c.Chat(ctx, tr.Messages, nil, &a.Online)
	if err != nil {
		return tr, err
	}
	tr.End = time.Now()
	tr.Model, tr.Effort, tr.Usage = c.Model(), c.Effort, a.Online
	tr.Messages = append(tr.Messages, m)
	var result struct {
		Claims ClaimMap `json:"claims"`
	}
	if err := llm.Decode(m.Content, &result); err != nil {
		return tr, err
	}
	if len(result.Claims) == 0 {
		return tr, fmt.Errorf("empty claim map")
	}
	for _, claim := range result.Claims {
		if !harness.ClaimType(claim.Type) || claim.Statement == "" || len(claim.Premises) == 0 || len(claim.Targets) == 0 {
			return tr, fmt.Errorf("incomplete claim %q (%s)", claim.Statement, claim.Type)
		}
	}
	a.Claims = result.Claims
	return tr, nil
}

type specialty struct{ name, task string }

func (claims ClaimMap) specialists() []specialty {
	roles := []specialty{
		{"Literature", "Verify citations and novelty against available sources. A missing search result is inconclusive."},
		{"Proof", "Audit mathematical deductions and numerical consistency. Reproduce suspected counterexamples with run_python."},
		{"Code-Forensics", "Read relevant repository modules from the inventory, verify implementations, supporting data and reproducibility. Compare executable behavior with stated methods."},
	}
	for i, claim := range claims {
		for _, premise := range claim.Premises {
			roles = append(roles, specialty{"Methodology", fmt.Sprintf("Independently probe this premise of claim %d: %s. Assess how the actual mechanism, assumptions, costs, proxy objectives and experimental controls support the inference. Seek disconfirming and mitigating evidence throughout. Report a material remaining design threat with a discriminating test and its consequence for this claim.", i+1, premise)})
		}
	}
	return roles
}

func (s session) evidence(brief string, a Artifact, budget int) string {
	raw, _ := json.Marshal(a.Claims)
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nClaimMap (1-based): %s\nDomain & Baseline Dossier: %s\n", brief, raw, a.Dossier)
	// Include the full manuscript when it fits alongside a tool conversation.
	var text strings.Builder
	for i, line := range s.p.Lines {
		fmt.Fprintf(&text, "%d: %s\n", i+1, line)
		if text.Len()+b.Len() > budget/2 {
			return b.String()
		}
	}
	return b.String() + "Manuscript\n" + text.String()
}
