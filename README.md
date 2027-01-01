<p align="center">
  <img src="assets/logo.png" width="128" alt="M-Croche logo — Jean Dulac (1912) caricature of Claude Debussy" />
</p>

<h1 align="center">M-Croche</h1>

<p align="center">
  <strong>Gated Self-Evolution for Scientific Peer Review</strong><br/>
  <em>Named after Claude Debussy's famously independent critic alter ego, Monsieur Croche.</em>
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-blue.svg" alt="License: Apache-2.0" /></a>
  <img src="https://img.shields.io/badge/Go-1.24%20stdlib--only-00ADD8.svg" alt="Go 1.24 stdlib-only" />
</p>

M-Croche is a Go (standard-library-only) framework for automated scientific peer review that tests whether a fixed-weight LLM reviewer can improve across submissions by evolving two external, versioned artifacts under an independent adoption gate:

- **Field Graph (`graph/`)**: a time-stamped graph linking scientific claims to prior work and their stated assumptions, queried strictly with `source_date <= submission_date`.
- **Review Harness (`versions/vN/`)**: a versioned bundle of deterministic Python forensic checks (executed inside an OS sandbox) and targeted LLM review rules, managed by a per-check ledger.

Every proposed update must pass an independent **gate** before it is promoted to `v(t+1)`. Evaluation labels and scores remain strictly isolated from all reviewing and evolving agents.

---

## Architecture

![M-Croche Architecture](assets/architecture.png)

- **Panel A — Single-Submission L1/L2/L3 Review Pipeline:** Blind ingestion (raw `.tex`/PDF + `code/` + deterministic seed checks) feeds `ClaimMap` in parallel with temporally filtered prior-work discovery (`pub_date < sub_date`). `Historian & Baseline Scout` mounts dated priors into a `Domain & Baseline Dossier` and line-anchored `Comparisons`. Three L1 specialists (`Proof`, `Code-Forensics`, `Literature`) and $K$ claim-sharded L2 `Methodology` auditors stream candidates into a 12-way verification pool (`Track A: Skeptical Verifier` + `Track B: Anti-Nitpick Critic`), followed by an `L3 Synthesis` verdict with read-only manuscript inspection and validated evidence citations.
- **Panel B — Dual-Loop Gated Self-Evolution:** The **Fast Loop** learns per submission from sanitized observable process friction (`evolve.Sanitize`) without expert labels; the **Slow Loop** incorporates periodic blind expert audits and `check_ledger.json` false-alarm tracking. Both loops promote updates through the same multi-axis adoption gate, while `internal/eval` remains physically isolated behind a static one-way import barrier.

---

## Core Components

- **Full-Manuscript Ingestion (`internal/paper/`)**: Prefers raw recursive LaTeX (`.tex` root with `\documentclass`) alongside companion PDF manuscripts, multi-file code repositories, and supplementary attachments. Performs double-blind author redaction, CTM-aware PDF hidden-text scanning, vector curve extraction, figure/page rendering via `pdftoppm`, and section/reference indexing.
- **Seed Forensic Plugins (`checks/v0/`)**: Four built-in deterministic Python plugins executed over a JSON subprocess ABI inside an OS sandbox (`sandbox-exec` on macOS, `bwrap` on Linux, read-only and network-disabled):
  - `invalid-probability` — flags out-of-range probabilities and invalid distributions
  - `paperconan` — detects copied, linearly scaled, or anomalous numeric table columns
  - `refchecker` — checks extracted references against temporally filtered OpenAlex + Crossref records (including dated retractions)
  - `rngdetect` — detects pseudorandom synthetic numeric sequences
- **Multi-Agent L1/L2/L3 Review & Verification (`internal/review/`)**: Maps core claims (`ClaimMap`), discovers dated external abstracts (`OpenAlex`, `Crossref`, `arXiv` under `pub_date < sub_date`), runs `Historian & Baseline Scout`, dispatches three L1 forensic specialists (`Proof`, `Code-Forensics`, `Literature`) plus $K$ claim-sharded L2 `Methodology` auditors with sandboxed `run_python`/`run_lean`, PDF vector/page tools, and git-history inspection, streams candidates into a 12-way `Skeptical Verifier` + `Anti-Nitpick Critic` pool with three-tier impact (`fatal` / `substantive` / `localized_fixable`), and renders a whitelist-checked `L3 Synthesis` verdict.
- **Gated Evolution & Maintenance (`internal/evolve/`, `internal/gate/`)**:
  - Strips paper-specific identifiers and literals before evolution (`evolve.Sanitize`).
  - Literature can propose a new grounded comparison. L3 can cite a reusable capability gap or judgment correction. Routine reviews need no Evolver call. Independent expert audits and maintenance can still trigger changes.
  - Compares the active and proposed reviewers anonymously on an independent target and close exception. A change needs demonstrated benefit, preserved contracts and no material loss. The gate defers incomplete comparisons. Repairs reuse identical parent work on the frozen panel.
  - Tracks per-check triggers, skips, hits, errors, runtime, and expert-overturned false alarms in `check_ledger.json`, allowing maintenance edits to narrow, demote, or retire checks and rules.
