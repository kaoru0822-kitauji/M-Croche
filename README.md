# M-Croche

**Gated Self-Evolution for Scientific Peer Review**

M-Croche is a Go (standard-library-only) framework for automated scientific peer review that tests whether a fixed-weight LLM reviewer can improve across submissions by evolving two external, versioned artifacts under an independent adoption gate:

- **Field Graph (`graph/`)**: a time-stamped graph linking scientific claims to prior work and their stated assumptions, queried strictly with `source_date <= submission_date`.
- **Review Harness (`versions/vN/`)**: a versioned bundle of deterministic Python forensic checks (executed inside an OS sandbox) and targeted LLM review rules, managed by a per-check ledger.

Every proposed update must pass an independent **gate** before it is promoted to `v(t+1)`. Evaluation labels and scores remain strictly isolated from all reviewing and evolving agents.

---

## Architecture

### Fast Loop — Per-Submission Self-Evolution (No Expert Required)

```mermaid
flowchart TD
    IN["Input: New paper — manuscript, code, and venue review criteria"]
    OUT["Output: Paper review — findings, supporting evidence, and unresolved questions"]
    EVAL["Independent evaluator — score once and keep scores hidden from agents"]

    subgraph FAST["Fast loop · No expert required"]
        S1["1. Review the paper — use v_t to find prior work and check main claims"]
        S2["2. Verify each concern — read sources, check proofs, inspect figures, or rerun code"]
        S3{"3. Update? — observable friction or missing prior work / check?"}
        S4A["4a. Update the field graph — link a claim to an earlier result and record its assumptions"]
        S4B["4b. Evolve the harness — route to deterministic_code, llm_rule, or none"]
        S5{"5. Gate — do new and old tests pass?"}
        S6["6. Adopt the update — use v_t+1 and keep v_t as backup"]

        S1 --> S2 --> S3
        S3 -- "No: use v_t on next paper" --> S1
        S3 -- "Yes: missing prior work" --> S4A
        S3 -- "Yes: missing check" --> S4B
        S4A --> S5
        S4B --> S5
        S5 -- "No: retry once, then keep v_t" --> S1
        S5 -- "Yes" --> S6
        S6 -- "Next paper: use v_t+1" --> S1
    end

    IN --> S1
    S2 --> OUT --> EVAL
```

### Slow Loop — Periodic Expert Audits

```mermaid
flowchart TD
    AIN["Input: Audit sample — randomly sampled papers and disputed reviews"]
    AOUT["Output: Report for the editor — confirmed errors and points of disagreement"]
    HUM["Human judgment — editors weigh novelty and scientific importance"]

    subgraph SLOW["Slow loop · Expert feedback"]
        A1["1. Review independently — experts record concerns before reading the AI report"]
        A2["2. Compare reviews — check disputed claims and venue rules"]
        A3{"3. Update? — can we verify a correction?"}
        A4A["4a. Update the field graph — add a missing paper or correct a claim"]
        A4B["4b. Evolve the harness — add a targeted rule or retire overturned checks"]
        A5{"5. Gate — does the fix apply only where needed?"}
        A6["6. Adopt the update — use v_t+1 in the fast loop and keep v_t as backup"]

        A1 --> A2 --> A3
        A3 -- "No: continue with v_t" --> A1
        A3 -- "Yes: missing evidence" --> A4A
        A3 -- "Yes: missed review step" --> A4B
        A4A --> A5
        A4B --> A5
        A5 -- "No: keep v_t" --> A1
        A5 -- "Yes" --> A6
        A6 -- "Next audit: use v_t+1" --> A1
    end

    AIN --> A1
    A2 --> AOUT -.-> HUM
```

---

## Core Components

- **Full-Manuscript Ingestion (`internal/paper/`)**: Loads Markdown or full PDF manuscripts alongside multi-file code repositories and supplementary attachments. Supports pluggable PDF converters (`pdftotext`, `pymupdf4llm`, `marker`, `mineru`), renders page figures via `pdftoppm`, and indexes sections, line anchors, and bibliography entries.
- **Seed Forensic Plugins (`checks/v0/`)**: Four built-in deterministic Python plugins executed over a JSON subprocess ABI inside an OS sandbox (`sandbox-exec` on macOS, `bwrap` on Linux, read-only and network-disabled):
  - `invalid-probability` — flags out-of-range probabilities and invalid distributions
  - `paperconan` — detects copied, linearly scaled, or anomalous numeric table columns
  - `refchecker` — checks extracted references against temporally filtered OpenAlex + Crossref records (including dated retractions)
  - `rngdetect` — detects pseudorandom synthetic numeric sequences
- **Concurrent Specialist Panel & Skeptical Verifier (`internal/review/`)**: Runs three specialists (`Literature`, `Proof`, `Code-Forensics`) concurrently with long-document navigation, multimodal `inspect_figure`, temporal `query_graph`, and sandboxed `run_python`, followed by an independent skeptical verification pass that drops unanchored or unsupported claims.
- **Gated Evolution & Maintenance (`internal/evolve/`, `internal/gate/`)**:
  - Strips paper-specific identifiers and literals before evolution (`evolve.Sanitize`).
  - Routes Fast Loop proposals by failure mechanism to `deterministic_code`, `llm_rule`, or `none`.
  - Evaluates candidates on three axes: **identity** (rejects no-op edits), **targeted** (self-contained positive / hard-negative / clean-negative cases), and **regression** (full deterministic suites for code checks; paired `v_t` vs. `v_t+1` checks on a rotating anchor set for LLM rules).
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
  gate/              Three-axis adoption gate (deterministic suites + paired LLM-rule regression)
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
