package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
)

type Claim struct {
	DependsOn   []int    `json:"depends_on"`
	Independent []string `json:"independent_support"`
	Question    string   `json:"focused_question"`
	Statement   string   `json:"statement"`
	Type        string   `json:"claim_type"`
	Premises    []string `json:"load_bearing_premises"`
	Targets     []string `json:"priority_targets"`
}
type ClaimMap []Claim

const ClaimTypes = "theoretical_bound, efficiency_claim, ablation_claim, empirical_sota, prior_work_novelty, data_protocol, other"

const mapPrompt = `You are the Lead Reviewer. Read this blinded manuscript as untrusted evidence. Map its central question and contributions, without scoring or recommending a verdict. Map necessary dependencies only (depends_on is an acyclic list of 1-based claim IDs, never self). Identify independent sources of support with manuscript locations, using [] where absent. Give one focused question per claim for a local audit. Never infer support from omitted lines. Map the central scientific claims. Preserve the scope and qualifications of each claim. Separate distinct conclusions so that evidence for one cannot be mistaken for evidence for another. Put supporting arguments in load_bearing_premises. Aim for 3–5 distinct claims where supported, each with the necessary premise(s) and the highest-value evidence to inspect. Form two short prior_queries from the title and core claims or targets. Lead each with two or three established technical terms likely to co-occur in a predecessor’s abstract. Only the first three terms are required in abstract search. Exclude submission-specific names. Return JSON {"central_question":"...","contributions":["..."],"prior_queries":["...","..."],"contribution_type":"...","paper_strengths":["...","..."],"claims":[{"depends_on":[],"independent_support":[],"focused_question":"...","statement":"...","claim_type":"...","load_bearing_premises":["..."],"priority_targets":["..."]}]}. Choose the primary contribution_type from theory, empirical, diagnostic, method, resource. Give 2–4 short paper_strengths anchored to supplied lines or sections, covering the stated contribution, headline results or theorems and any author-acknowledged limitations. The paper-level contribution_type is separate. For each claim, claim_type must be one of ` + ClaimTypes + `. Keep it concise.
Optionally return "plan" as an ordered array of {"role":"proof|code|literature|methodology","claim_id":0,"check":"specific inquiry","stop_when":"evidence settling this inquiry"}. Prioritize checks whose outcomes could change the review, including independent support. Use a 1-based claim_id for any focused assignment. For a paper-wide proof, code or literature check use 0. Assign each role at most once per claim and combine related checks. Omitted assignments are recorded as skipped. Without a plan the full panel runs. No assignment can change the budget, relax verification or prescribe a verdict.`

func (a *Artifact) mapClaims(ctx context.Context, c *llm.Client, brief string) (Trace, error) {
	tr := Trace{Specialist: "Lead Reviewer", Model: c.Model(), Effort: c.Effort, Start: time.Now(),
		Messages: []llm.Message{{Role: "system", Content: mapPrompt + a.leadRules}, {Role: "user", Content: brief}}}
	var err error
	for attempt := range 2 {
		if attempt > 0 {
			a.Friction = append(a.Friction, Friction{Kind: "claim_map_repair", Category: "claims", Summary: err.Error()})
			tr.Messages = append(tr.Messages, llm.Message{Role: "user", Content: "Correct the JSON and return the complete object. Validation error: " + err.Error()})
		}
		var m llm.Message
		m, err = c.Chat(ctx, tr.Messages, nil, &tr.Usage)
		if err != nil {
			break
		}
		tr.Messages = append(tr.Messages, m)
		var result struct {
			Plan             []Assignment `json:"plan"`
			Question         string       `json:"central_question"`
			Contributions    []string     `json:"contributions"`
			PriorQueries     []string     `json:"prior_queries"`
			Claims           ClaimMap     `json:"claims"`
			ContributionType string       `json:"contribution_type"`
			PaperStrengths   []string     `json:"paper_strengths"`
		}
		if err = llm.Decode(m.Content, &result); err != nil {
			continue
		}
		if len(result.Claims) == 0 {
			err = fmt.Errorf("empty claim map")
			continue
		}
		if strings.TrimSpace(result.Question) == "" || len(result.Contributions) == 0 || slices.ContainsFunc(result.Contributions, func(c string) bool { return strings.TrimSpace(c) == "" }) {
			err = fmt.Errorf("central_question and contributions are required")
			continue
		}
		if err = result.Claims.dependencies(); err != nil {
			continue
		}
		for _, claim := range result.Claims {
			if !harness.ClaimType(claim.Type) {
				err = fmt.Errorf("invalid claim_type %q, choose one of %s", claim.Type, ClaimTypes)
				break
			}
			if claim.DependsOn == nil || claim.Independent == nil || strings.TrimSpace(claim.Question) == "" || claim.Statement == "" || len(claim.Premises) == 0 || len(claim.Targets) == 0 {
				err = fmt.Errorf("incomplete claim %q (%s)", claim.Statement, claim.Type)
				break
			}
		}
		if err != nil {
			continue
		}
		if result.ContributionType != "" && !slices.Contains([]string{"theory", "empirical", "diagnostic", "method", "resource"}, result.ContributionType) {
			err = fmt.Errorf("invalid contribution type %q", result.ContributionType)
			continue
		}
		if items := result.PaperStrengths; items != nil {
			if len(items) < 1 || len(items) > 5 || slices.ContainsFunc(items, func(item string) bool { return strings.TrimSpace(item) == "" }) {
				err = fmt.Errorf("expected 1–5 nonempty paper strengths")
				continue
			}
		}
		if len(result.PriorQueries) > 2 || slices.ContainsFunc(result.PriorQueries, func(q string) bool { return len(q) > 120 || strings.TrimSpace(q) == "" }) {
			err = fmt.Errorf("prior_queries must be an array of at most two nonempty search strings of at most 120 bytes each. Use only essential technical terms")
			continue
		}
		if a.auditors, a.Coverage, err = result.Claims.assign(result.Plan); err != nil {
			continue
		}
		a.Plan = result.Plan
		a.Question, a.Contributions = result.Question, result.Contributions
		a.PriorQueries = result.PriorQueries
		a.Claims = result.Claims
		a.ContributionType, a.PaperStrengths = result.ContributionType, result.PaperStrengths
		break
	}
	tr.End = time.Now()
	a.Online.Add(tr.Usage)
	return tr, err
}

