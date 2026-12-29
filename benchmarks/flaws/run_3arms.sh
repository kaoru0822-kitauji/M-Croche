#!/usr/bin/env bash
set -euo pipefail

# Launch 3 parallel M-Croche arms (frozen, gated, ungated) in tmux with automatic
# checkpoint resume on transient upstream errors (e.g., HTTP 503).

EFFORT=high
OFFLINE=""
positionals=()
while (( $# )); do
  case "$1" in
    --reasoning-effort) EFFORT="${2:?missing effort}"; shift ;;
    --reasoning-effort=*) EFFORT="${1#*=}" ;;
    --offline) OFFLINE=--offline ;;
    --*) echo "unknown flag $1" >&2; exit 2 ;;
    *) positionals+=("$1") ;;
  esac
  shift
done
case "$EFFORT" in
  low|medium|high) ;;
  *) echo "expected low, medium or high effort" >&2; exit 2 ;;
esac
set -- "${positionals[@]}"
if (( $# < 2 || $# > 5 )); then
  echo "usage: run_3arms.sh <papers_dir> <out_root> [model] [block_size] [session] [--reasoning-effort low|medium|high] [--offline]" >&2
  exit 2
fi
PAPERS_DIR="$1"
OUT_ROOT="$2"
MODEL="${3:-minimax-m4}"
BLOCK_SIZE="${4:-5}"
SESSION="${5:-m-croche-flaws-100}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BIN="${REPO_ROOT}/.local/bin/m-croche"

if [[ ! -x "${BIN}" ]]; then
  echo "missing binary ${BIN}; build it first" >&2
  exit 1
fi

mkdir -p "${OUT_ROOT}"

make_arm_script() {
  local arm="$1"
  local extra_flags="$2"
  local script="${OUT_ROOT}/run_${arm}.sh"
  cat > "${script}" <<EOF
#!/usr/bin/env bash
set -u
export PATH="/usr/local/go/bin:\${PATH}"
ARM_OUT="${OUT_ROOT}/${arm}"
mkdir -p "\${ARM_OUT}"
LOG="\${ARM_OUT}/runner.log"
MAX_RETRIES=60
ATTEMPT=0
while (( ATTEMPT < MAX_RETRIES )); do
  ATTEMPT=\$((ATTEMPT + 1))
  echo "[\$(date -u +%FT%TZ)] arm=${arm} attempt=\${ATTEMPT} starting" | tee -a "\${LOG}"
  "${BIN}" stream \\
    --papers "${PAPERS_DIR}" \\
    --out "\${ARM_OUT}" \\
    --reviewer-model "${MODEL}" \\
    --evolver-model "${MODEL}" \\
    --block-size "${BLOCK_SIZE}" \\
    --vision=auto --reasoning-effort "${EFFORT}" ${OFFLINE} \\
    ${extra_flags} 2>&1 | tee -a "\${LOG}"
  RC=\${PIPESTATUS[0]}
  if [[ "\${RC}" -eq 0 ]]; then
    echo "[\$(date -u +%FT%TZ)] arm=${arm} COMPLETED cleanly" | tee -a "\${LOG}"
    exit 0
  fi
  echo "[\$(date -u +%FT%TZ)] arm=${arm} exited rc=\${RC}; retrying from checkpoint in 15s" | tee -a "\${LOG}"
  sleep 15
done
echo "[\$(date -u +%FT%TZ)] arm=${arm} reached max retries (\${MAX_RETRIES})" | tee -a "\${LOG}"
exit 1
EOF
  chmod +x "${script}"
}

make_arm_script "frozen" "--no-evolve"
make_arm_script "gated" ""
make_arm_script "ungated" "--no-gate"

if tmux has-session -t "${SESSION}" 2>/dev/null; then
  echo "tmux session ${SESSION} already exists" >&2
  exit 1
fi

tmux new-session -d -s "${SESSION}" -n "frozen" "${OUT_ROOT}/run_frozen.sh"
tmux new-window -t "${SESSION}" -n "gated" "${OUT_ROOT}/run_gated.sh"
tmux new-window -t "${SESSION}" -n "ungated" "${OUT_ROOT}/run_ungated.sh"

echo "Launched tmux session '${SESSION}' with 3 arms (frozen, gated, ungated) under ${OUT_ROOT}"
tmux list-windows -t "${SESSION}"