- **Isolated Evaluation (`internal/eval/`)**: Static one-way dependency isolation—no package outside `cmd/m-croche` imports `internal/eval`. Computes precision, recall, false-alarm rate, forgetting rate, 95% bootstrap intervals, and separate online / offline / audit token and USD costs.

---

## Requirements

- **Go 1.24+** (zero third-party Go modules)
- **Python 3.9+** (for deterministic check plugins and `run_python`)
- **Poppler** (`pdftotext`, `pdftoppm`) for default PDF ingestion and figure rendering (optional higher-fidelity converters: `pymupdf4llm`, `marker_single`, `mineru`)
- **OS Sandbox**: macOS `sandbox-exec` (built-in) or Linux `bwrap` (`bubblewrap`)

---

## Build & Configuration

```bash
CGO_ENABLED=0 go build -o .local/bin/m-croche ./cmd/m-croche
```

Configure an OpenAI-compatible endpoint via `~/.config/m-croche/endpoints.json`:

```json
{
  "my-model": {
    "endpoint": "https://api.example.com/v1",
    "model": "model-id",
    "key_env": "MCROCHE_API_KEY",
    "vision": true,
    "input_usd_per_million": 0.5,
    "output_usd_per_million": 2.0
  }
}
```

Alternatively, set `MCROCHE_API_BASE` and `MCROCHE_API_KEY` directly in the environment.

---

## CLI Usage

```bash
# Review a single paper directory (manuscript.pdf or manuscript.md + paper.json + optional code/)
.local/bin/m-croche review --paper testdata/real_smoke/a --out runs/single --reviewer-model my-model

# Run a chronological stream with gated self-evolution (resumable from checkpoint)
.local/bin/m-croche stream \
  --papers testdata/real_smoke \
  --out runs/full \
  --reviewer-model my-model \
  --evolver-model my-model \
  --block-size 1 \
  --vision=auto

# Ablation and cross-model transfer controls on `stream`
#   --no-evolve           keep seed harness v0 frozen
#   --no-gate             skip adoption gate (sandbox and input validation remain enforced)
#   --graph-only          update only verified FieldGraph edges
#   --harness-only        update only harness checks and rules
#   --from-version <dir>  initialize v0 from an existing published version directory

# Render a frozen review.json into a human-readable Markdown report for editors
.local/bin/m-croche render --review runs/full/reviews/001-adam/review.json --out runs/full/adam_report.md

# Sample random and disputed reviews for the Slow Loop audit queue
.local/bin/m-croche sample --run runs/full --out runs/full/audit_queue.json --random 1 --disputed 1

# Apply sanitized expert audit corrections and update check false-alarm counts
.local/bin/m-croche audit --run runs/full --expert testdata/stage2_audit.json --reviewer-model my-model --evolver-model my-model

# Score a run or compare multiple arms on identical paper sequences
.local/bin/m-croche eval --run runs/full --labels testdata/real_labels.json
.local/bin/m-croche eval --compare runs/frozen,runs/full,runs/ungated --labels testdata/stage2_labels.json
```

---

## Whole-paper review

The Lead Reviewer maps contributions and dependencies from the blinded manuscript. The review records omitted line ranges, specialist coverage and anchored support. L3 can inspect manuscript text for up to three tool rounds by default. It cites what each major finding weakens and what survives. Newly raised objections remain unresolved.

A specialist reports a calculation as an observation and explains how the measurement compares with the manuscript’s prediction. When there are observations, L3 compares them in one call using the passages, code and actual outputs. This call uses the ordinary budget and leaves the final synthesis reserve intact. Only a reproduction within the tested scope earns independent confirmation. The review keeps counterevidence and uninformative observations with L3’s reasoning.

