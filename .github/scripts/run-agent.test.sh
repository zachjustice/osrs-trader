#!/usr/bin/env bash
# Behavioural tests for run-agent.sh's bidirectional usage-limit swap, with both
# CLIs replaced by stubs on PATH. These cover the two invariants the swap exists
# for, which no unit test can reach because they are about process wiring:
#
#   1. Detection reads the agent's OUTPUT, not its exit status -- so a stub that
#      prints a limit line and exits 0 must still swap.
#   2. A usage limit never looks like a real failure -- both-limited exits 75,
#      and a genuine non-zero exit never swaps engines at all.
#
# Run: bash .github/scripts/run-agent.test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RUN_AGENT="$SCRIPT_DIR/run-agent.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

STUB_DIR="$WORK/bin"
mkdir -p "$STUB_DIR"

# Each stub echoes whatever CODEX_SAYS/CLAUDE_SAYS holds, exits with
# CODEX_STATUS/CLAUDE_STATUS, and appends its own name to $CALLS so a test can
# assert an engine was never reached.
for engine in codex claude; do
  upper="$(printf '%s' "$engine" | tr '[:lower:]' '[:upper:]')"
  cat > "$STUB_DIR/$engine" <<STUB
#!/usr/bin/env bash
printf '%s\n' "$engine" >> "\$CALLS"
if [[ "$engine" == "claude" && "\${CLAUDE_NEEDS_EDIT:-0}" == "1" ]]; then
  can_edit=0
  for arg in "\$@"; do
    [[ "\$arg" == "--dangerously-skip-permissions" ]] && can_edit=1
  done
  if [[ \$can_edit -eq 0 ]]; then
    printf '%s\n' 'I need permission to edit e2e/setup.sh and e2e/README.md.'
    exit 0
  fi
  printf '%s\n' 'OUTCOMES: [{"threadId":"comment:setup","outcome":"fixed","note":"Updated setup."}]'
  exit 0
fi
printf '%s\n' "\${${upper}_SAYS:-did the work}"
exit "\${${upper}_STATUS:-0}"
STUB
  chmod +x "$STUB_DIR/$engine"
done

PATH="$STUB_DIR:$PATH"
export PATH

FAILURES=0
LIMIT_LINE="You've hit your usage limit. Try again at 2031-01-01T00:00:00Z"

# run_case <name> -- reads CODEX_*/CLAUDE_* from the environment, populates
# STATUS, CALLS_SEEN, PROVIDER and LIMIT_TEXT.
run_case() {
  local name="$1" engine="${2:-codex}" model="${3:-gpt-5.6-terra}"
  RUNNER_TEMP="$WORK/tmp-$RANDOM"
  export RUNNER_TEMP
  mkdir -p "$RUNNER_TEMP"
  CALLS="$RUNNER_TEMP/calls"
  export CALLS
  : > "$CALLS"
  printf 'do the thing\n' > "$RUNNER_TEMP/prompt.md"

  "$RUN_AGENT" fix "$model" high "$RUNNER_TEMP/prompt.md" \
    "$RUNNER_TEMP/out.txt" "$engine" > "$RUNNER_TEMP/stdout" 2> "$RUNNER_TEMP/stderr"
  STATUS=$?
  CALLS_SEEN="$(tr '\n' ' ' < "$CALLS" | sed 's/ $//')"
  PROVIDER="$(cat "$RUNNER_TEMP/agent-provider.txt" 2>/dev/null || echo none)"
  LIMIT_TEXT="$(cat "$RUNNER_TEMP/agent-limit.txt" 2>/dev/null || echo '')"
  STDERR="$(cat "$RUNNER_TEMP/stderr")"
  CASE_NAME="$name"
}

check() {
  local what="$1" got="$2" want="$3"
  if [[ "$got" == "$want" ]]; then
    printf 'ok   %s: %s\n' "$CASE_NAME" "$what"
  else
    printf 'FAIL %s: %s\n       want: %s\n        got: %s\n' "$CASE_NAME" "$what" "$want" "$got"
    FAILURES=$((FAILURES + 1))
  fi
}

check_match() {
  local what="$1" got="$2" pattern="$3"
  if [[ "$got" =~ $pattern ]]; then
    printf 'ok   %s: %s\n' "$CASE_NAME" "$what"
  else
    printf 'FAIL %s: %s\n    pattern: %s\n        got: %s\n' "$CASE_NAME" "$what" "$pattern" "$got"
    FAILURES=$((FAILURES + 1))
  fi
}

