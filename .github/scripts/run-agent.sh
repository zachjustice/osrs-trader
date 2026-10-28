#!/usr/bin/env bash
# Shared agent runner with a bidirectional usage-limit swap.
#
# Runs one agent phase on the engine you name and, ONLY if that engine's own
# output reports its subscription usage limit was hit, retries the same prompt
# on the other engine at the equivalent tier. Any other failure - a real bug, a
# timeout, a schema-validation failure - is left alone and surfaces with the
# engine's own exit status, so it keeps routing to a human instead of being
# silently retried on a different model.
#
# Two callers, two directions, both in ticket-afk.sh:
#   - the implement phase: claude first, codex on a limit.
#   - the review/fix/ci-fix phases: codex first, claude on a limit.
#
# Two invariants. The signature matching behind them is unit-tested in
# parse-limit-reset.test.mjs; that they hold end to end, over a real process
# with both CLIs stubbed, is run-agent.test.sh:
#
#   1. Detection reads the agent's OUTPUT, never its exit status, and is checked
#      BEFORE the status. `claude -p` can print its limit message and still exit
#      0, and both CLIs exit non-zero for a dozen reasons that deserve a human.
#   2. When BOTH engines report a limit, this exits EX_TEMPFAIL (75) - a status
#      distinct from every real failure - and writes each engine's output to
#      agent-limit-<engine>.txt (and both to agent-limit.txt). That is what lets ticket-afk.sh wait in process instead
#      of handing a ticket back over a transient quota.
#
# A review that says it could not be carried out (a non-null abortReason: the
# engine's tools never reached the diff) swaps engines the same way, because it
# is the engine failing, not the code. The reviewer reports that itself rather
# than this script matching error text, so the signal is the same on either
# engine whatever the failure's wording. When every engine that ran aborted,
# this exits EXIT_REVIEW_ABORTED (76) and leaves one "<engine> <model>: <reason>"
# line per engine in review-aborted.txt. An abort beside a usage limit is still
# EX_TEMPFAIL: the limited engine never got to try.
#
# usage:
#   run-agent.sh <mode> <model> <effort> <prompt-file> <out-file> [engine]
#
#   mode      review | fix | implement
#   model     a model name in <engine>'s own vocabulary; an unrecognized name
#             falls back to the standard tier rather than erroring.
#   effort    low | medium | high | xhigh, or empty for the engine's default.
#   engine    codex (default) | claude -- the engine to try FIRST.
#
# Environment:
#   RUNNER_TEMP    scratch dir for logs and the provider/limit files (/tmp).
#   RUN_AGENT_SAFE 1 keeps permission prompts for writing phases in a
#                  supervised run; unset means unattended.
set -uo pipefail

# EX_TEMPFAIL. Deliberately not 1 and not any status a CLI returns for a real
# error: the caller branches on it.
EXIT_USAGE_LIMIT=75
# Every engine that ran said it could not carry out the review. Distinct from a
# real failure and from a limit, so the caller can name the engines' reasons.
EXIT_REVIEW_ABORTED=76

usage() {
  cat <<'EOF' >&2
usage: run-agent.sh <review|fix|implement> <model> <effort> <prompt-file> <out-file> [engine]
EOF
}

if [[ $# -lt 5 || $# -gt 6 ]]; then
  usage
  exit 1
fi

MODE="$1"
MODEL="$2"
EFFORT="$3"
PROMPT_FILE="$4"
OUT_FILE="$5"
ENGINE="${6:-codex}"

case "$MODE" in
  review|fix|implement) ;;
  *) usage; exit 1 ;;
esac
case "$ENGINE" in
  codex|claude) ;;
  *) echo "run-agent.sh: unknown engine: $ENGINE" >&2; usage; exit 1 ;;
esac

# pwd -P: every module here guards its main() with
# `import.meta.url === pathToFileURL(resolve(process.argv[1])).href`, and
# import.meta.url is the realpath. A path that reaches one through a symlink
# (/var -> /private/var, a symlinked checkout) makes the guard fail silently --
# main() never runs and the module exits 0 having printed nothing.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
SCHEMA_FILE="$SCRIPT_DIR/review-findings.schema.json"
RUNNER_TEMP="${RUNNER_TEMP:-/tmp}"
mkdir -p "$RUNNER_TEMP"
PROVIDER_FILE="$RUNNER_TEMP/agent-provider.txt"
# One file per engine, so a second engine's limit never overwrites the first's
# (each prints its own reset time, and the caller waits on the earliest).
# LIMIT_FILE is the combined view for the tail wait_for_limit prints.
LIMIT_FILE="$RUNNER_TEMP/agent-limit.txt"
limit_file_for() { echo "$RUNNER_TEMP/agent-limit-$1.txt"; }
rm -f "$LIMIT_FILE" "$(limit_file_for codex)" "$(limit_file_for claude)"
ABORT_FILE="$RUNNER_TEMP/review-aborted.txt"
rm -f "$ABORT_FILE"

