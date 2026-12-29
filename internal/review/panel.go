package review

import (
	"fmt"
	"strings"

	"github.com/Mila/M-Croche/internal/llm"
)

type Panel map[string]*llm.Client

func NewPanel(spec, vision, defaultEffort string) (Panel, error) {
	p := Panel{}
	if spec == "" {
		return p, nil
	}
	for _, assignment := range strings.Split(spec, ",") {
		key, value, _ := strings.Cut(assignment, "=")
		role := roleNames[key]
		name, effort, hasEffort := strings.Cut(value, "@")
		if role == "" || name == "" || p[role] != nil || hasEffort && !llm.ValidEffort(effort) {
			return nil, fmt.Errorf("invalid panel member %q", assignment)
		}
		c, err := llm.NewReviewer(name, vision)
		if err != nil {
			return nil, err
		}
		c.Effort = defaultEffort
		if hasEffort {
			c.Effort = effort
		}
		p[role] = c
	}
	return p, nil
}

func (p Panel) member(role string, base *llm.Client) *llm.Client {
	if c := p[role]; c != nil {
		return c
	}
	if role == "Synthesis" {
		return p.member("Verifier", base)
	}
	if role == "ClaimMap" && base.Effort == "high" {
		c := *base
		c.Effort = "medium"
		return &c
	}
	return base
}

var roleNames = map[string]string{"claimmap": "ClaimMap", "proof": "Proof", "methodology": "Methodology", "code": "Code-Forensics", "literature": "Literature", "verifier": "Verifier", "synthesis": "Synthesis"}

func roleKey(role string) string {
	for k, v := range roleNames {
		if v == role {
			return k
		}
	}
	panic("unknown specialist")
}