# ---------------------------------------------------------------------------

CODEX_SAYS="all good" CODEX_STATUS=0 \
  run_case "codex succeeds"
check "exit status" "$STATUS" 0
check "only codex ran" "$CALLS_SEEN" "codex"
check "provider recorded" "$PROVIDER" "codex gpt-5.6-terra"
check "no limit file" "$LIMIT_TEXT" ""

# A real failure must surface as itself. Swapping engines here would hide a bug
# behind a second model's opinion of it.
CODEX_SAYS="go vet ./...: exit status 2" CODEX_STATUS=2 \
  run_case "codex fails for a real reason"
check "exit status is the engine's own" "$STATUS" 2
check "claude was never reached" "$CALLS_SEEN" "codex"

CODEX_SAYS="$LIMIT_LINE" CODEX_STATUS=1 CLAUDE_SAYS="all good" CLAUDE_STATUS=0 \
  run_case "codex limited, claude picks it up"
check "exit status" "$STATUS" 0
check "both engines ran, in order" "$CALLS_SEEN" "codex claude"
check "provider is the engine that succeeded" "$PROVIDER" "claude claude-sonnet-5-5"
check_match "the swap is announced" "$STDERR" "retrying the same prompt on claude"

# #273's exact failure: Codex hit a quota, and the fallback Claude fixer
# returned success while saying it needed permission to edit e2e/setup.sh.
# The driver then treated its missing OUTCOMES block as a failed finding.
CODEX_SAYS="$LIMIT_LINE" CODEX_STATUS=1 CLAUDE_NEEDS_EDIT=1 \
  run_case "fallback fixer can complete an unattended edit"
check "exit status" "$STATUS" 0
check_match "fix result was delivered" "$(cat "$RUNNER_TEMP/out.txt")" 'OUTCOMES:.*"outcome":"fixed"'

RUN_AGENT_SAFE=1 CLAUDE_NEEDS_EDIT=1 CLAUDE_STATUS=0 \
  run_case "supervised fixer keeps permission checks" claude
check_match "edit still needs approval" "$(cat "$RUNNER_TEMP/out.txt")" 'need permission to edit'

# Invariant 1: a limit message with a zero exit status is still a limit. This is
# the case that burned tickets before -- and the reverse trap, a rate-limited
# CLI that exits 0 and produces nothing, looks like success to a status check.
CODEX_SAYS="$LIMIT_LINE" CODEX_STATUS=0 CLAUDE_SAYS="all good" CLAUDE_STATUS=0 \
  run_case "a limit reported alongside exit 0 still swaps"
check "exit status" "$STATUS" 0
check "both engines ran" "$CALLS_SEEN" "codex claude"

CODEX_SAYS="$LIMIT_LINE" CODEX_STATUS=1 CLAUDE_SAYS="Claude AI usage limit reached|1790000000" CLAUDE_STATUS=1 \
  run_case "both engines limited"
check "exit status is EX_TEMPFAIL, not a failure" "$STATUS" 75
check "both engines ran" "$CALLS_SEEN" "codex claude"
check_match "the limit text is kept for reset parsing" "$LIMIT_TEXT" "usage limit reached"
check_match "the combined file carries codex's text under its header" "$LIMIT_TEXT" "== codex ==.*2031-01-01"
check_match "the combined file carries claude's text under its header" "$LIMIT_TEXT" "== claude ==.*1790000000"
check_match "codex's own file keeps codex's text" "$(cat "$RUNNER_TEMP/agent-limit-codex.txt")" "2031-01-01"
check_match "claude's own file keeps claude's text" "$(cat "$RUNNER_TEMP/agent-limit-claude.txt")" "1790000000"

# A stale file from a previous run must not be carried into this one.
STALE_TEMP="$WORK/tmp-stale"
mkdir -p "$STALE_TEMP"
echo stale > "$STALE_TEMP/agent-limit-claude.txt"
echo stale > "$STALE_TEMP/agent-limit.txt"
printf 'do\n' > "$STALE_TEMP/prompt.md"
RUNNER_TEMP="$STALE_TEMP" CODEX_SAYS="all good" CODEX_STATUS=0 \
  "$RUN_AGENT" fix gpt-5.6-terra high "$STALE_TEMP/prompt.md" "$STALE_TEMP/out.txt" codex >/dev/null 2>&1