# ---------------------------------------------------------------------------
# Tiers
#
# The three tier tokens are the only currency between engines. A marker's model
# name (pr-automation.mjs's MODEL_TIERS) and a ticket's annotated Claude model
# both reduce to a tier here, and a tier resolves to a PINNED model on whichever
# engine actually runs -- never an alias, for the same reason ticket-afk.sh pins
# its review phase to gpt-6-sol: a default changing elsewhere must not change
# how a PR is judged or how a ticket is implemented.
# ---------------------------------------------------------------------------
tier_of() {
  case "$1" in
    gpt-6-luna|claude-haiku-4-5|haiku)  echo cheap ;;
    gpt-5.6-terra|claude-sonnet-5-5|sonnet) echo standard ;;
    gpt-6-sol|claude-opus-5-5|opus)       echo deep ;;
    # Same fail-safe as pr-automation.mjs's normalizeModelEffort: an absent or
    # unrecognized model is the standard tier, never an error.
    *)                                    echo standard ;;
  esac
}

model_for() {
  local engine="$1" tier="$2"
  if [[ "$engine" == "codex" ]]; then
    case "$tier" in
      cheap)    echo "gpt-6-luna" ;;
      deep)     echo "gpt-6-sol" ;;
      *)        echo "gpt-5.6-terra" ;;
    esac
  else
    case "$tier" in
      cheap)    echo "claude-haiku-4-5" ;;
      deep)     echo "claude-opus-5-5" ;;
      *)        echo "claude-sonnet-5-5" ;;
    esac
  fi
}

other_engine() {
  [[ "$1" == "codex" ]] && echo claude || echo codex
}

# Reads the agent's own output, per invariant 1. Only the tail: a CLI's fatal
# limit message is the last thing it prints, while an agent that merely
# discusses rate limits and quotas (#94's replay detection, #6's request
# budgets) does so in the body of its transcript.
#
# Two widths, because the cost of a false positive depends on what else the run
# produced. A run that FAILED gets the wide window: the limit message may be
# followed by a few lines of the CLI's own cleanup. A run that otherwise looks
# SUCCESSFUL gets a narrow one, so only a message at the very end -- the case
# invariant 1 exists for, a CLI that prints its limit and exits 0 -- can discard
# work the agent actually did.
LIMIT_TAIL_LINES=50
LIMIT_FATAL_LINES=5

is_usage_limit() {
  local log="$1" lines="${2:-$LIMIT_TAIL_LINES}"
  local tail_file="$RUNNER_TEMP/agent-tail.txt"
  [[ -s "$log" ]] || return 1
  tail -n "$lines" "$log" > "$tail_file"
  node "$SCRIPT_DIR/parse-limit-reset.mjs" is-limit "$tail_file"
}

# ---------------------------------------------------------------------------
# Engine invocations
#
# Each is responsible for making the agent's output visible live (the operator
# watches a `tail -f` of the driver's per-ticket log) AND for leaving the same
# text in $2, the per-engine log that limit detection reads. Review mode
# additionally writes the findings payload to $OUT_FILE.
# ---------------------------------------------------------------------------
# danger-full-access, not workspace-write: codex's macOS sandbox denies the Mach
# bootstrap check-in Chromium needs at startup, so under it Playwright's browser
# aborts before a single test runs (#209's fix round) and an agent can neither
# reproduce nor verify a web change. That puts codex on the same footing as
# claude's unattended implement run (--dangerously-skip-permissions): what
# confines it is the throwaway per-ticket worktree, and approval_policy=never
# keeps it from stopping to ask.
CODEX_UNATTENDED=(-s danger-full-access -c approval_policy="never")

run_codex() {
  local model="$1" log="$2" status
  local args=(exec -m "$model" "${CODEX_UNATTENDED[@]}")
  [[ -n "$EFFORT" ]] && args+=(-c model_reasoning_effort="$EFFORT")

  case "$MODE" in
    review)
      rm -f "$OUT_FILE"
      codex "${args[@]}" --output-schema "$SCHEMA_FILE" -o "$OUT_FILE" \
        - < "$PROMPT_FILE" 2>&1 | tee "$log"
      status="${PIPESTATUS[0]}"
      ;;
    fix)
      codex "${args[@]}" - < "$PROMPT_FILE" 2>&1 | tee "$log"
      status="${PIPESTATUS[0]}"
      ;;
    implement)
      # Unattended like review and fix. (It used --approve-for-me, which still
      # runs every command in the workspace-write sandbox.) RUN_AGENT_SAFE
      # drops it so codex falls back to its own sandbox and approval prompting,
      # rather than naming a config value this repo has never run.
      local implement_args=(exec -m "$model")
      if [[ "${RUN_AGENT_SAFE:-0}" != "1" ]]; then
        implement_args+=("${CODEX_UNATTENDED[@]}")
      fi
      [[ -n "$EFFORT" ]] && implement_args+=(-c model_reasoning_effort="$EFFORT")
      codex "${implement_args[@]}" "$(cat "$PROMPT_FILE")" 2>&1 | tee "$log"
      status="${PIPESTATUS[0]}"
      ;;
  esac
  return "$status"
}