L3 explains which conclusions the panel tested and whether unfinished work could change the recommendation. Missing experiments limit what the submitted paper establishes. When the panel has left decisive work undone, the partial review retains that explanation and has no verdict.

Use `--l3-field-graph` with `review` or `stream` to include up to three relevant, verified relations from the run’s graph. Both papers, the quote source and the edge recording must predate submission. Each graph-based novelty judgment cites a dated relation. Without eligible edges the ordinary historian comparisons are unchanged.

## Review and update budgets

Pass `--budget budget.yaml` to `review` or `stream`. Each new paper starts a fresh account. Without the flag, the existing role and process limits apply with no shared dollar or wall-time cap. The accepted YAML subset requires all fields below, two-space nesting and plain nonnegative decimal numbers. Only costs accept fractions.

```yaml
max_cost_usd: 3.00
max_wall_time_seconds: 1200
max_concurrent_calls: 8
synthesis_reserve:
  cost_usd: 0.45
  seconds: 120
max_tool_rounds:
  proof: 20
  methodology: 10
  verifier: 10
  synthesis: 3
```

All budgeted endpoints need positive input and output prices when budgeting. Each request, including retries, reserves an estimate based on serialized bytes divided by three and the full completion cap. The account settles at the provider's reported cost or reported tokens times configured prices. HTTP 200 responses without usable usage retain their estimate. Rejected requests without reported usage release it. Actual charges can exceed an estimate. The limit governs dispatch and cannot cap a provider's invoice.

Within a review, only L3 can use the reserved time and money. Before inspecting the manuscript, L3 budgets for the next response including the expanded conversation. It keeps at least half the remaining time and the configured reserve window for the final response.

Each offline update has a separate account covering proposal generation, independent test construction, replay, judgment and one possible repair. It defaults to the paper limits. To set different update limits, append this optional block to the same file.

```yaml
update:
  max_cost_usd: 5.00
  max_wall_time_seconds: 900
```

Both update limits must exceed the corresponding `synthesis_reserve`, which protects comparison judgment in the update account. Each replay also observes the same per-paper limits. Gate artifacts record actual usage, parent usage saved by reuse and the original duration of that reused work.

A stream records an explicit withheld verdict as an outcome. Failed syntheses stay under `partial/`. Changing the budget or graph setting requires a new `--out` directory.

---

## Repository Layout

```text
cmd/m-croche/          CLI entrypoint (review, stream, gate, eval, audit, render, sample)
checks/v0/           Embedded seed deterministic Python plugins
internal/
  paper/             PDF/Markdown ingestion, figure rendering, section & reference indexing
  sandbox/           OS process sandbox (macOS sandbox-exec, Linux bwrap) & safe code inspection
  graph/             Temporal FieldGraph + OpenAlex / Crossref cutoff-filtered search
  harness/           Versioned check/rule manifests, digests, publishing, instruction routing
  review/            Concurrent specialist panel, tools, bibliography grounding, skeptical verifier
  evolve/            Diagnostic sanitization, Fast Loop proposal routing, ledger maintenance
  gate/              Contract checks and anonymous comparison of benefit and regression
  loop/              Resumable chronological stream orchestrator and Slow Loop audit runner
  llm/               OpenAI-compatible client, multimodal payloads, retries, cost accounting
  eval/              Isolated offline evaluator and multi-arm comparison tables
  store/             Atomic JSON/file persistence
benchmarks/adapters/ Benchmark conversion utilities
testdata/            Stage 1, Stage 2, and real full-length paper smoke suites
```

---

## Verification

```bash
gofmt -l .
go vet ./...
go test -count=1 -race ./...
CGO_ENABLED=0 go build -o .local/bin/m-croche ./cmd/m-croche

# Verify zero third-party Go modules and one-way evaluator isolation
go list -m all
go list -f '{{.Imports}}' ./internal/eval
```

---

## Contributing

Enable the version-controlled Git hooks once per clone from the repository root.

```sh
git config --local core.hooksPath .githooks
```

Work on a feature branch, push it, and open a pull request targeting `main`.
The [pre-push hook](.githooks/pre-push) rejects the entire push if any update
targets `refs/heads/main` on any remote, including force pushes and deletions.
This protection runs locally in clones with the hook enabled.

---

## License

Licensed under the [Apache License, Version 2.0](LICENSE).

Logo emblem adapted from Jean Dulac, *Caricature de Debussy* (1912), Public Domain via Wikimedia Commons.