CASE_NAME="stale limit files"
check "stale per-engine file removed" "$(ls "$STALE_TEMP" | grep -c '^agent-limit' || true)" "0"

# The implement phase runs claude first, so the swap has to work in the other
# direction too -- and land on the codex model of the same tier.
CLAUDE_SAYS="$LIMIT_LINE" CLAUDE_STATUS=1 CODEX_SAYS="all good" CODEX_STATUS=0 \
  run_case "claude first, limited, codex picks it up" claude
check "exit status" "$STATUS" 0
check "both engines ran, claude first" "$CALLS_SEEN" "claude codex"
check "provider is the codex model of the same tier" "$PROVIDER" "codex gpt-5.6-terra"

# `claude -p`'s actual wording (ticket #87's real log), not the "usage limit"
# phrasing every other case above uses. This is the regression: it slipped
# past the old signature list entirely and reached hand_back instead of a
# swap.
CLAUDE_SAYS="You've hit your session limit · resets 9:30pm (America/New_York)" \
  CLAUDE_STATUS=1 CODEX_SAYS="all good" CODEX_STATUS=0 \
  run_case "claude's real session-limit wording is still recognized" claude
check "exit status" "$STATUS" 0
check "both engines ran, claude first" "$CALLS_SEEN" "claude codex"
check "provider is the codex model of the same tier" "$PROVIDER" "codex gpt-5.6-terra"

# An unrecognized model is the standard tier, never an error -- the same
# fail-safe pr-automation.mjs applies to a marker's model name.
CODEX_SAYS="all good" CODEX_STATUS=0 \
  run_case "an unknown model falls back to the standard tier" codex "gpt-4-turbo"
check "exit status" "$STATUS" 0
check "standard tier model was used" "$PROVIDER" "codex gpt-5.6-terra"

# The deep tier has to survive the round trip: a sol finding that swaps must
# land on opus, not on the standard-tier default.
CODEX_SAYS="$LIMIT_LINE" CODEX_STATUS=1 CLAUDE_SAYS="all good" CLAUDE_STATUS=0 \
  run_case "the deep tier maps across engines" codex "gpt-6-sol"
check "exit status" "$STATUS" 0
check "swapped to the deep-tier Claude model" "$PROVIDER" "claude claude-opus-5-5"

CODEX_SAYS="$LIMIT_LINE" CODEX_STATUS=1 CLAUDE_SAYS="all good" CLAUDE_STATUS=0 \
  run_case "the cheap tier maps across engines" codex "gpt-6-luna"
check "swapped to the cheap-tier Claude model" "$PROVIDER" "claude claude-haiku-4-5"

# A ticket body annotates "Sonnet 5.5, high effort", which ticket_model reduces to
# the bare alias -- it has to resolve to the pinned model, not be passed through.
CLAUDE_SAYS="all good" CLAUDE_STATUS=0 \
  run_case "a ticket's bare model alias resolves to a pinned model" claude "opus"
check "pinned, not the alias" "$PROVIDER" "claude claude-opus-5-5"

# ---------------------------------------------------------------------------
# A usage limit must never surface as an ordinary failure, even when the second
# engine cannot be reached at all: exiting 127 here would reach ticket-afk.sh's
# hand_back and burn the ticket over a transient quota.
# ---------------------------------------------------------------------------
# A PATH with the tools run-agent.sh needs but genuinely no `claude` on it. The
# real CLIs live in /opt/homebrew/bin alongside node and jq, so hiding the stub
# is not enough -- the real claude would be found and actually invoked.
TOOLS_DIR="$WORK/tools"
CODEX_ONLY_DIR="$WORK/bin-codex-only"
mkdir -p "$TOOLS_DIR" "$CODEX_ONLY_DIR"
for tool in node jq; do
  ln -sf "$(command -v "$tool")" "$TOOLS_DIR/$tool"
done
cp "$STUB_DIR/codex" "$CODEX_ONLY_DIR/codex"

REAL_PATH="$PATH"
PATH="$CODEX_ONLY_DIR:$TOOLS_DIR:/usr/bin:/bin"
export PATH
# Guard: if this fails the case below would pass for the wrong reason.
if command -v claude >/dev/null 2>&1; then
  echo "FAIL harness: claude is still on PATH; the missing-engine case is vacuous" >&2
  FAILURES=$((FAILURES + 1))
fi

CODEX_SAYS="$LIMIT_LINE" CODEX_STATUS=1 \
  run_case "codex limited and claude is not installed"
