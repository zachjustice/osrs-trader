#!/usr/bin/env bash
# Run one self-contained GitHub ticket per unattended agent iteration.
#
# Companion to code-afk.sh. Where that script reads its work from plans/, this
# one reads it from the issue tracker: it computes the unblocked frontier of an
# epic from GitHub's native dependency edges, picks the next ticket, runs the
# agent against it in a dedicated worktree, and only opens a PR if the repo's
# own verification passes.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./ticket-afk.sh <iterations> [epic-number] [options]

Work the unblocked frontier of an epic, one ticket per iteration. The epic
defaults to 36. A ticket is on the frontier when it is open, labelled
ready-for-agent, names the epic as its parent, has no assignee, and has zero
open blockers according to GitHub's issue dependencies.

  ./ticket-afk.sh 1                      # one ticket, model read from the ticket
  ./ticket-afk.sh 3 36                   # three tickets, merging PRs in between
  ./ticket-afk.sh 1 --model opus --effort high   # override the ticket's choice
  ./ticket-afk.sh 5 --parallel --keep-going      # unattended, PRs stack up
  ./ticket-afk.sh 1 --dry-run            # print the plan, touch nothing

Options:
  --tool claude|codex   Agent to drive (default: claude)
  --model MODEL         Override the per-ticket model from its body
  --effort LEVEL        Override the per-ticket effort from its body
  --epic N              Epic issue number (same as the positional form)
  --base-branch BRANCH  Branch tickets are cut from, gated against, and PR'd
                        into (default: main)
  --worktree-dir DIR    Parent directory for per-ticket worktrees
  --parallel            Don't refuse to start while a ticket/* PR is open
  --keep-going          Continue to the next ticket after a failed gate
  --safe                Run the agent under --permission-mode acceptEdits
                        instead of the default --dangerously-skip-permissions
  --dry-run             Show what would run; make no writes of any kind

The agent runs with --dangerously-skip-permissions by default, because a run
that stops to ask is not unattended. It is confined to a throwaway per-ticket
worktree outside this checkout, and it is told not to push or open a PR -- the
script does that, and only after the gate passes. Pass --safe to take the
prompts back.

Each iteration implements exactly one ticket. Unless --model/--effort are
given, each ticket's own "## Model and effort" section selects them, which is
the point of annotating them: a single long-lived session cannot switch models
per ticket, and separate processes can.

The loop stops when the frontier is empty, when the agent emits
<promise>STOP</promise>, or when a ticket fails its gate without --keep-going.
EOF
}

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="zachjustice/osrs-trader"
TOOL="claude"
MODEL=""
EFFORT=""
EPIC="36"
BASE_BRANCH="main"
WORKTREE_PARENT="$(dirname "$ROOT_DIR")"
PARALLEL=0
KEEP_GOING=0
YOLO=1
DRY_RUN=0
POSITIONAL=()

while [[ $# -gt 0 ]]; do
  case "$1" in
    --tool)
      [[ $# -ge 2 ]] || { echo "Error: --tool requires a value." >&2; exit 1; }
      TOOL="$2"; shift 2 ;;
    --model)
      [[ $# -ge 2 ]] || { echo "Error: --model requires a value." >&2; exit 1; }
      MODEL="$2"; shift 2 ;;
    --effort)
      [[ $# -ge 2 ]] || { echo "Error: --effort requires a value." >&2; exit 1; }
      EFFORT="$2"; shift 2 ;;
    --epic)
      [[ $# -ge 2 ]] || { echo "Error: --epic requires a value." >&2; exit 1; }
      EPIC="$2"; shift 2 ;;
    --base-branch)
      [[ $# -ge 2 ]] || { echo "Error: --base-branch requires a value." >&2; exit 1; }
      BASE_BRANCH="$2"; shift 2 ;;
    --worktree-dir)
      [[ $# -ge 2 ]] || { echo "Error: --worktree-dir requires a value." >&2; exit 1; }
      WORKTREE_PARENT="$2"; shift 2 ;;
    --parallel)   PARALLEL=1; shift ;;
    --keep-going) KEEP_GOING=1; shift ;;
    --safe)       YOLO=0; shift ;;
    --yolo)       YOLO=1; shift ;;   # now the default; kept so it still parses
    --dry-run)    DRY_RUN=1; shift ;;
    -h|--help)    usage; exit 0 ;;
    --*)
      echo "Error: unknown option: $1" >&2
      usage >&2
      exit 1 ;;
    *)
      POSITIONAL+=("$1"); shift ;;
  esac
done

