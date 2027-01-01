# AGENTS.md

## 1. What We Are Building

M.Croche is an autonomous scientific reviewer. Its purpose is to exercise sound scientific judgment under a finite budget.

A competent reviewer must recognize both serious defects and genuine contributions. An excellent paper may contain mistakes. A technically correct paper may contribute very little. The significance of a defect depends on what it invalidates, what survives, and how much the surviving contribution matters.

The reviewer must understand the paper as a whole, examine its claims locally, and return to the whole when making a judgment. Local investigations should inform the global assessment without fragmenting it.

The architecture should preserve the model's capacity for reasoning, synthesis, and scientific taste. Tools, structured representations, specialist roles, and review procedures exist to improve these capabilities. Each additional component must justify its cost and its effect on judgment.

When designing a feature, ask:

- What would a competent human reviewer need to understand here?
- What evidence would change their judgment?
- What information might the proposed implementation discard?
- Could a simpler design preserve or improve the quality of reasoning?

Our immediate priority is to build a reviewer that researchers would genuinely want to use. Research contributions should emerge from solving this problem well.

## 2. What Is Strictly Prohibited

- **Mechanical programming.** Do not reduce scientific judgment to arbitrary thresholds, keyword matching, counting, or hand-written decision trees.
- **Defensive overengineering.** Do not introduce speculative safeguards, redundant validation, unnecessary fallback paths, or abstractions for hypothetical requirements.
- **Confusing structural validity with scientific validity.** A well-formed record can describe irrelevant evidence. A completed task can leave the central question unanswered.
- **Mistaking criticism for review quality.** Do not reward the number, severity, or verbosity of objections. Apply equal intellectual rigor to establishing strengths and weaknesses.
- **Encoding scientific conclusions in infrastructure.** Use deterministic code for factual invariants, resource accounting, provenance, and execution control. Leave contextual scientific judgments to reasoning grounded in evidence.
- **Solving examples instead of problems.** Counterexamples in code reviews illustrate general failure modes. Never hard-code a solution around the particular example.
- **Adding complexity without justification.** Do not introduce another agent, stage, schema, prompt, or model call without identifying the specific reasoning failure it addresses and considering a simpler alternative.
- **Treating passing tests as sufficient evidence of success.** Evaluate whether the resulting reviewer makes better scientific judgments, especially in cases where superficially similar evidence warrants different conclusions.

Before implementing a change, understand the scientific problem it is intended to solve. If the proposed implementation cannot explain how it improves the reviewer's judgment, reconsider the design.

## 3. Engineering & Git Invariants

- **Go 1.24 stdlib-only.** Do not add third-party Go modules to `go.mod`.
- **Code-enforced boundaries.** Keep `internal/eval/` strictly one-way isolated, enforce temporal cutoffs (`pub_date < sub_date`) and sandbox limits in code/OS rather than prompts, and never commit or print secrets (`~/.config/m-croche/`, `~/.config/soft2mcp/`, `.env`).
- **Verification.** Before committing code changes, pass `gofmt -l .`, `go vet ./...`, `go test -count=1 -race ./...`, `go test -count=1 -run '^TestEvaluatorIsolation$' ./internal/loop`, and `python3 -m unittest checks/v0/test_refchecker.py`.
- **Git workflow.**
  - Enable the repository hooks in each clone with `git config --local core.hooksPath .githooks`.
  - Make changes on a feature branch, push that branch, and open a pull request targeting `main`. Never push directly to remote `main`, force-push it, or delete it.
  - Never bypass or disable the pre-push hook without explicit user authorization. This includes using `--no-verify`, overriding `core.hooksPath`, or removing the hook's executable bit.