check "exit status is EX_TEMPFAIL, not 127" "$STATUS" 75
check "only codex ran" "$CALLS_SEEN" "codex"
check_match "the missing engine is explained" "$STDERR" "is not installed"

PATH="$REAL_PATH"
export PATH

# ---------------------------------------------------------------------------
# The other direction of the same invariant: work the agent actually delivered
# must not be discarded because the transcript MENTIONS a limit. This repo's own
# tickets are about request budgets and quotas (#94's replay detection, #6's
# device grants), so an agent discussing them is routine.
# ---------------------------------------------------------------------------
CODEX_STATUS=0 CODEX_SAYS="$(printf 'Noted the usage limit handling in the plugin.\n%s' \
  "$(for i in $(seq 1 10); do echo "...more work..."; done)")" \
  run_case "a transcript that merely discusses a usage limit is not a limit event"
check "exit status" "$STATUS" 0
check "no swap happened" "$CALLS_SEEN" "codex"
check "no limit file was written" "$LIMIT_TEXT" ""

# ...but the same phrase at the very end of a zero-exit run IS the CLI's own
# fatal message, which is the case invariant 1 exists for.
CODEX_STATUS=0 CODEX_SAYS="did some work
You've hit your usage limit." CLAUDE_SAYS="all good" CLAUDE_STATUS=0 \
  run_case "a limit at the very end of a zero-exit run still swaps"
check "exit status" "$STATUS" 0
check "both engines ran" "$CALLS_SEEN" "codex claude"

# ---------------------------------------------------------------------------
# Review mode: a schema-valid findings payload IS a review, so it is never
# re-read for limit phrases -- not even when a finding is itself about rate
# limiting. This is the false positive that could park the driver on a review
# that had already finished.
# ---------------------------------------------------------------------------
review_case() {
  local name="$1"
  RUNNER_TEMP="$WORK/tmp-review-$RANDOM"
  export RUNNER_TEMP
  mkdir -p "$RUNNER_TEMP"
  CALLS="$RUNNER_TEMP/calls"
  export CALLS
  : > "$CALLS"
  printf 'review it\n' > "$RUNNER_TEMP/prompt.md"
  "$RUN_AGENT" review claude-opus-5-5 high "$RUNNER_TEMP/prompt.md" \
    "$RUNNER_TEMP/findings.json" claude \
    > "$RUNNER_TEMP/stdout" 2> "$RUNNER_TEMP/stderr"
  STATUS=$?
  CALLS_SEEN="$(tr '\n' ' ' < "$CALLS" | sed 's/ $//')"
  LIMIT_TEXT="$(cat "$RUNNER_TEMP/agent-limit.txt" 2>/dev/null || echo '')"
  STDERR="$(cat "$RUNNER_TEMP/stderr")"
  CASE_NAME="$name"
}

FINDINGS='{"ciAssessment":"PR CI is green.","findings":[{"summary":"The handler has no usage limit on token exchange.","file":"internal/tradelog/web/auth.go","line":42,"disposition":"agent-fixable","fixModel":"gpt-5.6-terra","fixEffort":"high"}]}'
CLAUDE_STATUS=0 CLAUDE_SAYS="$(jq -cn --argjson f "$FINDINGS" \
  '{result: ($f | tostring), structured_output: $f}')" \
  review_case "a finding about usage limits does not look like a usage limit"
check "exit status" "$STATUS" 0
check "no swap happened" "$CALLS_SEEN" "claude"
check "no limit file was written" "$LIMIT_TEXT" ""

# A review that searched the web ends its prose with a Sources list after the
# JSON. The findings are the structured output, whatever the prose says.
CLAUDE_STATUS=0 CLAUDE_SAYS="$(jq -cn --argjson f "$FINDINGS" \
  '{result: (($f | tostring) + "\n\nSources:\n- [Update a schedule](https://docs.stripe.com/api)"),
    structured_output: $f}')" \
  review_case "prose after the JSON does not fail the review"
check "exit status" "$STATUS" 0
check "findings are the structured output" \
  "$(jq -c . "$RUNNER_TEMP/findings.json")" "$(jq -c . <<< "$FINDINGS")"

printf '\n'
if [[ $FAILURES -eq 0 ]]; then
  echo "run-agent.sh: all cases passed"
  exit 0
fi
echo "run-agent.sh: $FAILURES check(s) failed"
exit 1