run_claude() {
  local model="$1" log="$2" status
  local args=(--model "$model")
  [[ -n "$EFFORT" ]] && args+=(--effort "$EFFORT")

  case "$MODE" in
    review)
      # stdout is the JSON payload, so it cannot be teed to the console;
      # diagnostics go to the log and are shown once the run ends.
      #
      # The findings come from .structured_output, which the CLI validated
      # against the schema, never from .result: that is the model's closing
      # prose, and a review that searched the web ends it with a Sources list
      # after the JSON. A run with no structured output leaves the findings
      # file empty, so validation fails and limit detection reads the log.
      claude "${args[@]}" --permission-mode auto --output-format json \
        --json-schema "$(cat "$SCHEMA_FILE")" \
        -p "$(cat "$PROMPT_FILE")" \
        > "$RUNNER_TEMP/claude-review.json" 2> "$log"
      status=$?
      if [[ $status -eq 0 ]]; then
        jq '.structured_output // empty' "$RUNNER_TEMP/claude-review.json" \
          > "$OUT_FILE" 2>>"$log"
      fi
      # `claude -p` can report a usage limit in its result and still exit 0, so
      # the payload has to be part of what detection reads.
      cat "$RUNNER_TEMP/claude-review.json" >> "$log" 2>/dev/null
      cat "$log" >&2
      ;;
    fix)
      # Fix rounds edit the same throwaway worktree as implementation. Claude's
      # auto mode can refuse those edits in a non-interactive fallback run and
      # exit 0 without the required OUTCOMES block.
      if [[ "${RUN_AGENT_SAFE:-0}" == "1" ]]; then
        args+=(--permission-mode auto)
      else
        args+=(--dangerously-skip-permissions)
      fi
      claude "${args[@]}" --output-format text \
        -p "$(cat "$PROMPT_FILE")" 2>&1 | tee "$log"
      status="${PIPESTATUS[0]}"
      ;;
    implement)
      # A run that stops to ask is not unattended. RUN_AGENT_SAFE takes the
      # prompts back for a supervised run (ticket-afk.sh --safe).
      if [[ "${RUN_AGENT_SAFE:-0}" == "1" ]]; then
        args+=(--permission-mode acceptEdits)
      else
        args+=(--dangerously-skip-permissions)
      fi
      claude "${args[@]}" -p "$(cat "$PROMPT_FILE")" 2>&1 | tee "$log"
      status="${PIPESTATUS[0]}"
      ;;
  esac
  return "$status"
}

# review is the one mode with a machine-checked result: codex's --output-schema
# and claude's --json-schema enforce review-findings.schema.json, but it cannot
# express "fixModel/fixEffort required when disposition is agent-fixable", so
# both engines' payloads go through the same conditional check.
validate_if_review() {
  [[ "$MODE" == "review" ]] || return 0
  node "$SCRIPT_DIR/validate-review-findings.mjs" "$SCHEMA_FILE" "$OUT_FILE"
}

# Runs one engine. Returns its effective status, and sets RUN_ONE_LIMIT=1 when
# the engine reported its own usage limit, or RUN_ONE_ABORTED=1 when its review
# says it could not be carried out. Not called in a command substitution: the
# agent's output has to reach the terminal live, and a subshell would lose both
# flags with it.
RUN_ONE_LIMIT=0
RUN_ONE_ABORTED=0