[[ ${#POSITIONAL[@]} -ge 1 && ${#POSITIONAL[@]} -le 2 ]] || { usage >&2; exit 1; }

ITERATIONS="${POSITIONAL[0]}"
[[ ${#POSITIONAL[@]} -eq 2 ]] && EPIC="${POSITIONAL[1]}"

[[ "$ITERATIONS" =~ ^[1-9][0-9]*$ ]] || {
  echo "Error: iterations must be a positive integer." >&2
  exit 1
}
[[ "$EPIC" =~ ^[1-9][0-9]*$ ]] || {
  echo "Error: epic must be an issue number." >&2
  exit 1
}
[[ "$TOOL" == "claude" || "$TOOL" == "codex" ]] || {
  echo "Error: --tool must be one of: claude, codex" >&2
  exit 1
}

for cmd in "$TOOL" gh git go gofmt npm; do
  command -v "$cmd" >/dev/null 2>&1 || {
    echo "Error: $cmd is not installed or is not on PATH." >&2
    exit 1
  }
done

LOG_DIR="$ROOT_DIR/.scratch/afk-logs"
mkdir -p "$LOG_DIR"

say() { printf '%s\n' "$*"; }

# ---------------------------------------------------------------------------
# gh wrapper
#
# GitHub's GraphQL endpoint, which `gh issue list` and `gh pr list` use, is
# intermittently unreachable from here (observed: `dial tcp ...: i/o timeout`
# after ~30s, succeeding again seconds later on retry). Every gh call the
# frontier decision depends on goes through this retrying wrapper, and its
# callers check its exit status explicitly: frontier_candidates used to feed
# a process substitution, where a bare gh failure is invisible to `set -e`
# and reads as "zero candidates" -- indistinguishable from a genuinely empty
# frontier. A network blip should abort loudly, not hand a ticket back to a
# human or silently stop the loop.
# ---------------------------------------------------------------------------
GH_RETRIES=4
GH_RETRY_DELAY=5

gh_retry() {
  local attempt=1 out status
  while :; do
    if out="$(gh "$@" 2>&1)"; then
      printf '%s' "$out"
      return 0
    fi
    status=$?
    if [[ $attempt -ge $GH_RETRIES ]]; then
      printf '%s\n' "$out" >&2
      return "$status"
    fi
    echo "gh $* failed (attempt $attempt/$GH_RETRIES), retrying in ${GH_RETRY_DELAY}s..." >&2
    sleep "$GH_RETRY_DELAY"
    attempt=$((attempt + 1))
  done
}

# ---------------------------------------------------------------------------
# Frontier
#
# #36's children are NOT native GitHub sub-issues -- the parent link lives only
# as a "## Parent / #<epic>" section in each body, so children are matched on
# that. The blocking edges ARE native, so open-blocker counts come from the API
# rather than from parsing the "## Blocked by" list.
# ---------------------------------------------------------------------------
frontier_candidates() {
  gh_retry issue list --repo "$REPO" --state open --label ready-for-agent \
    --limit 100 --json number,title,body,assignees \
    --jq "[.[]
           | select(.number != $EPIC)
           | select(.body | test(\"## Parent\\\\s+#$EPIC\"))
           | select(.assignees | length == 0)
           | .number]
          | sort | .[]"
}

open_blockers() {
  local out
  if ! out="$(gh_retry api "repos/$REPO/issues/$1" \
      --jq '.issue_dependencies_summary.blocked_by // 0')"; then
    echo "Error: could not fetch #$1's blocker count from GitHub." >&2
    exit 1
  fi
  printf '%s' "$out"
}

DRY_SEEN=" "

next_ticket() {
  local n candidates
  if ! candidates="$(frontier_candidates)"; then
    echo "Error: could not list frontier candidates from GitHub." >&2
    exit 1
  fi
  while read -r n; do
    [[ -z "$n" ]] && continue
    # A dry run claims nothing, so without this a multi-iteration preview would
    # print the same ticket every time instead of the sequence.
    [[ $DRY_RUN -eq 1 && "$DRY_SEEN" == *" $n "* ]] && continue
    if [[ "$(open_blockers "$n")" == "0" ]]; then
      printf '%s' "$n"
      return 0
    fi
  done <<< "$candidates"
  return 1
}

ticket_field() {
  local out
  if ! out="$(gh_retry issue view "$1" --repo "$REPO" --json "$2" --jq ".$2")"; then
    echo "Error: could not fetch #$1's $2 from GitHub." >&2
    exit 1
  fi
  printf '%s' "$out"
}

# Read "**Opus 5, high effort.**" out of the ticket's own Model and effort
# section. Falls back to the tool default when a ticket carries no annotation
# -- which, unannotated grep failure under `pipefail`, would otherwise make
# the function return non-zero and (via `VAR="${X:-$(fn)}"` at the top level)
# silently kill the whole script under `set -e`: "no annotation" is a normal
# result here, not an error.
ticket_model() {
  local body="$1" name
  name="$(printf '%s' "$body" \
    | sed -n '/## Model and effort/,/^## /p' \
    | grep -oE '\*\*(Opus|Sonnet|Haiku)[^*]*\*\*' | head -1 || true)"
  case "$name" in
    *Opus*)   printf 'opus' ;;
    *Sonnet*) printf 'sonnet' ;;
    *Haiku*)  printf 'haiku' ;;
    *)        printf '' ;;
  esac
}

ticket_effort() {
  printf '%s' "$1" \
    | sed -n '/## Model and effort/,/^## /p' \
    | grep -oE '(low|medium|high) effort' | head -1 | awk '{print $1}' || true
}

# ---------------------------------------------------------------------------
# Gate
#
# Every ticket under #36 is behavior-preserving, which is what makes this
# automatable: the acceptance criteria are a real pass/fail oracle, not a
# judgement call. CLAUDE.md forbids `go build ./...` at the root -- it would
# write a `flip` binary over the flip directory -- so the binary is built to
# bin/ and `go vet ./...` does whole-repo type checking.
#
# The gate mirrors .github/workflows/pr-ci.yml, including its frontend build:
# `web/dist` is generated and gitignored, so a freshly added worktree has none,
# and `flip web` resolves its page shells as <dir of bin/flip>/../web/dist. A
# gate that skips the build serves no shells, and every e2e test that GETs
# /login, /account or / fails on a 404 that has nothing to do with the ticket.
# Build it in the worktree rather than copying the driver checkout's dist, so a
# ticket is gated on its own frontend sources.
# ---------------------------------------------------------------------------
# Sets GATE_FAILURE and returns non-zero on failure. The reason travels through
# a marker file rather than a variable: the gate body runs in a pipeline so its
# output can be both shown live and logged, and a pipeline runs in a subshell
# where an assignment would be lost.
GATE_FAILURE=""

run_gate() {
  local wt="$1" num="$2" log="$3"
  local marker="$LOG_DIR/gate-failure-$num"
  local unformatted
  rm -f "$marker"
  GATE_FAILURE=""

  {
    fail() { printf '%s' "$1" > "$marker"; }

    say "--- gofmt -l . ---"
    unformatted="$(cd "$wt" && gofmt -l .)"
    if [[ -n "$unformatted" ]]; then
      say "not gofmt-formatted:"
      say "$unformatted"
      fail "gofmt"
    fi

    if [[ ! -s "$marker" ]]; then
      say "--- go vet ./... ---"
      (cd "$wt" && go vet ./...) || fail "go vet"
    fi

    if [[ ! -s "$marker" ]]; then
      say "--- go build -o bin/flip ./cmd/flip ---"
      (cd "$wt" && go build -o bin/flip ./cmd/flip) || fail "go build"
    fi

    if [[ ! -s "$marker" ]]; then
      say "--- go test ./internal/... ./cmd/... ---"
      (cd "$wt" && go test ./internal/... ./cmd/...) || fail "go test"
    fi

    if [[ ! -s "$marker" ]]; then
      say "--- web: npm ci && npm run build ---"
      (cd "$wt/web" && npm ci && npm run build) || fail "frontend build"
    fi

    if [[ ! -s "$marker" ]]; then
      say "--- e2e ---"
      (cd "$wt/e2e" && FLIP_BIN="$wt/bin/flip" go test ./...) || fail "e2e suite"
    fi

    # Seven of the eleven tickets require the e2e suite and its frozen fixtures
    # to be untouched; an edit there is a signal the refactor went wrong, not a
    # task. #41 is the one ticket allowed to touch the seeding harness, so the
    # harness is excluded rather than the whole tree.
    if [[ ! -s "$marker" ]]; then
      say "--- e2e files unmodified (excluding harness) ---"
      if ! (cd "$wt" && git diff --quiet "origin/$BASE_BRANCH...HEAD" -- \
            e2e ':(exclude)e2e/harness'); then
        say "e2e test files or frozen fixtures were modified:"
        (cd "$wt" && git diff --stat "origin/$BASE_BRANCH...HEAD" -- \
          e2e ':(exclude)e2e/harness')
        fail "e2e fixtures modified"
      fi
    fi
  } 2>&1 | tee -a "$log"

  if [[ -s "$marker" ]]; then
    GATE_FAILURE="$(cat "$marker")"
    rm -f "$marker"
    return 1
  fi
  return 0
}

# ---------------------------------------------------------------------------
# Agent invocation
# ---------------------------------------------------------------------------
build_prompt() {
  local num="$1" title="$2"

  # For claude the ticket goes through /implement, which already ends by
  # invoking /code-review -- so the review is part of the iteration, not a
  # second manual pass. codex has no such skill, so it gets the steps inline.
  if [[ "$TOOL" == "claude" ]]; then
    cat <<EOF
/implement GitHub issue #$num in $REPO: "$title"
Branch off of the current branch.

Read the ticket first: \`gh issue view $num --repo $REPO --comments\`. Read
CLAUDE.md and, as it directs, docs/architecture.md before changing any package
boundary, storage, or test seam.

Implement ONLY this ticket. Its acceptance criteria are the definition of done.
This epic is strictly behavior-preserving: no schema change, no migration, no
query rewritten while being moved, no CLI output or API shape changed. Do not
modify anything under e2e/ except e2e/harness, and only if this ticket says so.
Do not regenerate a frozen fixture.

Commit to the current branch. Do NOT push and do NOT open a pull request; the
driver script does that after it verifies your work.

If the ticket is already done, or you are blocked and cannot safely unblock
yourself, say why and output <promise>STOP</promise>.
EOF
  else
    cat <<EOF
$implement GitHub issue #$num in $REPO: "$title"
Branch off of the current branch.

Read the ticket first: \`gh issue view $num --repo $REPO --comments\`. Read
AGENTS.md and docs/architecture.md before changing any package boundary,
storage, or test seam. Use TDD at pre-agreed seams. Run typechecking and
individual test files as you go, and the full suite once at the end.

Implement ONLY this ticket; its acceptance criteria are the definition of done.
This epic is strictly behavior-preserving: no schema change, no migration, no
query rewritten while being moved, no CLI output or API shape changed. Do not
modify anything under e2e/ except e2e/harness, and only if this ticket says so.

Commit to the current branch. Do NOT push and do NOT open a pull request.

If the ticket is already done, or you are blocked and cannot safely unblock
yourself, say why and output <promise>STOP</promise>.
EOF
  fi
}

run_agent() {
  local wt="$1" prompt="$2" model="$3" effort="$4"

  if [[ "$TOOL" == "claude" ]]; then
    local args=()
    if [[ $YOLO -eq 1 ]]; then
      args+=(--dangerously-skip-permissions)
    else
      args+=(--permission-mode acceptEdits)
    fi
    [[ -n "$model" ]] && args+=(--model "$model")
    [[ -n "$effort" ]] && args+=(--effort "$effort")
    (cd "$wt" && claude "${args[@]}" -p "$prompt")
  else
    local args=(--cd "$wt" --approve-for-me)
    [[ -n "$model" ]] && args+=(--model "$model")
    [[ -n "$effort" ]] && args+=(-c "model_reasoning_effort=\"$effort\"")
    codex exec "${args[@]}" "$prompt"
  fi
}

# ---------------------------------------------------------------------------
# Outcomes
# ---------------------------------------------------------------------------
hand_back() {
  local num="$1" reason="$2" log="$3"

  # CLAUDE.md names ready-for-human as canonical, but the label does not exist
  # in the repo yet; create it on first use rather than failing here.
  gh label create ready-for-human --repo "$REPO" --color "D93F0B" \
    --description "Agent attempted and stopped; needs a human" 2>/dev/null || true

  gh issue edit "$num" --repo "$REPO" \
    --add-label ready-for-human --remove-label ready-for-agent >/dev/null

  gh issue comment "$num" --repo "$REPO" --body "$(cat <<EOF
Unattended run stopped: **$reason**

Branch \`ticket/$num\` is left in place for inspection. Tail of the run log:

\`\`\`
$(tail -40 "$log")
\`\`\`
EOF
)" >/dev/null

  say "  ticket #$num handed back to a human ($reason)"
}

open_pr() {
  local wt="$1" num="$2" title="$3"

  (cd "$wt" && git push -u origin "ticket/$num" >/dev/null 2>&1)
  (cd "$wt" && gh pr create --repo "$REPO" --base "$BASE_BRANCH" --head "ticket/$num" \
    --title "$title" \
    --body "$(cat <<EOF
Closes #$num.

Implemented by \`ticket-afk.sh\` and gated on the same checks CI runs --
\`gofmt\`, \`go vet ./...\`, \`go test ./internal/... ./cmd/...\`, a frontend
build (\`npm ci && npm run build\`), and the e2e suite against that build --
plus a check that no e2e test file or frozen fixture was modified.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
EOF
)")
}

# ---------------------------------------------------------------------------
# Main loop
# ---------------------------------------------------------------------------
git -C "$ROOT_DIR" fetch origin "$BASE_BRANCH" --quiet

say "Working epic #$EPIC with $TOOL for up to $ITERATIONS iteration(s) against $BASE_BRANCH."

if [[ $YOLO -eq 1 && "$TOOL" == "claude" ]]; then
  say "Permissions: --dangerously-skip-permissions (unattended). Pass --safe to opt out."
  say "             Agent is confined to a worktree under $WORKTREE_PARENT."
else
  say "Permissions: prompts enabled; this run is not unattended."
fi

for ((i = 1; i <= ITERATIONS; i++)); do
  say ""
  say "=== Iteration $i / $ITERATIONS ==="

  # Tickets #37 and #39 both edit internal/tradelog/offers/*_test.go -- #37
  # moves the raw-handle callers out of the files #39 is splitting. The
  # dependency graph correctly says neither blocks the other, but branching
  # both off main earns a rebase. Refuse to stack unmerged work by default.
  if [[ $PARALLEL -eq 0 ]]; then
    if ! inflight="$(gh_retry pr list --repo "$REPO" --state open --json headRefName \
        --jq '[.[] | select(.headRefName | startswith("ticket/"))] | length')"; then
      echo "Error: could not list open PRs from GitHub." >&2
      exit 1
    fi
    if [[ "$inflight" != "0" ]]; then
      say "Refusing to start: $inflight ticket/* PR(s) still open."
      say "Merge them (so the next ticket branches off their work), or pass --parallel."
      exit 0
    fi
  fi

  if ! NUM="$(next_ticket)"; then
    say "Frontier is empty: no unblocked, unassigned ready-for-agent ticket under #$EPIC."
    say "Stopping after $((i - 1)) iteration(s)."
    exit 0
  fi

  BODY="$(ticket_field "$NUM" body)"
  TITLE="$(ticket_field "$NUM" title)"
  TICKET_MODEL="${MODEL:-$(ticket_model "$BODY")}"
  TICKET_EFFORT="${EFFORT:-$(ticket_effort "$BODY")}"
  WT="$WORKTREE_PARENT/osrs-ticket-$NUM"
  LOG="$LOG_DIR/ticket-$NUM.log"

  say "  ticket:   #$NUM $TITLE"
  say "  model:    ${TICKET_MODEL:-<tool default>} / effort ${TICKET_EFFORT:-<tool default>}"
  say "  worktree: $WT"
  say "  log:      $LOG"

  if [[ $DRY_RUN -eq 1 ]]; then
    say "  (dry run: no claim, no worktree, no agent, no PR)"
    DRY_SEEN="$DRY_SEEN$NUM "
    continue
  fi

  gh issue edit "$NUM" --repo "$REPO" --add-assignee @me >/dev/null
  [[ -e "$WT" ]] && { echo "Error: worktree path already exists: $WT" >&2; exit 1; }
  git -C "$ROOT_DIR" worktree add -b "ticket/$NUM" "$WT" "origin/$BASE_BRANCH" >/dev/null

  : > "$LOG"
  PROMPT="$(build_prompt "$NUM" "$TITLE")"

  set +e
  run_agent "$WT" "$PROMPT" "$TICKET_MODEL" "$TICKET_EFFORT" 2>&1 | tee -a "$LOG"
  agent_status=${PIPESTATUS[0]}
  set -e

  if grep -q "<promise>STOP</promise>" "$LOG"; then
    hand_back "$NUM" "agent stopped and asked for a human" "$LOG"
    [[ $KEEP_GOING -eq 1 ]] && continue
    exit 0
  fi

  if [[ $agent_status -ne 0 ]]; then
    hand_back "$NUM" "agent exited non-zero ($agent_status)" "$LOG"
    [[ $KEEP_GOING -eq 1 ]] && continue
    exit 1
  fi

  if [[ -z "$(git -C "$WT" log --oneline "origin/$BASE_BRANCH..HEAD")" ]]; then
    hand_back "$NUM" "agent made no commits" "$LOG"
    [[ $KEEP_GOING -eq 1 ]] && continue
    exit 1
  fi

  set +e
  run_gate "$WT" "$NUM" "$LOG"
  gate_status=$?
  set -e

  if [[ $gate_status -ne 0 ]]; then
    hand_back "$NUM" "gate failed: $GATE_FAILURE" "$LOG"
    [[ $KEEP_GOING -eq 1 ]] && continue
    exit 1
  fi

  say "  gate green; opening PR"
  open_pr "$WT" "$NUM" "$TITLE"
done

say ""
say "Completed all $ITERATIONS iteration(s)."
