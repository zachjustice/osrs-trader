#!/usr/bin/env bash
# Shared runner for pr-reviewer.yml's review step and pr-fixer.yml's fix
# step (docs/agents/pr-workflow.md's Codex/Claude fallback section): runs
# Codex exactly as it ran before this script existed, and falls back to
# Claude only when Codex's own output reports its subscription usage limit
# was hit. Any other Codex failure - a real bug, a timeout, a
# schema-validation failure - is left alone and surfaces exactly as before,
# so it keeps routing to a human instead of silently retrying on a different
# model. pr-automation.mjs, review-findings.schema.json, and the PR-comment
# marker format are untouched by this: the Codex model name a marker embeds
# is treated purely as a tier token here, mapped to an equivalent Claude
# model only at the moment a fallback actually fires.
#
# usage:
#   run-agent.sh review <codex-model> <effort> <prompt-file> <findings-json-file>
#   run-agent.sh fix    <codex-model> <effort> <prompt-file> <output-text-file>
set -uo pipefail

usage() {
  cat <<'EOF' >&2
usage: run-agent.sh review <codex-model> <effort> <prompt-file> <findings-json-file>
       run-agent.sh fix    <codex-model> <effort> <prompt-file> <output-text-file>
EOF
}

if [[ $# -ne 5 ]]; then
  usage
  exit 1
fi

MODE="$1"
CODEX_MODEL="$2"
EFFORT="$3"
PROMPT_FILE="$4"
OUT_FILE="$5"

if [[ "$MODE" != "review" && "$MODE" != "fix" ]]; then
  usage
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCHEMA_FILE="$SCRIPT_DIR/review-findings.schema.json"
RUNNER_TEMP="${RUNNER_TEMP:-/tmp}"
PROVIDER_FILE="$RUNNER_TEMP/agent-provider.txt"

# Codex model -> equivalent Claude model, keyed to the same tier the
# reviewer already assigns via fixModel. Pinned versions, not aliases, so a
# Claude default changing elsewhere can't change how a PR is judged - the
# same reason pr-reviewer.yml pins gpt-5.6-sol instead of a Codex default.
claude_model_for() {
  case "$1" in
    gpt-5.6-luna) echo "claude-haiku-4-5" ;;
    gpt-5.6-terra) echo "claude-sonnet-5" ;;
    gpt-5.6-sol) echo "claude-opus-5" ;;
    *) echo "claude-sonnet-5" ;;
  esac
}

is_usage_limit_error() {
  grep -qiE "usage limit|purchase more credits|upgrade to (pro|plan)" "$1"
}

if [[ "$MODE" == "review" ]]; then
  rm -f "$OUT_FILE"
  codex exec -m "$CODEX_MODEL" \
    -c model_reasoning_effort="$EFFORT" \
    -s workspace-write \
    -c approval_policy="never" \
    --output-schema "$SCHEMA_FILE" \
    -o "$OUT_FILE" \
    - < "$PROMPT_FILE" > "$RUNNER_TEMP/codex-agent.log" 2>&1
  codex_status=$?
  cat "$RUNNER_TEMP/codex-agent.log"
  CODEX_LOG="$RUNNER_TEMP/codex-agent.log"
else
  codex exec -m "$CODEX_MODEL" \
    -c model_reasoning_effort="$EFFORT" \
    -s workspace-write \
    -c approval_policy="never" \
    - < "$PROMPT_FILE" 2>&1 | tee "$OUT_FILE"
  codex_status="${PIPESTATUS[0]}"
  CODEX_LOG="$OUT_FILE"
fi

if [[ $codex_status -eq 0 ]]; then
  if [[ "$MODE" == "review" ]]; then
    # Codex's --output-schema enforces review-findings.schema.json's shape
    # at the API level, but that schema can't express "fixModel/fixEffort
    # required when disposition is agent-fixable" (see
    # review-findings.schema.json's description) - check that here so a
    # Codex payload gets the same conditional check as the Claude fallback
    # path below.
    node "$SCRIPT_DIR/validate-review-findings.mjs" "$SCHEMA_FILE" "$OUT_FILE"
    codex_status=$?
  fi
fi

if [[ $codex_status -eq 0 ]]; then
  echo "codex $CODEX_MODEL" > "$PROVIDER_FILE"
  exit 0
fi

if ! is_usage_limit_error "$CODEX_LOG"; then
  echo "codex $CODEX_MODEL" > "$PROVIDER_FILE"
  exit "$codex_status"
fi

claude_model="$(claude_model_for "$CODEX_MODEL")"
echo "::warning::Codex usage limit hit for $CODEX_MODEL; falling back to Claude ($claude_model)." >&2

if [[ "$MODE" == "review" ]]; then
  claude -p "$(cat "$PROMPT_FILE")" \
    --model "$claude_model" \
    --effort "$EFFORT" \
    --permission-mode auto \
    --output-format json \
    > "$RUNNER_TEMP/claude-review.json" 2> "$RUNNER_TEMP/claude-agent.log"
  claude_status=$?
  cat "$RUNNER_TEMP/claude-agent.log" >&2
  if [[ $claude_status -eq 0 ]]; then
    jq -r '.result' "$RUNNER_TEMP/claude-review.json" > "$OUT_FILE"
    node "$SCRIPT_DIR/strip-code-fence.mjs" "$OUT_FILE"
    node "$SCRIPT_DIR/validate-review-findings.mjs" "$SCHEMA_FILE" "$OUT_FILE"
    claude_status=$?
  fi
else
  claude -p "$(cat "$PROMPT_FILE")" \
    --model "$claude_model" \
    --effort "$EFFORT" \
    --permission-mode auto \
    --output-format text \
    2>&1 | tee "$OUT_FILE"
  claude_status="${PIPESTATUS[0]}"
fi

echo "claude $claude_model" > "$PROVIDER_FILE"
exit "$claude_status"