run_one() {
  local engine="$1" model="$2" log="$RUNNER_TEMP/$1-agent.log"
  local status reason

  RUN_ONE_LIMIT=0
  RUN_ONE_ABORTED=0
  : > "$log"
  if [[ "$engine" == "codex" ]]; then
    run_codex "$model" "$log"
  else
    run_claude "$model" "$log"
  fi
  status=$?

  # Recorded before the status is even looked at, so an audit of a failed phase
  # still says which engine produced it.
  echo "$engine $model" > "$PROVIDER_FILE"

  # fix and implement hand their transcript to the caller, which parses the
  # agent's OUTCOME/NOTE lines out of it.
  if [[ "$MODE" != "review" ]]; then
    cp "$log" "$OUT_FILE"
  fi

  if [[ $status -eq 0 ]]; then
    validate_if_review
    status=$?
  fi

  # A run that produced what it was asked for is a success, and the review mode's
  # artifact test is decisive: a payload that passes review-findings.schema.json
  # IS a review, so it is never re-read for limit phrases. Without that, a single
  # finding about rate limiting or quotas -- exactly the subject matter of #94 and
  # #6 -- would discard the whole review, swap engines, and potentially park the
  # driver on a review that had already finished.
  if [[ $status -eq 0 ]]; then
    if [[ "$MODE" == "review" ]]; then
      # Validated above, so a non-null abortReason is a non-empty string.
      reason="$(jq -r '.abortReason // empty' "$OUT_FILE")"
      if [[ -n "$reason" ]]; then
        printf '%s %s: %s\n' "$engine" "$model" "$(printf '%s' "$reason" | tr '\n' ' ')" >> "$ABORT_FILE"
        RUN_ONE_ABORTED=1
        return 1
      fi
      return 0
    fi
    if ! is_usage_limit "$log" "$LIMIT_FATAL_LINES"; then
      return 0
    fi
  fi

  # Invariant 1: past this point the run did not deliver, and the output -- not
  # the exit status -- decides whether that was a usage limit.
  if is_usage_limit "$log" "$LIMIT_TAIL_LINES"; then
    tail -n "$LIMIT_TAIL_LINES" "$log" > "$(limit_file_for "$engine")"
    RUN_ONE_LIMIT=1
    return 1
  fi

  return "$status"
}

# ---------------------------------------------------------------------------
# The swap
# ---------------------------------------------------------------------------
TIER="$(tier_of "$MODEL")"
FIRST_MODEL="$(model_for "$ENGINE" "$TIER")"
SECOND_ENGINE="$(other_engine "$ENGINE")"
SECOND_MODEL="$(model_for "$SECOND_ENGINE" "$TIER")"

run_one "$ENGINE" "$FIRST_MODEL"
first_status=$?
first_limit=$RUN_ONE_LIMIT
if [[ $first_limit -eq 0 && $RUN_ONE_ABORTED -eq 0 ]]; then
  exit "$first_status"
fi

if [[ $first_limit -eq 1 ]]; then
  first_failure="reported a usage limit"
else
  first_failure="could not carry out the review"
fi

# A missing second engine is still a usage limit, not a failure: exiting 127 here
# would reach ticket-afk.sh's hand_back and burn the ticket over a transient
# quota, which is precisely what invariant 2 forbids. Report the limit and let
# the caller wait for the window to reset. An aborted review with nowhere to go
# is every engine aborting.
if ! command -v "$SECOND_ENGINE" >/dev/null 2>&1; then
  if [[ $first_limit -eq 0 ]]; then
    echo "run-agent.sh: $ENGINE $first_failure with $FIRST_MODEL and" \
         "$SECOND_ENGINE is not installed." >&2
    exit "$EXIT_REVIEW_ABORTED"
  fi
  cp "$(limit_file_for "$ENGINE")" "$LIMIT_FILE"
  echo "run-agent.sh: $ENGINE reported a usage limit for $FIRST_MODEL and" \
       "$SECOND_ENGINE is not installed; reporting a limit to wait on." >&2
  exit "$EXIT_USAGE_LIMIT"
fi

echo "run-agent.sh: $ENGINE $first_failure with $FIRST_MODEL;" \
     "retrying the same prompt on $SECOND_ENGINE ($SECOND_MODEL)." >&2

run_one "$SECOND_ENGINE" "$SECOND_MODEL"
second_status=$?
if [[ $RUN_ONE_LIMIT -eq 0 && $RUN_ONE_ABORTED -eq 0 ]]; then
  exit "$second_status"
fi

if [[ $first_limit -eq 0 && $RUN_ONE_LIMIT -eq 0 ]]; then
  echo "run-agent.sh: neither engine could carry out the review." >&2
  exit "$EXIT_REVIEW_ABORTED"
fi

{
  for engine in "$ENGINE" "$SECOND_ENGINE"; do
    [[ -s "$(limit_file_for "$engine")" ]] || continue
    echo "== $engine =="
    cat "$(limit_file_for "$engine")"
  done
} > "$LIMIT_FILE"
if [[ $first_limit -eq 1 && $RUN_ONE_LIMIT -eq 1 ]]; then
  echo "run-agent.sh: both engines reported a usage limit for the $TIER tier." >&2
else
  echo "run-agent.sh: one engine could not carry out the review and the other" \
       "reported a usage limit; reporting a limit to wait on." >&2
fi
exit "$EXIT_USAGE_LIMIT"
