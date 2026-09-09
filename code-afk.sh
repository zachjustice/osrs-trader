#!/usr/bin/env bash
# Run one self-contained plan task per unattended agent iteration.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./code-afk.sh <iterations> [plan-file-or-directory] [--tool claude|codex|gemini]

Run an agent repeatedly against this repository's Markdown plans. The optional
plan source defaults to plans/. Pass one plan file to keep the run focused:

  ./code-afk.sh 5 --tool codex
  ./code-afk.sh 3 plans/test-backtest-unresolved-inventory.md --tool codex

Each iteration may complete and commit one task only. The agent stops the loop
when the selected plan source has no actionable work or it cannot proceed.
EOF
}

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TOOL="claude"
POSITIONAL=()

while [[ $# -gt 0 ]]; do
  case "$1" in
    --tool)
      [[ $# -ge 2 ]] || { echo "Error: --tool requires a value." >&2; exit 1; }
      TOOL="$2"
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

[[ "$TOOL" == "claude" || "$TOOL" == "codex" || "$TOOL" == "gemini" ]] || {
  echo "Error: --tool must be one of: claude, codex, gemini" >&2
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

TASK_PROMPT="Read AGENTS.md and PLAN.md before making changes. The task source is: $PLAN_SOURCE

1. Inspect the selected plan source. Treat plans/*-log.md as a progress log.
2. Choose the highest-priority task described by the selected plan source and implement only that one task. Do not work outside its stated scope.
3. Preserve unrelated work already in the working tree. Follow the repository's testing and documentation conventions, and run the relevant verification.
4. Update the selected plan's status or its existing companion *-log.md with the decision and verification evidence.
5. Commit only the changes for this one completed task.

If there is no actionable task left in the selected plan source, output <promise>STOP</promise>.
If you are blocked and cannot safely unblock yourself, state the blocker in the relevant plan or its existing companion log, then output <promise>STOP</promise>."

run_claude() {
  claude --permission-mode acceptEdits -p "$TASK_PROMPT"
}

run_codex() {
  codex exec --cd "$ROOT_DIR" --sandbox workspace-write --approve-for-me "$TASK_PROMPT"
}

run_gemini() {
  gemini --approval-mode auto_edit "$TASK_PROMPT"
}

echo "Running $ITERATIONS iteration(s) with $TOOL against $PLAN_SOURCE..."

for ((i = 1; i <= ITERATIONS; i++)); do
  echo
  echo "=== Iteration $i / $ITERATIONS ($TOOL) ==="

  case "$TOOL" in
    claude) result="$(run_claude)" ;;
    codex) result="$(run_codex)" ;;
    gemini) result="$(run_gemini)" ;;
  esac

  echo "$result"

  if [[ "$result" == *"<promise>STOP</promise>"* ]]; then
    echo "Stopping after $i iteration(s)."
    exit 0
  fi
done

echo "Completed all $ITERATIONS iteration(s)."