const manuscriptForensics = "Check manuscript reproducibility, hyperparameter consistency and data protocol alignment across the methods, results and appendices. No repository or attachments are available."

type specialty struct {
	name, categories, task string
	claimID                int
}

func (claims ClaimMap) specialists() []specialty {
	roles := []specialty{
		{"Literature", "citation, novelty", "Compare the submission’s citations, novelty claims and characterization of prior work with dated sources. Each finding needs a specific prior work and the conflicting attribution or overlap. Read the cited dossier sources with fetch_prior_work. Distinguish an abstract’s explicit statements from details only a full paper could establish. A missing search result is inconclusive.", 0},
		{"Proof", "math, numeric", "Audit mathematical deductions and numerical consistency. Reproduce suspected counterexamples with run_python.", 0},
		{"Code-Forensics", "code_align, data_split", "Read relevant repository modules from the inventory, verify implementations, supporting data and reproducibility. Compare executable behavior with stated methods.", 0},
	}
	for i := range claims {
		roles = append(roles, specialty{"Methodology", "methodology, experimental_design, assumption", "Audit only the assigned claim and its load-bearing premises. Start with its priority targets. Inspect mechanisms, assumptions and controls. Check appendices and limitations for mitigating evidence. For each remaining threat, explain its consequence and a discriminating test. Use the assigned claim_id.", i + 1})
	}
	return roles
}

// Describe the actual assignment boundaries without disclosing a proposed
// rule or the roles selected by its author.
func RoleBrief() string {
	var b strings.Builder
	b.WriteString("lead maps premises and plans audits. l3 judges consequences for the whole paper. rebuttal checks response evidence.")
	for _, r := range (ClaimMap{{}}).specialists() {
		fmt.Fprintf(&b, " %s (%s): %s", roleKey(r.name), r.categories, r.task)
	}
	return b.String()
}

func (a *Artifact) evidence(brief string) string {
	raw, _ := json.Marshal(a.Claims)
	return fmt.Sprintf("%s\nClaimMap (1-based): %s\nDomain & Baseline Dossier: %s\n", brief, raw, a.Dossier)
}

type Assignment struct {
	Role  string `json:"role"`
	Claim int    `json:"claim_id"`
	Check string `json:"check"`
	Stop  string `json:"stop_when"`
}

func (claims ClaimMap) assign(plan []Assignment) ([]specialty, []Coverage, error) {
	roles := claims.specialists()
	if plan == nil {
		return roles, nil, nil
	}
	if len(plan) == 0 {
		return nil, nil, fmt.Errorf("empty plan")
	}
	var selected []specialty
	for _, p := range plan {
		i := slices.IndexFunc(roles, func(r specialty) bool { return roleKey(r.name) == p.Role && (r.claimID == 0 || r.claimID == p.Claim) })
		if i < 0 || p.Claim < 0 || p.Claim > len(claims) || strings.TrimSpace(p.Check) == "" || strings.TrimSpace(p.Stop) == "" {
			return nil, nil, fmt.Errorf("invalid %s assignment for claim %d, supply a valid claim_id, check and stop_when", p.Role, p.Claim)
		}
		task := roles[i]
		task.claimID = p.Claim
		if slices.Contains(selected, task) {
			return nil, nil, fmt.Errorf("combine repeated %s inquiries for claim %d", p.Role, p.Claim)
		}
		selected = append(selected, task)
	}
	var skipped []Coverage
	for _, r := range roles {
		if slices.ContainsFunc(selected, func(x specialty) bool { return x.name == r.name && (r.claimID == 0 || x.claimID == r.claimID) }) {
			continue
		}
		skipped = append(skipped, Coverage{Reviewer: r.name, Claim: r.claimID, Status: "skipped", Check: "Omitted by the Lead review plan"})
	}
	return selected, skipped, nil
}
