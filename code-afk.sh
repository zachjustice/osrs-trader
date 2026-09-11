#!/usr/bin/env bash
# Run one self-contained plan task per unattended agent iteration.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./code-afk.sh <iterations> [plan-file-or-directory] [--tool claude|codex] [--model MODEL] [--effort LEVEL]

Run an agent repeatedly against this repository's Markdown plans. The optional
plan source defaults to plans/. Pass one plan file to keep the run focused:

  ./code-afk.sh 5 --tool codex
  ./code-afk.sh 3 plans/done/2026_08_30-test-backtest-unresolved-inventory.md --tool codex
  ./code-afk.sh 5 --tool claude --model sonnet --effort high
  ./code-afk.sh 5 --tool codex --model gpt-5-codex --effort high

--model and --effort are passed through to the selected tool (claude's
--model/--effort flags, or codex's -m/--model and
-c model_reasoning_effort=<LEVEL>). Both are optional; omit them to use the
tool's own default.

Each iteration may complete and commit one task only. The agent stops the loop
when the selected plan source has no actionable work or it cannot proceed.
EOF
}

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TOOL="claude"
MODEL=""
EFFORT=""
POSITIONAL=()

while [[ $# -gt 0 ]]; do
  case "$1" in
    --tool)
      [[ $# -ge 2 ]] || { echo "Error: --tool requires a value." >&2; exit 1; }
      TOOL="$2"
      shift 2
      ;;
    --model)
      [[ $# -ge 2 ]] || { echo "Error: --model requires a value." >&2; exit 1; }
      MODEL="$2"
      shift 2
      ;;
    --effort)
      [[ $# -ge 2 ]] || { echo "Error: --effort requires a value." >&2; exit 1; }
      EFFORT="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --*)
      echo "Error: unknown option: $1" >&2
      usage >&2
      exit 1
      ;;
    *)
      POSITIONAL+=("$1")
      shift
      ;;
  esac
done

[[ ${#POSITIONAL[@]} -ge 1 && ${#POSITIONAL[@]} -le 2 ]] || {
  usage >&2
  exit 1
}

ITERATIONS="${POSITIONAL[0]}"
PLAN_SOURCE="${POSITIONAL[1]:-$ROOT_DIR/plans}"

[[ "$ITERATIONS" =~ ^[1-9][0-9]*$ ]] || {
  echo "Error: iterations must be a positive integer." >&2
  exit 1
}

[[ "$TOOL" == "claude" || "$TOOL" == "codex" ]] || {
  echo "Error: --tool must be one of: claude, codex" >&2
  exit 1
}

if [[ -d "$PLAN_SOURCE" ]]; then
  PLAN_SOURCE="$(cd "$PLAN_SOURCE" && pwd)"
elif [[ -f "$PLAN_SOURCE" ]]; then
  PLAN_SOURCE="$(cd "$(dirname "$PLAN_SOURCE")" && pwd)/$(basename "$PLAN_SOURCE")"
else
  echo "Error: plan source does not exist: $PLAN_SOURCE" >&2
  exit 1
fi

command -v "$TOOL" >/dev/null 2>&1 || {
  echo "Error: $TOOL is not installed or is not on PATH." >&2
  exit 1
}

TASK_PROMPT="Read AGENTS.md, docs/model.md, and the relevant ADRs before making changes. The task source is: $PLAN_SOURCE

1. Inspect the selected plan source. Treat plans/*-log.md as a progress log.
2. Choose the highest-priority task described by the selected plan source and implement only that one task. Do not work outside its stated scope.
3. Preserve unrelated work already in the working tree. Follow the repository's testing and documentation conventions, and run the relevant verification.
4. Update the selected plan's status or its existing companion *-log.md with the decision and verification evidence.
5. Commit only the changes for this one completed task.

If there is no actionable task left in the selected plan source, output <promise>STOP</promise>.
If you are blocked and cannot safely unblock yourself, state the blocker in the relevant plan or its existing companion log, then output <promise>STOP</promise>."

run_claude() {
  local args=(--permission-mode acceptEdits)
  [[ -n "$MODEL" ]] && args+=(--model "$MODEL")
  [[ -n "$EFFORT" ]] && args+=(--effort "$EFFORT")
  claude "${args[@]}" -p "$TASK_PROMPT"
}

run_codex() {
  local args=(--cd "$ROOT_DIR" --approve-for-me)
  [[ -n "$MODEL" ]] && args+=(--model "$MODEL")
  [[ -n "$EFFORT" ]] && args+=(-c "model_reasoning_effort=\"$EFFORT\"")
  codex exec "${args[@]}" "$TASK_PROMPT"
}

echo "Running $ITERATIONS iteration(s) with $TOOL against $PLAN_SOURCE..."

for ((i = 1; i <= ITERATIONS; i++)); do
  echo
  echo "=== Iteration $i / $ITERATIONS ($TOOL) ==="

  case "$TOOL" in
    claude) result="$(run_claude)" ;;
    codex) result="$(run_codex)" ;;
  esac

  echo "$result"

  if [[ "$result" == *"<promise>STOP</promise>"* ]]; then
    echo "Stopping after $i iteration(s)."
    exit 0
  fi
done

echo "Completed all $ITERATIONS iteration(s)."
