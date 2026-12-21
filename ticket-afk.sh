#!/usr/bin/env bash
# Work eligible GitHub tickets through independent review, CI and merge.
#
# It computes the unblocked frontier of an epic from GitHub's native dependency
# edges, picks the next ticket, and then drives that ticket all the way to a
# merged PR -- implement, open PR, review, fix, resolve base conflicts, ready,
# CI-fix, merge -- before moving to the next one.
#
# The PR is a draft for the whole review/fix loop, so pr-ci.yml skips its test
# jobs and only the required check fails until the head is ready. Only a head
# the review passed is marked ready for testing, and every push the driver
# makes returns the PR to draft first.
#
# Each iteration re-derives its phase from git, GitHub and the authenticated
# review record in the operator checkout. See docs/agents/review-records.md.
#
# It is deliberately NOT a gate. The implement agent runs the checks, pr-ci.yml
# is the authority on the ones that matter, and a local agent review is the
# second opinion. An earlier version ran the whole suite here before opening a
# PR; that came from epic #36, where every ticket was behavior-preserving, and
# it is wrong for a ticket that is *supposed* to add an e2e test.
#
# The review/fix decision logic is not here either: .github/scripts's
# gh-pr-state.mjs (gather), pr-automation.mjs (decide, purely),
# post-review-findings.mjs and finish-fix.mjs (execute) hold it, so this file
# only sequences phases and runs agents.
set -euo pipefail
# Only this process can activate unattended publication for a selected ticket.
unset TICKET_REVISION TICKET_EPIC
umask 077

usage() {
  cat <<'EOF'
Usage: ./ticket-afk.sh [epic-number] [options]

  ./ticket-afk.sh --check         Verify setup without claiming tickets
  ./ticket-afk.sh 783 --dry-run   List eligible tickets without writing
  ./ticket-afk.sh 783             Work the epic through merge on main
  ./ticket-afk.sh 783 --no-merge  Stop at the first mergeable PR

One-time setup
  Use a trusted driver checkout of zachjustice/quality-flipping-algorithm with origin set to
  that repository. Configure Git name, email and push access. Install Bash,
  Git, gh, jq, tar, Node.js 22+, a Linux Docker engine with 2 CPUs and 4 GiB
  memory, Claude Code with --restricted and Codex with --ignore-user-config.
  Run gh auth login, claude auth login and codex login. Grant GitHub Actions
  read and Contents, Issues and Pull requests write access. For unattended
  work unset AGENT_EXCHANGE and run --check. Normal startup repeats these
  checks and caches the worker image locally. Allow several minutes initially.
  The initial build uses Docker Hub, nodejs.org, proxy.golang.org and npm.
  Read-only checks verify repository access. Token writes and branch rules
  are enforced when publishing.

What a run authorizes
  The driver takes open direct sub-issues labelled ready-for-agent with no
  open blockers. Your assigned tickets come first, then unassigned tickets
  in sibling order. The default epic is 36. Starting a run authorizes routine
  publication. Merges to main can deploy to production. --no-merge still
  pushes, opens PRs and runs CI.

  GitHub User IDs control trust. The default is the repository owner. Set
  TICKET_TRUSTED_USER_IDS in the operator shell to add comma-separated node
  IDs from gh api users/LOGIN --jq .node_id. Verify each identity first.
  The driver pins issue revisions and filters discussion. Each provider
  works through an offline Docker shell with cached Go and npm dependencies.
  Only the driver publishes. It requires independent review and passing
  applicable CI on the same head. Main must require branches to be up to
  date before merging, so GitHub enforces the base check at merge time.
  After both providers hit quota it waits
  and retries. Runner, workflow, approval, deployment and unfamiliar changes
  require a maintainer. Independent routine tickets continue after a hold.

Recovery
  Read the final summary and .scratch/afk-logs/ticket-N.log in this checkout.
  Keep .scratch private and intact. After interruption confirm no other
  driver or child is running, then repeat the same command and options.
  Remove an empty stale ticket-afk-N.lock in the Git common directory only
  after confirming its owner has stopped. Do not discard worktrees or
  authorization records to clear a hold.

  Inspect the ticket, worktree, PR and current instructions before requeue.
  Run ./ticket-afk.sh --requeue N --dry-run to inspect remaining holds.
  After resolving them run ./ticket-afk.sh --requeue N and restart the epic.
  This spends needs-human findings and reselects inputs. Retry limits and
  PR identity checks remain. A moved head or incompatible base needs manual
  reconciliation. For a fresh start, preserve the old work for inspection
  and create a new ticket. Keep private research reports supervised.

Options
  --check               Check setup only. May build the cached image.
  --epic N              Same as the positional epic number
  --max-tickets N       Limit selected tickets, including holds
  --tool claude|codex   Try this provider first for implementation (claude)
  --model MODEL         Override the ticket model (default opus)
  --effort LEVEL        Override the ticket effort (default medium)
  --worktree-dir DIR    Parent of ticket worktrees (default checkout parent)
  --base-branch BRANCH  Use a supervised target other than main
  --parallel            Permit unrelated PRs in supervised mode too
  --keep-going          Continue past holds in supervised mode too
  --safe                Request extra checks in supervised image clients
  --requeue N           Release resolved holds on one ticket
  --dry-run             Read-only preview of selection or requeue
  --no-merge            Publish through successful review and CI, then stop

Supervised operations
  Research, non-main targets and AGENT_EXCHANGE=1 require operator approval.
  For research, stage only approved pseudonymized copies or market snapshots
  in .scratch/agent-data/ticket-N/. Inspect the exact result and publication
  target in .scratch/agent-output-previews/ticket-N/ before appending its
  digest to .scratch/approved-agent-outputs and rerunning. For supervised
  exchange see docs/agents/issue-tracker.md.

EOF
}

# pwd -P, not pwd: every .github/scripts module guards its main() with
# `import.meta.url === pathToFileURL(resolve(process.argv[1])).href`, and
# import.meta.url is the realpath. Hand one of them a path that reaches it
# through a symlink (/var -> /private/var, or a symlinked checkout) and the guard
# quietly fails, main() never runs, and the module exits 0 having printed
# nothing -- which reads here as "derive_phase produced no phase".
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO="zachjustice/quality-flipping-algorithm"
SCRIPTS_DIR="$ROOT_DIR/.github/scripts"
PROMPTS_DIR="$ROOT_DIR/.github/prompts"
TOOL="claude"
MODEL=""
EFFORT=""
# What a ticket runs at when neither --model/--effort nor its own "Model and
# effort" section says otherwise.
DEFAULT_MODEL="opus"
DEFAULT_EFFORT="medium"
EPIC="36"
MAX_TICKETS=""
BASE_BRANCH="main"
WORKTREE_PARENT="$(dirname "$ROOT_DIR")"
PARALLEL=0
KEEP_GOING=0
YOLO=1
NO_MERGE=0
DRY_RUN=0
CHECK_SETUP=0
REQUEUE=""
POSITIONAL=()

# The review phase is pinned so that a model default changing elsewhere never
# changes how a PR is judged.
REVIEW_MODEL="gpt-6-sol"
REVIEW_EFFORT="high"
REVIEW_ENGINE="codex"

# A red CI gets its own budget, separate from pr-automation.mjs's ATTEMPT_CAP,
# and derive-phase.mjs consults it BEFORE decideReview, which treats red CI as
# ready-for-human outright.
CI_FIX_CAP="${CI_FIX_CAP:-2}"
# Red CI after the implement agent already ran the suite means something
# non-obvious, and there is no finding to read a tier off, so ci-fix runs deep.
CI_FIX_MODEL="${CI_FIX_MODEL:-gpt-6-sol}"
CI_FIX_EFFORT="${CI_FIX_EFFORT:-high}"

# Backstop against a phase that somehow neither advances nor terminates. The
# real bounds are ATTEMPT_CAP (fix rounds) and CI_FIX_CAP (ci-fix rounds); this
# only exists so a bug cannot spin forever unattended.
PHASE_CAP="${PHASE_CAP:-24}"
# How long run_wait_ci polls for a conclusive PR CI.
CI_WAIT_LIMIT="${CI_WAIT_LIMIT:-1800}"
CI_POLL_INTERVAL="${CI_POLL_INTERVAL:-30}"
# How long a ready PR may show no run that can carry a verdict before
# run_wait_ci decides the ready_for_review run is not coming. GitHub creates it
# within seconds.
CI_KICK_AFTER="${CI_KICK_AFTER:-120}"
# GitHub may briefly keep the old mergeability verdict after a resolved head
# lands. This wait is inside one conflict pass, not charged to PHASE_CAP.
CONFLICT_WAIT_LIMIT="${CONFLICT_WAIT_LIMIT:-120}"
CONFLICT_POLL_INTERVAL="${CONFLICT_POLL_INTERVAL:-5}"
# Used only when an engine names no reset time of its own.
LIMIT_RETRY_INTERVAL="${LIMIT_RETRY_INTERVAL:-600}"
# run-agent.sh's EX_TEMPFAIL: both engines reported a usage limit.
EXIT_USAGE_LIMIT=75
# run-agent.sh's: every engine said it could not carry out the review.
EXIT_REVIEW_ABORTED=76
# Required inputs await operator approval. Leave the ticket ready to resume.
EXIT_INPUT_APPROVAL=77
EXIT_INPUT_HOLD=78
# From run-agent.sh: a provider is signed out. Every later ticket would fail the
# same way, so the run stops with this ticket resumable instead of handing back.
EXIT_SIGNED_OUT=79
# A verified forward move of main requires a fresh phase observation.
EXIT_BASE_ADVANCED=80
EXIT_BASE_CONFLICT=81
APPROVAL_FILE="$ROOT_DIR/.scratch/approved-agent-inputs"

# Statuses that end the ticket's phase loop without a hand-back.
stops_run() {
  [[ $1 -eq $EXIT_INPUT_APPROVAL || $1 -eq $EXIT_INPUT_HOLD || $1 -eq $EXIT_SIGNED_OUT ]]
}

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
    --max-tickets)
      [[ $# -ge 2 ]] || { echo "Error: --max-tickets requires a value." >&2; exit 1; }
      MAX_TICKETS="$2"; shift 2 ;;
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
    --no-merge)   NO_MERGE=1; shift ;;
    --dry-run)    DRY_RUN=1; shift ;;
    --check)      CHECK_SETUP=1; shift ;;
    --requeue)
      [[ $# -ge 2 ]] || { echo "Error: --requeue requires an issue number." >&2; exit 1; }
      REQUEUE="$2"; shift 2 ;;
    -h|--help)    usage; exit 0 ;;
    --*)
      echo "Error: unknown option: $1" >&2
      usage >&2
      exit 1 ;;
    *)
      POSITIONAL+=("$1"); shift ;;
  esac
done

[[ ${#POSITIONAL[@]} -le 1 ]] || { usage >&2; exit 1; }

[[ ${#POSITIONAL[@]} -eq 1 ]] && EPIC="${POSITIONAL[0]}"

[[ -z "$MAX_TICKETS" || "$MAX_TICKETS" =~ ^[1-9][0-9]*$ ]] || {
  echo "Error: --max-tickets must be a positive integer." >&2
  exit 1
}
[[ "$EPIC" =~ ^[1-9][0-9]*$ ]] || {
  echo "Error: epic must be an issue number." >&2
  exit 1
}
[[ -z "$REQUEUE" || "$REQUEUE" =~ ^[1-9][0-9]*$ ]] || {
  echo "Error: --requeue must be an issue number." >&2
  exit 1
}
if [[ "$EPIC" == 771 && $DRY_RUN -eq 0 && -z "$REQUEUE" ]]; then
  echo 'Handle CI experiments under #771 manually.' >&2
  exit 1
fi

[[ "$TOOL" == "claude" || "$TOOL" == "codex" ]] || {
  echo "Error: --tool must be one of: claude, codex" >&2
  exit 1
}

# gh, git and node are hard requirements -- node runs the shared decision
# scripts. The Go and frontend toolchains are NOT: the local gate that needed
# them is gone, and the agent brings its own opinion about how to verify.
for cmd in gh git node jq tar; do
  command -v "$cmd" >/dev/null 2>&1 || {
    echo "Install $cmd and put it on PATH, then rerun --check." >&2
    exit 1
  }
done
if [[ $CHECK_SETUP -eq 1 && ( $DRY_RUN -eq 1 || -n "$REQUEUE" ) ]]; then
  echo "Run --check separately from dry runs and requeues." >&2
  exit 1
fi

RUN_AGENT_SAFE=0
[[ $YOLO -eq 0 ]] && RUN_AGENT_SAFE=1
export RUN_AGENT_SAFE

LOG_DIR="$ROOT_DIR/.scratch/afk-logs"
if [[ $DRY_RUN -ne 1 ]] && ! mkdir -p "$LOG_DIR"; then
  echo "Check write access to $LOG_DIR before retrying." >&2
  exit 1
fi

say() { printf '%s\n' "$*"; }

# Terminal AND the ticket log, so the timeline a `tail -f` shows is complete.
# Only safe once LOG is set, i.e. inside work_ticket and the phases.
log_say() { printf '%s\n' "$*" | tee -a "$LOG"; }

# Four phases push the ticket branch and each has to name its own failure. The
# status comes from PIPESTATUS[0] because the push is piped into tee, where `$?`
# is tee's. Extra git arguments (open-pr's `-u`) go after the failure message.
push_branch() {
  local wt="$1" num="$2" failure="$3"
  local head
  head="$(cat "$RUNNER_TEMP/approved-head")" || return "$EXIT_INPUT_APPROVAL"
  if [[ ! "$head" =~ ^[a-f0-9]{40}$ || "$(git -C "$wt" rev-parse HEAD)" != "$head" ]]; then
    return "$EXIT_INPUT_APPROVAL"
  fi
  if [[ -n "${TICKET_REVISION:-}" ]]; then
    publication push
    return $?
  fi
  git -C "$wt" push "${@:4}" origin "$head:refs/heads/ticket/$num" 2>&1 | tee -a "$LOG"
  if [[ ${PIPESTATUS[0]} -ne 0 ]]; then
    PHASE_FAILURE="$failure"
    return 1
  fi
  return 0
}

# Every push onto an open PR lands on a draft. Pushed onto a ready PR, the new
# head would start a CI run while it waits for the re-review that may well
# replace it; on a draft only the required check runs until run_ready
# marks the PR ready.
# `gh pr ready --undo` on a draft is a no-op, so nothing here asks first.
push_to_draft() {
  local wt="$1" num="$2" pr="$3" failure="$4"
  publication check || return $?
  if ! gh_retry pr ready "$pr" --repo "$REPO" --undo >> "$LOG" 2>&1; then
    PHASE_FAILURE="could not return PR #$pr to draft, so nothing was pushed"
    return 1
  fi
  push_branch "$wt" "$num" "$failure"
}

# Every phase entry prints one of these, so `tail -f` on a ticket log reads as a
# timeline rather than an undifferentiated wall of agent output.
banner() {
  local num="$1" phase="$2" detail="${3:-}"
  {
    printf '\n'
    printf '=== #%s %s %s %s\n' "$num" "$phase" "$(date '+%Y-%m-%d %H:%M:%S')" "$detail"
  } | tee -a "$LOG"
}

# ---------------------------------------------------------------------------
# gh wrapper
#
# GitHub's GraphQL endpoint, which `gh issue list` and `gh pr list` use, is
# intermittently unreachable from here (observed: `dial tcp ...: i/o timeout`
# after ~30s, succeeding again seconds later on retry). Every gh call the
# frontier and phase decisions depend on goes through this retrying wrapper,
# and its callers check its exit status explicitly: frontier_candidates used to
# feed a process substitution, where a bare gh failure is invisible to `set -e`
# and reads as "zero candidates" -- indistinguishable from a genuinely empty
# frontier. A network blip should abort loudly, not hand a ticket back to a
# human or silently stop the loop.
#
# Two gh calls deliberately stay raw, because for them a non-zero status is
# information rather than a blip: `gh pr create` (fails when the PR already
# exists, which run_open_pr reads as a relaunch) and `gh run view --log-failed`
# (best-effort log tail). Retrying those would turn a normal answer into a
# multi-second stall.
# ---------------------------------------------------------------------------
GH_RETRIES=4
GH_RETRY_DELAY=5

gh_retry() {
  local attempt=1 out status
  while :; do
    if out="$(gh "$@" 2>&1)"; then
      printf '%s' "$out"
      return 0
    else
      status=$?
    fi
    if [[ $attempt -ge $GH_RETRIES ]]; then
      printf '%s\n' "$out" >&2
      return "$status"
    fi
    echo "gh $* failed (attempt $attempt/$GH_RETRIES), retrying in ${GH_RETRY_DELAY}s..." >&2
    sleep "$GH_RETRY_DELAY"
    attempt=$((attempt + 1))
  done
}

# The login this driver claims tickets as. A ticket already assigned to it was
# claimed by a previous run of this same loop, which is what lets a killed run
# resume; anyone else's assignment still means hands off.
if ! GH_LOGIN="$(gh_retry api user --jq '.login')" || [[ -z "$GH_LOGIN" ]]; then
  echo "GitHub login unavailable. Run gh auth login for github.com and retry." >&2
  exit 1
fi

# Read-only permission checks cannot guarantee a future token write. The
# publication path still verifies identity and fails closed on rejected writes.
if [[ -z "$REQUEUE" && $DRY_RUN -eq 0 ]]; then
  if [[ "${AGENT_EXCHANGE:-}" != 1 && "$BASE_BRANCH" == main ]]; then
    if ! node -e 'process.exit(Number(process.versions.node.split(".")[0]) >= 22 ? 0 : 1)'; then
      echo "Install Node.js 22 or newer, then rerun --check." >&2
      exit 1
    fi
    if ! (cd "$ROOT_DIR" && node "$SCRIPTS_DIR/ticket-publication.mjs" origin "$REPO" &&
        git var GIT_COMMITTER_IDENT >/dev/null && git var GIT_AUTHOR_IDENT >/dev/null &&
        git ls-remote --exit-code origin refs/heads/main >/dev/null); then
      echo "Check origin points to github.com/$REPO, Git authentication and user.name/user.email. Retry --check." >&2
      exit 1
    fi
    if [[ "$(gh api "repos/$REPO" --jq '.permissions.push')" != true ]]; then
      echo "Grant the signed-in gh account write access to $REPO and retry --check." >&2
      exit 1
    fi
    if ! gh api "repos/$REPO/actions/runs?per_page=1" --silent; then
      echo "Grant your gh token Actions read access for $REPO and retry --check." >&2
      exit 1
    fi
  fi
  AGENT_IMAGE="$(bash "$SCRIPTS_DIR/agent-setup.sh")"
  export AGENT_IMAGE
  if [[ $CHECK_SETUP -eq 1 ]]; then
    if [[ "${AGENT_EXCHANGE:-}" == 1 || "$BASE_BRANCH" != main ]]; then
      say "Supervised worker setup passed. For unattended checks unset AGENT_EXCHANGE and use main."
    else
      say "Setup checks passed. Run ./ticket-afk.sh EPIC to start. No tickets were claimed."
    fi
    exit 0
  fi
fi

# ---------------------------------------------------------------------------
# Frontier
#
# Native direct children define membership; the API's sibling order defines
# scheduling order within each assignment group. Operator-assigned tickets go
# first so a killed run can resume its claimed work.
# ---------------------------------------------------------------------------
frontier_candidates() {
  local pages epic="${1:-$EPIC}" include_held="${2:-false}"
  if ! pages="$(gh_retry api --paginate --slurp \
      "repos/$REPO/issues/$epic/sub_issues?per_page=100")"; then
    return 1
  fi
  jq -r --arg repo "https://api.github.com/repos/$REPO" --arg login "$GH_LOGIN" --argjson includeHeld "$include_held" '
    [ .[][] |
      select(.repository_url == $repo and .state == "open") |
      select(any(.labels[]; .name == "ready-for-agent" or ($includeHeld and .name == "ready-for-human"))) |
      select(($includeHeld | not) or all(.labels[]; .name != "research")) |
      {number, mine: any(.assignees[]; .login == $login),
       free: (.assignees | length == 0)} |
      select(.mine or .free)
    ] |
    ((map(select(.mine))) + (map(select(.free)))) | .[].number
  ' <<< "$pages"
}

# Open ticket/* PRs as bare ticket numbers, for the inflight guard.
inflight_tickets() {
  gh_retry pr list --repo "$REPO" --state open --json headRefName \
    --jq '[.[] | select(.headRefName | startswith("ticket/"))
           | .headRefName | ltrimstr("ticket/")] | .[]'
}

# A sub-issue list can lag a label edit. A direct issue read is the
# current disposition for both frontier selection and the open-PR guard.
TICKET_READY_NOW=0
TICKET_HUMAN_NOW=0
TICKET_RESEARCH_NOW=0
ticket_labels_now() {
  local num="$1" labels
  if ! labels="$(gh_retry issue view "$num" --repo "$REPO" --json labels \
      --jq '[.labels[].name] | join(",")')"; then
    echo "Error: could not read #$num's current labels." >&2
    exit 1
  fi
  TICKET_READY_NOW=0
  TICKET_HUMAN_NOW=0
  TICKET_RESEARCH_NOW=0
  [[ ",$labels," == *",research,"* ]] && TICKET_RESEARCH_NOW=1
  [[ ",$labels," == *",ready-for-agent,"* ]] && TICKET_READY_NOW=1
  [[ ",$labels," == *",ready-for-human,"* ]] && TICKET_HUMAN_NOW=1
  return 0
}

# Sets OPEN_BLOCKERS; returns non-zero if GitHub could not be reached. Never
# called in a command substitution: an `exit 1` in there would exit only the
# subshell and its empty output would read as "blocked", turning an outage into
# "everything left is blocked" and a silent, successful-looking stop.
OPEN_BLOCKERS=""

open_blockers() {
  OPEN_BLOCKERS=""
  if ! OPEN_BLOCKERS="$(gh_retry api "repos/$REPO/issues/$1" \
      --jq '.issue_dependencies_summary.blocked_by |
        if type == "number" and . >= 0 and floor == . then .
        else error("missing or invalid open-blocker count") end')"; then
    echo "Error: could not fetch #$1's blocker count from GitHub." >&2
    return 1
  fi
  if [[ ! "$OPEN_BLOCKERS" =~ ^[0-9]+$ ]]; then
    echo "Error: #$1's blocker count was not a number: '$OPEN_BLOCKERS'" >&2
    return 1
  fi
  return 0
}

# Tickets this run has already taken. The loop runs until the frontier is empty,
# so it must never take one twice: a dry run claims nothing, and a merged ticket
# can still read as open and ready -- GitHub closes it only when the PR merges
# into the default branch, and the sub-issue list can lag the close.
TAKEN=" "
BLOCKED_SEEN=0
NEXT_TICKET=""

# Sets NEXT_TICKET and returns 0, or returns 1 when the frontier is empty (with
# BLOCKED_SEEN counting the ready-for-agent tickets that are merely blocked).
# Deliberately NOT called in a command substitution: BLOCKED_SEEN would be lost
# in the subshell, and worse, open_blockers' `exit 1` on a GitHub outage would
# exit only that subshell and read as "the frontier is empty".
next_ticket() {
  local n candidates
  BLOCKED_SEEN=0
  BLOCKED_TICKETS=""
  NEXT_TICKET=""
  if ! candidates="$(frontier_candidates)"; then
    echo "Error: could not list frontier candidates from GitHub." >&2
    exit 1
  fi
  while read -r n; do
    [[ -z "$n" ]] && continue
    if [[ "$TAKEN" == *" $n "* ]]; then continue; fi
    ticket_labels_now "$n"
    # The sub-issue response may still contain a ticket just handed back in this
    # process. Never reselect it solely because that index has not caught up.
    if [[ $TICKET_READY_NOW -eq 0 || $TICKET_HUMAN_NOW -eq 1 ]]; then continue; fi
    if ! open_blockers "$n"; then
      exit 1
    fi
    if [[ "$OPEN_BLOCKERS" == "0" ]]; then
      NEXT_TICKET="$n"
      return 0
    fi
    BLOCKED_SEEN=$((BLOCKED_SEEN + 1))
    BLOCKED_TICKETS="$BLOCKED_TICKETS $n"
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

# Read "**Opus 5.5, high effort.**" out of the ticket's own Model and effort
# section. Falls back to the engine default when a ticket carries no annotation
# -- which, unannotated grep failure under `pipefail`, would otherwise make the
# function return non-zero and (via `VAR="${X:-$(fn)}"` at the top level)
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
# Worktree
#
# Reused rather than refused: a relaunch always finds the worktree it left
# behind, and phase derivation is what decides whether that worktree needs an
# implement run or is already three phases in. Only a genuine collision -- a
# path that exists but is not this ticket's branch -- is fatal.
# ---------------------------------------------------------------------------
# Custom-path clones keep the driver's existing per-ticket directory contract.
# Linux and unmanaged checkouts continue to use ordinary Git worktrees.
use_clove_worktrees() {
  [[ "$(uname -s)" == Darwin ]] && command -v clove >/dev/null 2>&1 &&
    clove -C "$ROOT_DIR" status --json 2>/dev/null | jq -e '.golden != null' >/dev/null
}

ensure_worktree() {
  local num="$1" wt="$2" on
  local branch="ticket/$num"

  if [[ -d "$wt" ]] && ! git -C "$wt" rev-parse --is-inside-work-tree >/dev/null 2>&1 &&
     use_clove_worktrees; then
    # Remount a registered clone after an interrupted run or a reboot.
    if clove -C "$ROOT_DIR" ls --json | jq -e --arg path "$(cd "$wt" && pwd -P)" \
      --arg branch "$branch" 'any(.[]; .path == $path and .branch == $branch)' >/dev/null; then
      clove -C "$ROOT_DIR" mount "$wt" >/dev/null
    fi
  fi

  if [[ -e "$wt" ]]; then
    if ! on="$(git -C "$wt" rev-parse --abbrev-ref HEAD 2>/dev/null)"; then
      echo "Error: $wt exists but is not a git worktree." >&2
      exit 1
    fi
    if [[ "$on" != "$branch" ]]; then
      echo "Error: $wt is on '$on', not '$branch'. Refusing to reuse it." >&2
      exit 1
    fi
    log_say "  reusing worktree $wt (on $branch)"
    return 0
  fi

  if use_clove_worktrees; then
    clove -C "$ROOT_DIR" new "$branch" --base "origin/$BASE_BRANCH" --path "$wt" --no-fetch --json >/dev/null || exit 1
    log_say "  clove worktree $wt on $branch"
    return 0
  fi

  if git -C "$ROOT_DIR" show-ref --verify --quiet "refs/heads/$branch"; then
    # The branch outlived its worktree (a previous run removed the tree, or the
    # operator pruned it). Check it out again rather than starting over.
    git -C "$ROOT_DIR" worktree add "$wt" "$branch" >/dev/null
    log_say "  re-attached worktree $wt to existing $branch"
  elif git -C "$ROOT_DIR" show-ref --verify --quiet "refs/remotes/origin/$branch"; then
    git -C "$ROOT_DIR" worktree add -b "$branch" "$wt" "origin/$branch" >/dev/null
    log_say "  worktree $wt from origin/$branch"
  else
    git -C "$ROOT_DIR" worktree add -b "$branch" "$wt" "origin/$BASE_BRANCH" >/dev/null
    log_say "  worktree $wt from origin/$BASE_BRANCH"
  fi
}

# --force because a used worktree is full of gitignored build output (bin/flip,
# web/dist, node_modules) that `git worktree remove` refuses to discard.
drop_worktree() {
  local num="$1" wt="$2"
  if [[ -e "$wt" ]]; then
    if use_clove_worktrees; then
      # Clove owns the mounted image and also supports removing plain worktrees.
      if ! clove -C "$ROOT_DIR" remove --force --keep-branch "$wt" >/dev/null; then
        log_say "  could not remove $wt; branch kept"
        return 0
      fi
    else
      git -C "$ROOT_DIR" worktree remove --force "$wt" >/dev/null 2>&1 || true
    fi
  fi
  git -C "$ROOT_DIR" branch -D "ticket/$num" >/dev/null 2>&1 || true
}

# ---------------------------------------------------------------------------
# Phase derivation
#
# The whole state machine, derived at ticket entry from Git, GitHub and operator records.
# Sets PHASE and PHASE_REASON; called directly (never in a command
# substitution) so those assignments survive.
# ---------------------------------------------------------------------------
PHASE=""
PHASE_REASON=""
PR_NUMBER=""
STATE_FILE=""

pr_for_branch() {
  # --state all, so a merged or closed PR is recognized rather than looking
  # like a branch that never got one.
  gh_retry pr list --repo "$REPO" --head "ticket/$1" --state all \
    --limit 1 --json number,state,headRefOid,baseRefName
}

OBSERVED=""

# Gathers the observations derive-phase.mjs decides from into OBSERVED, and sets
# PR_NUMBER, STATE_FILE and CI_FIX_ROUNDS. Called directly (never in a command
# substitution) so those assignments survive.
#
# The decision itself is deliberately not here: .github/scripts/derive-phase.mjs
# is a pure function over these observations, with the whole table under test in
# derive-phase.test.mjs. This function's only job is turning git and gh output
# into that input -- if a branch condition starts appearing in this bash, it
# belongs in the module instead.
#
# With a third argument of "any-open-pr", PR state is gathered for any open PR,
# not only one at the local head: --requeue has to see a handed-back PR's labels
# and findings even when the local branch is ahead of it, or has no worktree.
observe_ticket() {
  local num="$1" wt="$2" scope="${3:-}" persist_state="${4:-true}"
  local branch="ticket/$num"
  local pr_json="null" state_json="null" head_sha=""
  OBSERVED=""
  PR_NUMBER=""
  STATE_FILE="$LOG_DIR/state-$num.json"

  CI_FIX_ROUNDS=0
  local has_branch=false has_worktree=false has_commits=false merge_in_progress=false
  if git -C "$ROOT_DIR" show-ref --verify --quiet "refs/heads/$branch" \
     || git -C "$ROOT_DIR" show-ref --verify --quiet "refs/remotes/origin/$branch"; then
    has_branch=true
  fi
  if [[ -d "$wt" ]]; then
    has_worktree=true
    head_sha="$(git -C "$wt" rev-parse HEAD)"
    if git -C "$wt" rev-parse -q --verify MERGE_HEAD >/dev/null 2>&1; then
      merge_in_progress=true
    fi
    if [[ -n "$(git -C "$wt" log --oneline "origin/$BASE_BRANCH..HEAD")" ]]; then
      has_commits=true
    fi
  fi

  if [[ "$has_commits" == "true" || "$scope" == "any-open-pr" ]]; then
    local prs
    if ! prs="$(pr_for_branch "$num")"; then
      echo "Error: could not list PRs for $branch." >&2
      return 1
    fi
    if [[ "$(printf '%s' "$prs" | jq 'length')" != "0" ]]; then
      pr_json="$(printf '%s' "$prs" | jq -c '.[0]')"
      PR_NUMBER="$(printf '%s' "$pr_json" | jq -r '.number')"
      # Only worth gathering for a PR still open at this head; derive-phase
      # short-circuits every other case before it looks at PR state.
      if [[ "$(printf '%s' "$pr_json" | jq -r '.state')" == "OPEN" \
            && ( "$scope" == "any-open-pr" \
                 || "$(printf '%s' "$pr_json" | jq -r '.headRefOid')" == "$head_sha" ) ]]; then
        if ! state_json="$(node "$SCRIPTS_DIR/gh-pr-state.mjs" "$PR_NUMBER" "$REPO")"; then
          echo "Error: could not gather PR #$PR_NUMBER's state." >&2
          return 1
        fi
        if ! jq -e --arg branch "$branch" --arg base "$BASE_BRANCH" --arg head "$(jq -r '.headRefOid' <<< "$pr_json")" \
          '.identity.branch == $branch and .identity.base == $base and .headSha == $head' <<< "$state_json" >/dev/null; then
          echo "Error: PR #$PR_NUMBER changed during observation." >&2
          return 1
        fi
        if [[ "$persist_state" == "true" ]]; then
          printf '%s\n' "$state_json" > "$STATE_FILE"
        fi
        CI_FIX_ROUNDS="$(printf '%s' "$state_json" | jq -r '.ciFixRounds // 0')"
      fi
    fi
  fi

  OBSERVED="$(jq -n \
    --argjson hasBranch "$has_branch" \
    --argjson hasWorktree "$has_worktree" \
    --argjson hasCommits "$has_commits" \
    --argjson mergeInProgress "$merge_in_progress" \
    --arg headSha "$head_sha" \
    --argjson pr "$pr_json" \
    --argjson state "$state_json" \
    --argjson ciFixCap "$CI_FIX_CAP" \
    '{hasBranch: $hasBranch, hasWorktree: $hasWorktree, hasCommits: $hasCommits,
      mergeInProgress: $mergeInProgress,
      headSha: $headSha, pr: $pr, state: $state,
      ciFixCap: $ciFixCap}')"
}

# Sets PHASE, PHASE_REASON, PR_NUMBER and STATE_FILE from observe_ticket.
derive_phase() {
  local num="$1" wt="$2"
  PHASE=""
  PHASE_REASON=""
  local persist=true
  if [[ $DRY_RUN -eq 1 ]]; then persist=false; fi
  observe_ticket "$num" "$wt" normal "$persist" || return 1
  decide_phase
}

decide_phase() {
  local line
  if ! line="$(printf '%s' "$OBSERVED" | node "$SCRIPTS_DIR/derive-phase.mjs")"; then
    echo "Error: could not derive a phase for #$num." >&2
    exit 1
  fi
  PHASE="${line%%$'\t'*}"
  PHASE_REASON="${line#*$'\t'}"
}

# ---------------------------------------------------------------------------
# Usage limits
#
# A usage limit must never reach hand_back. That is what burned tickets before:
# a rate-limited `claude -p` exits non-zero, the old script read that as "the
# agent wants a human", stripped ready-for-agent and commented on the issue.
# run-agent.sh signals a both-engines limit with EX_TEMPFAIL and leaves the
# engine's own message in agent-limit.txt; the operator started this script by
# hand, so there is no supervisor to relaunch it and the wait happens in
# process. Phase derivation is what makes that safe: after the wait the ticket
# re-enters at whatever phase it actually reached.
# ---------------------------------------------------------------------------
wait_for_limit() {
  local num="$1" phase="$2" limit_file="$RUNNER_TEMP/agent-limit.txt" delay=""
  local engine d source="" max_wait=21600 # parse-limit-reset.mjs's MAX_WAIT_SECONDS

  # Either engine recovering is enough to proceed, so wait on the earliest
  # reset either one named; an engine with no parseable time is ignored. Each
  # engine is parsed once so the banner's source is the engine that actually
  # produced the delay.
  for engine in claude codex; do
    [[ -s "$RUNNER_TEMP/agent-limit-$engine.txt" ]] || continue
    d="$(node "$SCRIPTS_DIR/parse-limit-reset.mjs" delay "$RUNNER_TEMP/agent-limit-$engine.txt" || true)"
    if [[ -n "$d" && ( -z "$delay" || $d -lt $delay ) ]]; then
      delay="$d"
      source="$engine"
    fi
  done
  if [[ -z "$delay" ]]; then
    delay="$LIMIT_RETRY_INTERVAL"
    banner "$num" "limit-wait" "both engines limited; no reset time given, retrying in ${delay}s"
  else
    local note=""
    [[ $delay -ge $max_wait ]] && note=", capped to 6h"
    banner "$num" "limit-wait" \
      "both engines limited; earliest reset in $((delay / 3600))h$(printf '%02d' $((delay % 3600 / 60)))m (${source})${note}"
  fi
  log_say "  phase was: $phase"
  # Provider diagnostics stay in the private log.
  if [[ -s "$limit_file" ]]; then
    tail -5 "$limit_file" >> "$LOG"
  fi

  # Not piped through tee: the spinner only draws when its stdout is a terminal.
  # Elsewhere it is silent, and the banner above and the line below are the
  # log's record of the wait.
  "$SCRIPTS_DIR/wait-spinner.sh" "$delay" "waiting out the usage limit"
  log_say "  usage limit wait is over; retrying the $phase phase"
}

# ---------------------------------------------------------------------------
# Phases
#
# Every phase that runs an agent goes through run_phase_agent, so the worktree
# cwd, the per-ticket scratch dir, the logging, and the status capture are
# written once. It returns the runner's status; EX_TEMPFAIL means both engines
# reported a usage limit and the caller must pass that up to work_ticket rather
# than treat it as a failure.
#
# For implementation the terminal shows trusted driver progress. Provider
# output stays in the private log until the operator reviews the preview.
# The trusted process never installs dependencies or executes checkout code.
# The immutable worker image supplies its own offline tools.
# Check the live frontier as well as the pinned instructions at publication
# boundaries. The private record follows this ticket across interrupted runs.
publication() {
  [[ -n "${TICKET_REVISION:-}" ]] || return 0
  local action="$1" candidates reason status
  verify_ticket_inputs "$NUM" || return $?
  if ! candidates="$(frontier_candidates)" || ! grep -qx "$NUM" <<< "$candidates" ||
      ! open_blockers "$NUM" || [[ "$OPEN_BLOCKERS" != 0 ]]; then
    PHASE_FAILURE="ticket eligibility or dependencies changed"
    return "$EXIT_INPUT_HOLD"
  fi
  ticket_labels_now "$NUM"
  if [[ $TICKET_READY_NOW -ne 1 || $TICKET_HUMAN_NOW -eq 1 || $TICKET_RESEARCH_NOW -eq 1 ]]; then
    PHASE_FAILURE="ticket eligibility changed"
    return "$EXIT_INPUT_HOLD"
  fi
  reason="$(cd "$WT" && node "$SCRIPTS_DIR/ticket-publication.mjs" "$action" "$REPO" "$NUM" "$PR_NUMBER" "$PHASE" 2>&1)" || {
    status=$?
    PHASE_FAILURE="${reason:-could not verify ticket publication}"
    if [[ $status -eq $EXIT_BASE_ADVANCED || $status -eq $EXIT_BASE_CONFLICT ]]; then
      log_say "  $PHASE_FAILURE"
      return "$status"
    fi
    return "$EXIT_INPUT_HOLD"
  }
}

approve_branch() {
  local phase="$1" wt="$2" pr="$3"
  shift 3
  ( cd "$wt" && node "$SCRIPTS_DIR/agent-publisher.mjs" "$phase" "$REPO" "$NUM" "$pr" "$BASE_BRANCH" "$@" ) \
    > "$RUNNER_TEMP/approved-head"
}

run_phase_agent() {
  local wt="$1" mode="$2" model="$3" effort="$4"
  local prompt_file="$5" out_file="$6" engine="$7"

  local approved_prompt="$RUNNER_TEMP/agent-prompt.md" history="${8:-}"
  {
    cat "$prompt_file" || return 1
    cat <<'EOF'

Use the approved GitHub context included with this prompt. Do not fetch issue,
pull request or review discussion yourself.
EOF
    printf '\n'
    jq -r '.context' <<< "$APPROVED_ISSUE" || return 1
    # pr-review.md identifies follow-ups by the final section.
    if [[ -n "$history" ]]; then
      printf '\n'
      cat "$history" || return 1
    fi
  } > "$approved_prompt" || return 1

  local phase="$PHASE" status
  local publisher=(node "$SCRIPTS_DIR/agent-publisher.mjs" "$phase" "$REPO" "$NUM" "${pr:-}" "$BASE_BRANCH"
    "$mode" "$model" "$effort" "$approved_prompt" "$out_file" "$engine")
  if [[ "$mode" == "implement" ]]; then
    ( cd "$wt" && "${publisher[@]}" ) 2>&1 >> "$LOG" | tee -a "$LOG"
    status="${PIPESTATUS[0]}"
  else
    ( cd "$wt" && "${publisher[@]}" ) >> "$LOG" 2>&1
    status=$?
    if [[ "$status" == "$EXIT_INPUT_APPROVAL" ]]; then
      say "  Agent paused. Inspect $LOG for the pending input or publication request."
    elif [[ "$status" == "$EXIT_SIGNED_OUT" ]]; then
      say "  A provider is signed out. See $LOG for which one."
    fi
  fi
  verify_ticket_inputs "$NUM" || return $?
  if [[ $status -eq 0 && -n "${TICKET_REVISION:-}" && ( "$PHASE" == implement || "$PHASE" == ci-fix ) ]] &&
      [[ "$(awk 'NF {last=$0} END {print last}' "$out_file")" != "OUTCOME: complete" ]]; then
    PHASE_FAILURE="worker did not confirm completion"
    return "$EXIT_INPUT_HOLD"
  fi
  if [[ $status -eq $EXIT_INPUT_HOLD ]]; then
    PHASE_FAILURE="sensitive or unverifiable worker change requires maintainer review"
  fi
  return "$status"
}

# Keep candidates in the driver checkout. The agent receives only the rendered
# prompt. Status 77 differs from a failed GitHub read: retrying cannot approve it.
agent_inputs() {
  local mode="$1" num="$2" attempt status
  shift 2
  for ((attempt=1; attempt<=GH_RETRIES; attempt++)); do
    if TICKET_INPUT_PIN="$INPUT_DIR/revision" node "$SCRIPTS_DIR/agent-inputs.mjs" "$mode" "$REPO" "$num" \
        "$APPROVAL_FILE" "$INPUT_DIR/$mode-inputs.json" "$@"; then
      return 0
    else
      status=$?
    fi
    if [[ $status -eq $EXIT_INPUT_APPROVAL || $status -eq $EXIT_INPUT_HOLD ]]; then return "$status"; fi
    if [[ $attempt -lt $GH_RETRIES ]]; then sleep "$GH_RETRY_DELAY"; fi
  done
  return "$status"
}

verify_ticket_inputs() {
  local current
  current="$(agent_inputs issue "$1")" || return "$EXIT_INPUT_HOLD"
  [[ "$(jq -er '.digest' <<< "$current")" == "$(jq -er '.digest' <<< "$APPROVED_ISSUE")" ]] || return "$EXIT_INPUT_HOLD"
}

implement_prompt() {
  local num="$1" body_file="$2"
  cat <<EOF
Implement GitHub issue #$num in $REPO using the approved issue context below.

Implement ONLY this ticket. Its acceptance criteria are the definition of done,
including any that ask for new e2e coverage. Use TDD at pre-agreed seams. Run
typechecking and individual test files as you go, and the full suite once at the
end: \`go vet ./...\`, \`go build -o bin/flip ./cmd/flip\`,
\`go test ./internal/... ./cmd/...\`, and
\`cd e2e && FLIP_BIN=/tmp/work/bin/flip go test ./...\`. Build the frontend first
with \`cd web && agent-web-install && npm run build\` so the page-shell e2e tests can
find web/dist beside that binary. If the supervised image lacks agent-web-install,
use npm ci --offline instead. When the ticket touches \`web/\`, also run
\`cd web && npm run check && npm run test:browser\`. Use only the offline
tools and caches in the image. When browsers or Java are unavailable, run the local
subset with \`cd e2e && FLIP_BIN=/tmp/work/bin/flip go test -skip '^Test(ProductionBrowserJourneysUseQAHTTPSDeployment|CompiledWebPluginSessionTransport|RuneLiteOkHttpKeyExchange)$' ./...\`
and run \`npm run check\` for web changes. Report missing local coverage in
your private report. PR CI runs the applicable browser, Caddy and Java tests.

When adding a browser journey to the default e2e suite, keep \`e2e/setup.sh\`
sufficient for a fresh checkout to run it. The spec documents the journey, so
do not describe it in \`e2e/README.md\`. If the ticket
requires production-path browser coverage, drive the compiled HTTPS deployment
through \`e2e/tools/qa\` and cover the acceptance criteria there.

This is a single, non-interactive run: this reply is your only turn, nothing
you start in the background is ever checked on afterward, and no notification
of any kind reaches you once you stop. Run every command you need the result
of in the foreground and wait for it inline, however long it takes -- the
build, the suites, all of it. Never end a reply saying you'll wait for a
background task, a CI run, or a notification to arrive; there is no later
turn for that to land in, and a ticket left that way is indistinguishable
from one you abandoned.

Commit to the current branch. Do NOT push and do NOT open a pull request; the
driver does that, and then has an agent review the PR.

EOF
  if [[ -n "${TICKET_REVISION:-}" ]]; then
    echo "The driver writes the PR description. Keep verification details in your private report."
  else
    cat <<EOF
The driver opens that PR with the body you write, so before you finish, write
the PR body to \`$body_file\`:
\`.github/pull_request_template.md\` filled in, with its issue link pointing at
#$num and its Verification list ticked for the checks you actually ran. Leave
out any attribution line; the driver adds it.
EOF
  fi
  cat <<EOF

End your reply with \`OUTCOME: complete\` on its own line when you have committed
the implementation. If you cannot safely finish, end with \`OUTCOME: blocked\`
and then \`BLOCKER: <specific reason>\` on the final line. A partial commit does
not make a blocked ticket complete. If the ticket needs no changes because it is
already satisfied on the base branch, report that as a blocker with the reason.
Do not use the old STOP tag.
EOF
}

run_implement() {
  local num="$1" wt="$2" model="$3" effort="$4" status decision
  local has_commits=false clean=true
  local prompt_file="$RUNNER_TEMP/implement-prompt.md"
  local out_file="$RUNNER_TEMP/implement-out.txt"
  local body_file="$RUNNER_TEMP/pr-body.md"

  banner "$num" "implement" "$TOOL ${model:-<default>} / ${effort:-<default>}"
  implement_prompt "$num" ".scratch/pr-body.md" > "$prompt_file"
  # A body left by an earlier attempt describes work this run may not keep.
  rm -f "$out_file" "$body_file"
  mkdir -p "$(dirname "$body_file")"

  run_phase_agent "$wt" implement "$model" "$effort" "$prompt_file" "$out_file" "$TOOL"
  status=$?
  if [[ $status -eq $EXIT_USAGE_LIMIT ]] || stops_run "$status"; then return "$status"; fi

  [[ -n "$(git -C "$wt" log --oneline "origin/$BASE_BRANCH..HEAD")" ]] && has_commits=true
  [[ -n "$(git -C "$wt" status --porcelain)" ]] && clean=false
  # A report cannot establish completion by itself. Decide from the process
  # result and git state; an explicit blocker still stops partial work. This
  # also handles the old agent's unexplained STOP after a clean commit.
  if ! decision="$(node "$SCRIPTS_DIR/implement-outcome.mjs" \
      "$out_file" "$status" "$has_commits" "$clean")"; then
    PHASE_FAILURE="could not classify implement outcome"
    return 1
  fi
  if [[ "$(jq -r '.action' <<< "$decision")" == "hand-back" ]]; then
    PHASE_FAILURE="$(jq -r '.reason' <<< "$decision")"
    return 1
  fi
  publication accept || return $?
  log_say "  $(jq -r '.reason' <<< "$decision")"
  return 0
}

# The body is the one the implement agent wrote from the PR template, or the
# bare template when it wrote none. Either way the template's placeholder issue
# link is pointed at this ticket, and the body is made to close the ticket
# because nothing else in the loop does. Only a closing keyword before this
# ticket counts: a body that merely mentions #N would leave it open. The
# attribution is added once.
run_open_pr() {
  local num="$1" wt="$2" title="$3" source_body="$RUNNER_TEMP/pr-body.md"
  local pr_body="$RUNNER_TEMP/pr-create-body.md"
  local attribution='🤖 Generated with [Claude Code](https://claude.com/claude-code)'
  local closes_ticket="(close[sd]?|fix(e[sd])?|resolve[sd]?):?[[:space:]]+(#|(\[[^]]*\]\()?https://github\.com/$REPO/issues/)$num([^0-9]|$)"
  banner "$num" "open-pr"
  if [[ -n "${TICKET_REVISION:-}" ]]; then
    title="Implement ticket #$num"
    node "$SCRIPTS_DIR/ticket-publication.mjs" render "$num" > "$pr_body" || return 1
  else
    if [[ ! -s "$source_body" ]]; then
      log_say "  the implement agent left no PR body; opening with the bare template"
      source_body="$ROOT_DIR/.github/pull_request_template.md"
    fi
    if ! sed "s#/issues/NN)#/issues/$num)#" "$source_body" > "$pr_body"; then
      PHASE_FAILURE="could not read a PR body for ticket/$num from $source_body"
      return 1
    fi
    if ! grep -qiE -- "$closes_ticket" "$pr_body"; then
      printf '\nCloses #%s.\n' "$num" >> "$pr_body"
    fi
    if ! grep -qF -- "Generated with [Claude Code]" "$pr_body"; then
      printf '\n%s\n' "$attribution" >> "$pr_body"
    fi
  fi
  approve_branch open-pr "$wt" "" "$title" "$pr_body" || return "$EXIT_INPUT_APPROVAL"
  push_branch "$wt" "$num" "could not push ticket/$num" || return $?

  publication check || return $?
  # A draft, so this head and the review/fix pushes skip the test jobs.
  gh pr create --repo "$REPO" --base "$BASE_BRANCH" --head "ticket/$num" --draft \
    --title "$title" --body-file "$pr_body" 2>&1 | tee -a "$LOG"
  if [[ ${PIPESTATUS[0]} -eq 0 ]]; then
    return 0
  fi

  # `gh pr create` also fails when the PR already exists, which is exactly what a
  # relaunch between creating and observing one looks like. Ask GitHub rather
  # than handing the ticket back over a duplicate -- but only believe a real
  # answer: an unchecked count would read an outage as "it already exists".
  local existing
  if ! existing="$(pr_for_branch "$num")"; then
    PHASE_FAILURE="could not open a PR for ticket/$num, and could not check for an existing one"
    return 1
  fi
  if [[ "$(printf '%s' "$existing" | jq 'length')" != "0" ]]; then
    log_say "  a PR for ticket/$num already exists; continuing"
    return 0
  fi
  PHASE_FAILURE="could not open a PR for ticket/$num"
  return 1
}

run_push() {
  local num="$1" wt="$2" pr="$3"
  banner "$num" "push"
  approve_branch push "$wt" "$pr" || return "$EXIT_INPUT_APPROVAL"
  push_to_draft "$wt" "$num" "$pr" "could not push ticket/$num to catch the PR up with local commits"
}

run_conflict() {
  local num="$1" wt="$2" pr="$3" status prompt_file="$RUNNER_TEMP/conflict-prompt.md"
  local out_file="$RUNNER_TEMP/conflict-out.txt" prs mergeable waited=0 base="origin/$BASE_BRANCH"
  banner "$num" "conflict" "PR #${pr:-unknown} against $BASE_BRANCH"

  # Identify an interrupted legacy merge before handing it to the operator.
  if [[ -z "$pr" ]]; then
    if ! prs="$(pr_for_branch "$num")"; then
      PHASE_FAILURE="could not find the PR for ticket/$num's interrupted merge"
      return 1
    fi
    pr="$(jq -r 'map(select(.state == "OPEN"))[0].number // empty' <<< "$prs")"
    if [[ -z "$pr" ]]; then
      PHASE_FAILURE="ticket/$num has an interrupted merge but no open PR"
      return 1
    fi
  fi

  if ! git -C "$wt" rev-parse -q --verify MERGE_HEAD >/dev/null 2>&1; then
    if [[ -n "$(git -C "$wt" status --porcelain)" ]]; then
      PHASE_FAILURE="ticket/$num has uncommitted changes; cannot merge $BASE_BRANCH"
      return 1
    fi
    if [[ -n "${TICKET_REVISION:-}" ]]; then
      base="$(jq -er '.base' "$RUNNER_TEMP/publication.json")" || return "$EXIT_INPUT_HOLD"
    else
      git -C "$wt" fetch origin "$BASE_BRANCH" --quiet 2>&1 | tee -a "$LOG"
      if [[ ${PIPESTATUS[0]} -ne 0 ]]; then
        PHASE_FAILURE="could not fetch $BASE_BRANCH for PR #$pr"
        return 1
      fi
    fi
    if git -C "$wt" merge-base --is-ancestor "$base" HEAD; then
      log_say "  PR #$pr still reports a conflict after its branch absorbed $BASE_BRANCH; waiting for GitHub to recalculate"
      while [[ $waited -lt $CONFLICT_WAIT_LIMIT ]]; do
        publication check || return $?
        if ! mergeable="$(gh_retry pr view "$pr" --repo "$REPO" --json mergeable --jq '.mergeable')"; then
          PHASE_FAILURE="could not check PR #$pr's mergeability after resolving its conflict"
          return 1
        fi
        if [[ "$mergeable" != "CONFLICTING" ]]; then return 0; fi
        sleep "$CONFLICT_POLL_INTERVAL"
        waited=$((waited + CONFLICT_POLL_INTERVAL))
      done
      PHASE_FAILURE="PR #$pr still reports a conflict ${CONFLICT_WAIT_LIMIT}s after its branch absorbed $BASE_BRANCH"
      return 1
    fi
  else
    PHASE_FAILURE="an earlier local merge needs operator review before isolated work"
    return 1
  fi

  {
    cat "$PROMPTS_DIR/merge-conflict.md"
    printf '\nPR #%s in %s merges origin/%s into ticket/%s.\n' "$pr" "$REPO" "$BASE_BRANCH" "$num"
  } > "$prompt_file" || return 1
  rm -f "$out_file"
  run_phase_agent "$wt" fix "$REVIEW_MODEL" "$REVIEW_EFFORT" \
    "$prompt_file" "$out_file" "$REVIEW_ENGINE"
  status=$?
  if [[ $status -eq $EXIT_USAGE_LIMIT ]] || stops_run "$status"; then return "$status"; fi
  if [[ $status -ne 0 ]]; then
    PHASE_FAILURE="conflict resolution agent failed (status $status); merge and worktree kept"
    return 1
  fi
  if git -C "$wt" rev-parse -q --verify MERGE_HEAD >/dev/null 2>&1 \
      || [[ -n "$(git -C "$wt" ls-files -u)" ]] \
      || [[ -n "$(git -C "$wt" status --porcelain)" ]] \
      || ! git -C "$wt" merge-base --is-ancestor "$base" HEAD; then
    PHASE_FAILURE="conflict resolution did not leave a clean merge commit containing $BASE_BRANCH; merge and worktree kept"
    return 1
  fi
  publication accept || return $?
  push_to_draft "$wt" "$num" "$pr" "could not push the resolved merge to ticket/$num"
}

# The driver's only `gh pr ready`.
run_ready() {
  local num="$1" pr="$2"
  banner "$num" "ready" "PR #$pr"
  if ! gh_retry pr ready "$pr" --repo "$REPO" >> "$LOG" 2>&1; then
    PHASE_FAILURE="could not mark PR #$pr ready for review"
    return 1
  fi
  log_say "  marked ready; PR CI starts on this head"
}

run_review() {
  local num="$1" wt="$2" pr="$3" status head_sha provider previous_sha context
  local prompt_file="$RUNNER_TEMP/review-prompt.md"
  local findings="$RUNNER_TEMP/findings.json" history=""

  head_sha="$(git -C "$wt" rev-parse HEAD)"
  context="$(agent_inputs pr "$num" "$pr" "$head_sha" "$STATE_FILE")" || return $?
  rm -f "$findings"
  banner "$num" "review" "PR #$pr @ ${head_sha:0:12} ($REVIEW_ENGINE $REVIEW_MODEL/$REVIEW_EFFORT)"

  # The head the last review round saw makes this a follow-up review
  # (pr-review.md's "Scope"). One that is not an ancestor of HEAD names no
  # usable delta, so that review covers the whole diff.
  previous_sha="$(jq -r '.history.previousSha // empty' <<< "$context")"
  if [[ -n "$previous_sha" ]] \
     && ! git -C "$wt" merge-base --is-ancestor "$previous_sha" HEAD 2>/dev/null; then
    previous_sha=""
  fi

  {
    cat "$PROMPTS_DIR/pr-review.md"
    cat <<EOF

---

## This PR

You are reviewing PR #$pr in $REPO, whose base branch is \`$BASE_BRANCH\`. Its
diff is \`git diff origin/$BASE_BRANCH...HEAD\` in this checkout.
EOF
    printf '\n'
    jq -r '.context' <<< "$context"
  } > "$prompt_file" || return 1
  if [[ -n "$previous_sha" ]]; then
    history="$RUNNER_TEMP/previous-review.md"
    jq '.history' <<< "$context" > "$RUNNER_TEMP/review-history.json" || return 1
    node "$SCRIPTS_DIR/review-context.mjs" "$RUNNER_TEMP/review-history.json" "$previous_sha" > "$history" || return 1
  fi

  run_phase_agent "$wt" review "$REVIEW_MODEL" "$REVIEW_EFFORT" \
    "$prompt_file" "$findings" "$REVIEW_ENGINE" "$history"
  status=$?
  if [[ $status -eq $EXIT_USAGE_LIMIT ]] || stops_run "$status"; then return "$status"; fi
  # run-agent.sh already retried on the other engine. Nothing reaches the PR, so
  # its head still reads as unreviewed once the engines recover.
  if [[ $status -eq $EXIT_REVIEW_ABORTED ]]; then
    PHASE_FAILURE="no engine could carry out the review of PR #$pr: $(awk 'NR > 1 { printf "; " } { printf "%s", $0 }' "$RUNNER_TEMP/review-aborted.txt" 2>/dev/null)"
    return 1
  fi
  if [[ $status -ne 0 ]]; then
    PHASE_FAILURE="review agent failed or produced output that failed schema validation ($status)"
    return 1
  fi

  publication check || return $?
  provider="$(cat "$RUNNER_TEMP/agent-provider.txt" 2>/dev/null || echo 'unknown unknown')"
  log_say "  $(jq -r '.findings | length' "$findings") finding(s) from $provider"

  # A partial publication leaves no authenticated review, so the next pass
  # must review the head again.
  # Log only: gh echoes back each stored comment, which is the reviewer's finding
  # text and diff hunk -- the review's own output, just not the engine's.
  if ! AGENT_PROVIDER="$provider" node "$SCRIPTS_DIR/post-review-findings.mjs" \
      "$pr" "$head_sha" "$findings" "$STATE_FILE" >> "$LOG" 2>&1; then
    PHASE_FAILURE="could not post review findings to PR #$pr"
    return 1
  fi

  # Labels/draft bookkeeping, so a needs-human finding shows up as a label --
  # which the next pass hands back on, before marking anything ready -- and not
  # only as a comment. Re-read from GitHub rather than reusing derive_phase's
  # snapshot: that snapshot predates the findings this round just posted, and
  # deciding against it would read the PR as clean and label nothing.
  node "$SCRIPTS_DIR/gh-pr-state.mjs" "$pr" "$REPO" \
    | node "$SCRIPTS_DIR/pr-automation.mjs" decide-review \
    | node "$SCRIPTS_DIR/apply-pr-decision.mjs" "$pr" labels-only "$REPO" 2>&1 | tee -a "$LOG"
  # Every stage, not just PIPESTATUS[0]: the label update is the LAST node here,
  # so reading only the first reported a failure to GATHER state and said
  # nothing when the decision or the apply itself failed. (Index 3 is tee.)
  local applied=("${PIPESTATUS[@]}")
  if [[ "${applied[0]}" -ne 0 || "${applied[1]}" -ne 0 || "${applied[2]}" -ne 0 ]]; then
    PHASE_FAILURE="review findings are posted on PR #$pr but its labels could not be updated"
    return 1
  fi
}

# One agent run answers every outstanding finding, then finish-fix.mjs's batch
# mode replies in and resolves each thread and charges the round ONE attempt.
run_fix() {
  local num="$1" wt="$2" pr="$3" status model effort count context head_sha
  local round="$INPUT_DIR/round.json"
  local ids="$RUNNER_TEMP/round-ids.json"
  local prompt_file="$RUNNER_TEMP/fix-prompt.md"
  local out_file="$RUNNER_TEMP/fix-out.txt"
  local results="$RUNNER_TEMP/fix-results.json"

  if ! jq -c . "$STATE_FILE" \
      | node "$SCRIPTS_DIR/pr-automation.mjs" select-all-fixes > "$round"; then
    PHASE_FAILURE="could not select this round's findings for PR #$pr"
    return 1
  fi
  head_sha="$(git -C "$wt" rev-parse HEAD)" || return 1
  context="$(agent_inputs fix "$num" "$pr" "$head_sha" "$STATE_FILE" "$round")" || return $?
  count="$(jq -r '.round.count' <<< "$context")"
  model="$(jq -r '.round.model' <<< "$context")"
  effort="$(jq -r '.round.effort' <<< "$context")"
  jq '[.round.fixes[].threadId]' <<< "$context" > "$ids" || return 1

  banner "$num" "fix" "PR #$pr, $count finding(s) at $model/$effort"
  if [[ "$count" == "0" ]]; then
    log_say "  nothing selectable; leaving the PR to the next pass"
    return 0
  fi
  rm -f "$out_file"

  {
    cat "$PROMPTS_DIR/pr-fix-round.md"
    jq -r '.round.fixes | to_entries[]
           | "\n### Finding \(.key + 1) (thread id: `\(.value.threadId)`)\n\n\(.value.body)"' \
      <<< "$context" || return 1
    printf '\n'
    jq -r '.context' <<< "$context"
  } > "$prompt_file" || return 1

  run_phase_agent "$wt" fix "$model" "$effort" \
    "$prompt_file" "$out_file" "$REVIEW_ENGINE"
  status=$?
  if [[ $status -eq $EXIT_USAGE_LIMIT ]] || stops_run "$status"; then return "$status"; fi

  # Only a successful worker with approved output can publish a fix.
  if [[ $status -ne 0 ]]; then
    PHASE_FAILURE="fix worker returned no approved result"
    return 1
  fi
  node "$SCRIPTS_DIR/parse-round-outcomes.mjs" "$out_file" "$ids" > "$results"
  {
    say "  outcomes:"
    jq -r '.[] | "    \(.threadId): \(.outcome)"' "$results"
  } | tee -a "$LOG"

  # A failed push or reply must not give the attempt back on relaunch.
  node "$SCRIPTS_DIR/review-records.mjs" fix "$STATE_FILE" "$results" || return 1
  if [[ -n "${TICKET_REVISION:-}" ]] && ! jq -e 'all(.[]; .outcome == "fixed")' "$results" >/dev/null; then
    PHASE_FAILURE="a review finding needs a maintainer decision"
    return "$EXIT_INPUT_HOLD"
  fi
  publication accept || return $?
  # Push before finishing the round: finish-fix re-reads the PR to decide
  # labels, and a decision computed against an un-pushed fix would be stale.
  push_to_draft "$wt" "$num" "$pr" "could not push the fix round to ticket/$num" || return $?

  FIX_FILES="$(git -C "$wt" diff --name-only "origin/$BASE_BRANCH...HEAD")" \
    node "$SCRIPTS_DIR/finish-fix.mjs" "$pr" "$REPO" --batch "$model" "$effort" "$results" "$STATE_FILE" \
    2>&1 | tee -a "$LOG"
  if [[ ${PIPESTATUS[0]} -ne 0 ]]; then
    PHASE_FAILURE="the fix round ran but could not be recorded on PR #$pr"
    return 1
  fi
}

run_ci_fix() {
  local num="$1" wt="$2" pr="$3" status run_id head_sha context
  local prompt_file="$RUNNER_TEMP/ci-fix-prompt.md"
  local out_file="$RUNNER_TEMP/ci-fix-out.txt"
  local ci_log="$INPUT_DIR/ci-failed.log"
  : > "$ci_log" || return 1

  local round=$((CI_FIX_ROUNDS + 1))
  banner "$num" "ci-fix" "PR #$pr, round $round/$CI_FIX_CAP at $CI_FIX_MODEL/$CI_FIX_EFFORT"
  rm -f "$out_file"

  # The very run derive-phase judged red. The branch's newest run need not be
  # it, and a draft run has no failed job to show the agent.
  run_id="$(jq -r '.ciRun.id // empty' "$STATE_FILE" 2>/dev/null || true)"
  if [[ -z "$run_id" ]]; then
    PHASE_FAILURE="CI is red but PR #$pr's state names no PR CI run"
    return 1
  fi
  head_sha="$(git -C "$wt" rev-parse HEAD)" || return 1
  context="$(agent_inputs ci "$num" "$pr" "$head_sha" "$STATE_FILE" "$ci_log")" || return $?

  {
    cat <<EOF
# CI fix pass

PR CI is red on PR #$pr in $REPO (branch \`ticket/$num\`, base
\`$BASE_BRANCH\`). Make CI green.

Use the CI failure data below. Reproduce the failure locally, fix the
cause, and verify with the same commands \`.github/workflows/pr-ci.yml\` runs:
\`gofmt -l .\`, \`go vet ./...\`, \`go build -o bin/flip ./cmd/flip\`,
\`go test ./internal/... ./cmd/...\`, and
\`cd e2e && FLIP_BIN=/tmp/work/bin/flip go test ./...\` (the frontend must be built
first: \`cd web && agent-web-install && npm run build\`). If the supervised image lacks
agent-web-install, use npm ci --offline instead. For a web failure, also
\`cd web && npm run check && npm run test:browser\`.

Fix the failure, not the test that exposed it, unless the test is itself wrong
-- and say which you concluded and why. Commit only what verifies green, and do
not push; the driver pushes.

When browsers or Java are unavailable, run the local subset with
\`cd e2e && FLIP_BIN=/tmp/work/bin/flip go test -skip '^Test(ProductionBrowserJourneysUseQAHTTPSDeployment|CompiledWebPluginSessionTransport|RuneLiteOkHttpKeyExchange)$' ./...\`
and \`npm run check\` for web changes. PR CI runs the applicable browser, Caddy and Java tests.
If the failure needs a judgment call you cannot make, change nothing and say so.
End a completed repair with \`OUTCOME: complete\` on its own line.

EOF
    jq -r '.context, (if .ciFailure then "\n## CI failure\n\n" + (.ciFailure | tojson) elif .ciLog == "" then empty else "\n## Failing job log (tail)\n\n" + .ciLog end)' <<< "$context"
  } > "$prompt_file" || return 1

  run_phase_agent "$wt" fix "$CI_FIX_MODEL" "$CI_FIX_EFFORT" \
    "$prompt_file" "$out_file" "$REVIEW_ENGINE"
  status=$?
  if [[ $status -eq $EXIT_USAGE_LIMIT ]] || stops_run "$status"; then return "$status"; fi

  if [[ $status -ne 0 || -z "$(git -C "$wt" log --oneline "origin/ticket/$num..HEAD")" ]]; then
    PHASE_FAILURE="ci-fix round produced no commit; CI is still red"
    return 1
  fi
  node "$SCRIPTS_DIR/review-records.mjs" ci-fix "$STATE_FILE" || return 1
  publication accept || return $?
  # Onto a draft like every other push: the fix is reviewed before it runs CI.
  push_to_draft "$wt" "$num" "$pr" "could not push the ci-fix round to ticket/$num" || return $?

  # The public progress note is informational. The private budget is durable.
  gh_retry pr comment "$pr" --repo "$REPO" --body "$(printf '%s\n\n%s' \
    "Chased red CI (round $round/$CI_FIX_CAP) using \`$CI_FIX_MODEL\` at \`$CI_FIX_EFFORT\` effort." \
    "<!-- pr-automation: ci-fix round=$round -->")" >/dev/null 2>&1 \
    || log_say "  warning: could not record ci-fix round $round on PR #$pr"
}

# Polls the state gh-pr-state.mjs gathers through derive-phase.mjs's ci-status
# entry point, so "conclusive" here is exactly what the next pass decides by: a
# draft run's skipped jobs never are, and neither is `changes` finishing green
# before the jobs that need it exist.
#
# "absent" -- no run on the head that can carry a verdict -- is normal for the
# seconds after run_ready. Past CI_KICK_AFTER the ready_for_review run is not
# coming, so the PR goes back to draft and the next pass's ready phase marks it
# ready again, which is the one way to ask GitHub for that run. Once per PR per
# driver process: a head GitHub will not run CI for at all (a `[skip ci]`
# commit) then waits out CI_WAIT_LIMIT and hands back, rather than cycling
# ready -> wait-ci until PHASE_CAP.
CI_KICKED=" "

run_wait_ci() {
  local num="$1" pr="$2" waited=0 state_json line status reason
  banner "$num" "wait-ci" "PR #$pr, up to ${CI_WAIT_LIMIT}s"
  while :; do
    publication check || return $?
    if ! state_json="$(node "$SCRIPTS_DIR/gh-pr-state.mjs" "$pr" "$REPO")"; then
      status=unavailable
      reason="could not read PR #$pr's CI state"
    elif ! line="$(printf '%s' "$state_json" | node "$SCRIPTS_DIR/derive-phase.mjs" ci-status)"; then
      status=unavailable
      reason="could not interpret PR #$pr's CI state"
    else
      status="${line%%$'\t'*}"
      reason="${line#*$'\t'}"
    fi
    case "$status" in
      green|failed)
        log_say "  CI is conclusive after ${waited}s: $reason"
        return 0 ;;
      absent)
        if [[ $waited -ge $CI_KICK_AFTER && "$CI_KICKED" != *" $pr "* ]]; then
          CI_KICKED="$CI_KICKED$pr "
          if ! gh_retry pr ready "$pr" --repo "$REPO" --undo >> "$LOG" 2>&1; then
            PHASE_FAILURE="PR #$pr has no CI run after ${waited}s and could not be returned to draft"
            return 1
          fi
          log_say "  no CI run after ${waited}s ($reason); returned PR #$pr to draft for the ready phase"
          return 0
        fi ;;
      unavailable)
        log_say "  CI state unavailable after ${waited}s; will retry"
        if [[ $waited -ge $CI_WAIT_LIMIT ]]; then
          echo "Error: $reason after ${CI_WAIT_LIMIT}s; stopping without handing back ticket #$num." >&2
          exit 1
        fi ;;
    esac
    if [[ $waited -ge $CI_WAIT_LIMIT ]]; then
      PHASE_FAILURE="PR CI gave no verdict within ${CI_WAIT_LIMIT}s: $reason"
      return 1
    fi
    # The terminal gets one redrawn spinner line; the log keeps a line per poll.
    "$SCRIPTS_DIR/wait-spinner.sh" "$CI_POLL_INTERVAL" \
      "waiting on CI ($status): ${waited}s / ${CI_WAIT_LIMIT}s"
    waited=$((waited + CI_POLL_INTERVAL))
    printf '  ... waiting on CI (%s): %ss / %ss\n' "$status" "$waited" "$CI_WAIT_LIMIT" >> "$LOG"
  done
}

run_merge() {
  local num="$1" wt="$2" pr="$3" head
  local head_sha
  if [[ $NO_MERGE -eq 1 ]]; then
    banner "$num" "merge" "PR #$pr is mergeable; --no-merge, stopping here"
    return 2
  fi
  head="$(jq -er '.headSha' "$STATE_FILE")" || return 1
  banner "$num" "merge" "PR #$pr"
  head_sha="$(git -C "$wt" rev-parse HEAD)" || return 1
  if [[ "$head_sha" != "$head" ]]; then
    PHASE_FAILURE="PR #$pr worktree changed before merge"
    return 1
  fi
  (cd "$wt" && node "$SCRIPTS_DIR/apply-pr-decision.mjs" "$pr" merge "$REPO" "ticket/$num" "$BASE_BRANCH" "$head_sha") \
    2>&1 | tee -a "$LOG"
  local merge_status="${PIPESTATUS[0]}"
  if [[ $merge_status -eq $EXIT_BASE_ADVANCED ]]; then return "$merge_status"; fi
  if [[ $merge_status -eq $EXIT_INPUT_HOLD ]]; then
    PHASE_FAILURE="merge authorization could not be verified; see the private log"
    return "$merge_status"
  fi

  # Ask GitHub whether it actually merged, rather than trusting the exit status
  # of a pipeline. This is the only irreversible step the driver takes -- the
  # cleanup below deletes the worktree AND the local branch -- so a merge that
  # branch protection, a conflict, or a network blip refused must hand the ticket
  # back with the work still on disk, not report success and destroy it.
  local merged
  merged="$(gh_retry pr view "$pr" --repo "$REPO" --json state,headRefOid --jq '.state + " " + .headRefOid' || true)"
  if [[ $merge_status -ne 0 || "$merged" != "MERGED $head_sha" ]]; then
    PHASE_FAILURE="PR #$pr did not merge (state: ${merged:-unknown}); branch and worktree kept"
    return 1
  fi

  # The next ticket is cut from the merge commit, not from the base this ticket
  # started on: #89 needs #87's schema merged, which is why nothing stacks.
  drop_worktree "$num" "$wt"
  git -C "$ROOT_DIR" fetch origin "$BASE_BRANCH" --quiet
  log_say "  merged; base branch refreshed"
  return 0
}

# ---------------------------------------------------------------------------
# Outcomes
# ---------------------------------------------------------------------------
# Private progress survives an interrupted driver. These notes never authorize
# work or replace a live GitHub observation.
record_outcome() {
  [[ "${AGENT_EXCHANGE:-}" != 1 && "$BASE_BRANCH" == main ]] || return 0
  local path="$RUNNER_TEMP/outcome-$EPIC"
  printf '#%s %s\n' "$NUM" "$(printf '%s' "$1" | tr -d '[:cntrl:]' | cut -c1-300)" > "$path.tmp"
  mv "$path.tmp" "$path"
}

summarize_run() {
  local file num
  unlock_ticket
  say ""
  say "Epic #$EPIC · last recorded outcomes"
  for file in "$LOG_DIR"/ticket-*/outcome-"$EPIC"; do
    [[ -f "$file" ]] || continue
    num="${file%/*}"
    num="${num##*/ticket-}"
    [[ "${BLOCKED_TICKETS:-} " == *" $num "* ]] || cat "$file"
  done
  for num in ${BLOCKED_TICKETS:-}; do
    say "#$num blocked by open prerequisites"
  done
  say "Resume with ./ticket-afk.sh $EPIC and the same options. For holds, see --help."
}

hand_back() {
  local num="$1" reason="$2" log="$3" labels
  record_outcome "held — $reason"

  # Idempotent: phase derivation routes an already-handed-back ticket straight
  # here every time the driver is relaunched, and without this each relaunch
  # would re-label it and add another identical comment to the issue.
  labels="$(gh_retry issue view "$num" --repo "$REPO" --json labels \
    --jq '[.labels[].name] | join(",")' || true)"
  if [[ ",$labels," == *",ready-for-human,"* ]]; then
    log_say "  ticket #$num was already handed back to a human ($reason)"
    return 0
  fi

  # docs/agents/triage-labels.md names ready-for-human as canonical; create the label on first use
  # rather than failing here.
  gh label create ready-for-human --repo "$REPO" --color "D93F0B" \
    --description "Agent attempted and stopped; needs a human" 2>/dev/null || true

  # Retried, and never fatal: hand_back is itself the failure path, and under
  # errexit a bare `gh` blip here aborted the driver midway through it -- the
  # label moved or the comment posted, but not both. Every step reports and
  # continues so the hand-back always completes as far as GitHub allows.
  if ! gh_retry issue edit "$num" --repo "$REPO" \
      --add-label ready-for-human --remove-label ready-for-agent >/dev/null; then
    log_say "  warning: could not label #$num ready-for-human"
  fi

  local body_file="$LOG_DIR/handback-$num.md"
  # A failed worker has no approved output. Keep its reason and logs local.
  printf 'Automation stopped on ticket/%s. The maintainer can inspect the private run log.\n' "$num" > "$body_file"
  if ! gh_retry issue comment "$num" --repo "$REPO" --body-file "$body_file" >/dev/null; then
    log_say "  warning: could not comment the hand-back reason on #$num"
  fi

  log_say "  ticket #$num handed back to a human ($(printf '%s' "$reason" | tr -d '[:cntrl:]'))"
}

# ---------------------------------------------------------------------------
# Requeue
#
# The operator's way back from hand_back. requeue.mjs decides what holds the
# ticket and what a requeue may clear; this only gathers, prints and, unless
# --dry-run, executes and re-derives.
# ---------------------------------------------------------------------------
inspect_publication() {
  local num="$1" wt="$2" path="$ROOT_DIR" checkout="branch" scope="${3:-}"
  local temp pin="$ROOT_DIR/.scratch/agent-input-previews/ticket-$num/revision" status=0 epic candidates base_status
  [[ "${AGENT_EXCHANGE:-}" != 1 && "$BASE_BRANCH" == main ]] || return 0
  if [[ -d "$wt" ]]; then path="$wt"; checkout="worktree"; fi
  base_status="$(cd "$path" && RUNNER_TEMP="$LOG_DIR/ticket-$num" node "$SCRIPTS_DIR/ticket-publication.mjs" inspect "$REPO" "$num" "$PR_NUMBER" "$checkout" "$NO_MERGE")" || return $?
  if ! open_blockers "$num" || [[ "$OPEN_BLOCKERS" != 0 ]]; then
    echo "ticket has open or unverifiable dependencies" >&2
    return 1
  fi
  if [[ -f "$LOG_DIR/ticket-$num/publication.json" ]]; then
    epic="$(jq -er '.epic' "$LOG_DIR/ticket-$num/publication.json")" || return 1
    if ! candidates="$(frontier_candidates "$epic" true)" || ! grep -qx "$num" <<< "$candidates"; then
      echo "ticket is no longer eligible in its authorized epic" >&2
      return 1
    fi
  fi
  # A requeue explicitly reselects inputs. A selection preview instead checks
  # the current pin, when present. Neither operation writes a real preview.
  temp="$(mktemp -d)" || return 1
  if [[ "$scope" != requeue && -f "$pin" ]]; then
    cp "$pin" "$temp/revision" || status=$?
  fi
  if [[ $status -eq 0 ]]; then
    TICKET_INPUT_PIN="$temp/revision" node "$SCRIPTS_DIR/agent-inputs.mjs" issue "$REPO" "$num" \
      "$APPROVAL_FILE" "$temp/issue-inputs.json" >/dev/null || status=$?
  fi
  rm -rf "$temp"
  if [[ $status -eq 0 && -n "$base_status" ]]; then printf '%s\n' "$base_status"; fi
  return "$status"
}

requeue_ticket() {
  local num="$1" wt="$WORKTREE_PARENT/osrs-ticket-$1" labels flag="" persist_state=true
  local plan publication_hold="" publication_status=""
  if [[ $DRY_RUN -eq 1 ]]; then flag="--dry-run"; persist_state=false; fi

  if ! labels="$(gh_retry issue view "$num" --repo "$REPO" --json labels --jq '[.labels[].name]')"; then
    echo "Error: could not read #$num's labels." >&2
    return 1
  fi
  observe_ticket "$num" "$wt" any-open-pr "$persist_state" || return 1
  if ! jq -e 'index("research")' <<< "$labels" >/dev/null; then
    if ! publication_status="$(inspect_publication "$num" "$wt" requeue 2>&1)"; then
      publication_hold="${publication_status:-could not verify ticket publication}"
      publication_status=""
    fi
  fi
  # The planner prints the report on stderr and the plan on stdout.
  if ! plan="$(jq -n --argjson issueLabels "$labels" --argjson observed "$OBSERVED" --arg publicationHold "$publication_hold" --arg publicationStatus "$publication_status" \
      '{issueLabels: $issueLabels, observed: $observed, publicationHold: $publicationHold, publicationStatus: $publicationStatus}' \
      | node "$SCRIPTS_DIR/requeue.mjs" plan "$num" $flag)"; then
    echo "Error: could not plan a requeue for #$num." >&2
    return 1
  fi

  if [[ -n "$publication_hold" ]]; then return 1; fi
  if [[ "$(printf '%s' "$plan" | jq -r '.handedBack')" != "true" ]]; then return 0; fi
  if [[ "$(printf '%s' "$plan" | jq -r '.ready')" != "true" ]]; then return 1; fi
  if [[ $DRY_RUN -eq 1 ]]; then return 0; fi

  local pin="$ROOT_DIR/.scratch/agent-input-previews/ticket-$num/revision"
  if [[ -f "$pin" ]]; then
    # If a previous requeue selected new inputs but stopped before accepting
    # them, keep the release that still matches the branch's authorization.
    local authorized_revision=""
    if [[ -f "$LOG_DIR/ticket-$num/publication.json" ]]; then
      authorized_revision="$(jq -er '.revision' "$LOG_DIR/ticket-$num/publication.json")" || return 1
    fi
    if [[ -f "$pin.requeued" && "$(cat "$pin.requeued")" == "$authorized_revision" ]]; then
      mv "$pin" "$pin.reselected" || return 1
    else
      mv "$pin" "$pin.requeued" || return 1
    fi
  fi
  if ! printf '%s' "$plan" | node "$SCRIPTS_DIR/requeue.mjs" apply "$num" "$REPO" "$STATE_FILE"; then
    echo "Error: the requeue of #$num stopped partway; rerun it to finish." >&2
    return 1
  fi
  derive_phase "$num" "$wt"
  say ""
  if [[ "$PHASE" == "skip" ]]; then
    say "Requeued #$num, but the next run would still hand it back: $PHASE_REASON"
    return 1
  fi
  if [[ -n "$publication_status" ]]; then
    say "Requeued #$num. $publication_status."
  else
    say "Requeued #$num. Next run starts in: $PHASE ($PHASE_REASON)"
  fi
  return 0
}

# ---------------------------------------------------------------------------
# One ticket, all the way to merged
#
# Returns 0 merged, 1 handed back, 2 stopped without a hand-back (--no-merge).
# ---------------------------------------------------------------------------
# A ticket labelled `research` produces findings, not code: there is nothing to
# review or merge, so it skips the PR phases entirely. The agent writes its
# findings, the driver posts them on the issue and closes it, which is what
# unblocks the next ticket. A blocked or failed run is handed back as usual.
research_prompt() {
  local num="$1" comment_file="$2"
  cat <<EOF
Carry out research GitHub issue #$num in $REPO using the approved issue context below.

Do ONLY this ticket. Its acceptance criteria are the definition of done. Build
the CLI with \`go build -o bin/flip ./cmd/flip\` and run whatever commands the
ticket needs. Supplied research inputs are in /tmp/task/data. If an input
is missing, report a blocker.

This is a single, non-interactive run: run every command in the foreground and
wait for it inline, however long it takes. There is no later turn.

Do NOT commit, push, open a pull request, comment on or close the issue; the
driver does that. Write your findings, as the markdown comment to post on #$num,
to \`$comment_file\`. Address every acceptance criterion in it.

End your reply with \`OUTCOME: complete\` on its own line when the findings are
written. If you cannot finish, end with \`OUTCOME: blocked\` and then
\`BLOCKER: <specific reason>\` on the final line.
EOF
}

run_research() {
  local num="$1" model="$2" effort="$3" wt="$4" status report
  local prompt_file="$RUNNER_TEMP/research-prompt.md"
  local out_file="$RUNNER_TEMP/research-out.txt"
  local comment_file="$RUNNER_TEMP/research-comment.md"
  local PHASE=research

  ensure_worktree "$num" "$wt"
  research_prompt "$num" ".scratch/research-comment.md" > "$prompt_file"
  rm -f "$out_file" "$comment_file"
  mkdir -p "$(dirname "$comment_file")"

  while :; do
    banner "$num" "research" "$TOOL $model / $effort"
    run_phase_agent "$wt" implement "$model" "$effort" "$prompt_file" "$out_file" "$TOOL"
    status=$?
    [[ $status -eq $EXIT_USAGE_LIMIT ]] || break
    wait_for_limit "$num" research
  done

  if stops_run "$status"; then return "$status"; fi
  report="$(tail -20 "$out_file" 2>/dev/null || true)"
  if grep -q '^BLOCKER: ' <<< "$report"; then
    hand_back "$num" "$(grep '^BLOCKER: ' <<< "$report" | tail -1 | cut -c10-)" "$LOG"
    return 1
  fi
  if [[ $status -ne 0 ]] || ! grep -qx 'OUTCOME: complete' <<< "$report" || [[ ! -s "$comment_file" ]]; then
    hand_back "$num" "research agent did not report complete findings (status $status)" "$LOG"
    return 1
  fi
  if ! gh_retry issue comment "$num" --repo "$REPO" --body-file "$comment_file" >/dev/null; then
    hand_back "$num" "could not post the research findings on #$num" "$LOG"
    return 1
  fi
  if ! gh_retry issue close "$num" --repo "$REPO" >/dev/null; then
    hand_back "$num" "posted the research findings but could not close #$num" "$LOG"
    return 1
  fi
  drop_worktree "$num" "$wt"
  log_say "  #$num research findings posted; issue closed."
  return 0
}

PHASE_FAILURE=""
# A ticket without a PR starts at zero. Subsequent passes read the private record.
CI_FIX_ROUNDS=0

work_ticket() {
  local num="$1" title="$2" model="$3" effort="$4" wt="$5" pass=0 status

  ensure_worktree "$num" "$wt"
  if [[ "${AGENT_EXCHANGE:-}" != 1 && "$BASE_BRANCH" == main ]]; then
    TICKET_REVISION="$(jq -er '.digest | select(test("^[a-f0-9]{64}$"))' <<< "$APPROVED_ISSUE")" || return "$EXIT_INPUT_HOLD"
    export TICKET_REVISION TICKET_EPIC="$EPIC"
  fi

  while :; do
    pass=$((pass + 1))
    if [[ $pass -gt $PHASE_CAP ]]; then
      hand_back "$num" "phase loop hit its backstop after $PHASE_CAP passes" "$LOG"
      return 1
    fi

    PHASE_FAILURE=""
    if ! derive_phase "$num" "$wt"; then
      PHASE_FAILURE="PR identity or status could not be verified"
      return "$EXIT_INPUT_HOLD"
    fi
    log_say "  pass $pass: phase=$PHASE ($PHASE_REASON)"

    if [[ -z "${TICKET_REVISION:-}" || "$PHASE" == wait-ci ]]; then
      verify_ticket_inputs "$num" || return $?
    fi
    if [[ "$PHASE" != done && "$PHASE" != skip ]]; then
      publication check
      status=$?
      if [[ $status -eq $EXIT_BASE_ADVANCED ]]; then continue; fi
      if [[ $status -eq $EXIT_BASE_CONFLICT ]]; then
        OBSERVED="$(jq -c '.state.mergeable = "CONFLICTING"' <<< "$OBSERVED")" || return "$EXIT_INPUT_HOLD"
        decide_phase || return "$EXIT_INPUT_HOLD"
      elif [[ $status -ne 0 ]]; then
        return "$status"
      fi
    fi
    case "$PHASE" in
      implement) run_implement "$num" "$wt" "$model" "$effort" ;;
      open-pr)   run_open_pr "$num" "$wt" "$title" ;;
      push)      run_push "$num" "$wt" "$PR_NUMBER" ;;
      conflict)  run_conflict "$num" "$wt" "$PR_NUMBER" ;;
      review)    run_review "$num" "$wt" "$PR_NUMBER" ;;
      fix)       run_fix "$num" "$wt" "$PR_NUMBER" ;;
      ready)     run_ready "$num" "$PR_NUMBER" ;;
      ci-fix)    run_ci_fix "$num" "$wt" "$PR_NUMBER" ;;
      wait-ci)   run_wait_ci "$num" "$PR_NUMBER" ;;
      merge)     run_merge "$num" "$wt" "$PR_NUMBER" ;;
      done)      say "  #$num is already merged; nothing to do"; return 0 ;;
      skip)
        hand_back "$num" "$PHASE_REASON" "$LOG"
        return 1 ;;
      *)
        echo "Error: derive_phase produced no phase for #$num." >&2
        exit 1 ;;
    esac
    status=$?

    if [[ "$PHASE" == "merge" ]]; then
      if [[ $status -eq 0 ]]; then return 0; fi
      if [[ $status -eq 2 ]]; then return 2; fi
    fi

    if [[ $status -eq $EXIT_BASE_ADVANCED || $status -eq $EXIT_BASE_CONFLICT ]]; then continue; fi
    if [[ $status -eq $EXIT_USAGE_LIMIT ]]; then
      wait_for_limit "$num" "$PHASE"
      # Not counted against PHASE_CAP: waiting is not progress, but it is not a
      # failed pass either.
      pass=$((pass - 1))
      continue
    fi
    if stops_run "$status"; then return "$status"; fi
    if [[ $status -ne 0 ]]; then
      hand_back "$num" "${PHASE_FAILURE:-$PHASE phase failed with status $status}" "$LOG"
      return 1
    fi
  done
}

# ---------------------------------------------------------------------------
# Serialize trusted scratch files and publication through the last remote
# action, including requeue and --parallel. A stale lock needs manual review.
TICKET_LOCK=""
unlock_ticket() {
  if [[ -n "$TICKET_LOCK" ]]; then
    rmdir "$TICKET_LOCK" || exit 1
    TICKET_LOCK=""
  fi
}
lock_ticket() {
  [[ $DRY_RUN -eq 0 ]] || return 0
  local common directory
  common="$(git -C "$ROOT_DIR" rev-parse --path-format=absolute --git-common-dir)" || exit 1
  directory="$common/ticket-afk-$1.lock"
  if ! mkdir "$directory"; then
    echo "Cannot lock ticket #$1. Check for another driver or stale lock at $directory. See --help for recovery." >&2
    exit 1
  fi
  TICKET_LOCK="$directory"
}
trap unlock_ticket EXIT

# ---------------------------------------------------------------------------
# Main loop
# ---------------------------------------------------------------------------
if [[ $DRY_RUN -ne 1 ]]; then
  git -C "$ROOT_DIR" fetch origin "$BASE_BRANCH" --quiet
fi

if [[ -n "$REQUEUE" ]]; then
  lock_ticket "$REQUEUE"
  requeue_ticket "$REQUEUE"
  exit $?
fi

if [[ -n "$MAX_TICKETS" ]]; then
  say "Working epic #$EPIC for up to $MAX_TICKETS ticket(s) against $BASE_BRANCH."
else
  say "Working epic #$EPIC against $BASE_BRANCH until its frontier is empty."
fi
OTHER_TOOL="claude"; [[ "$TOOL" == "claude" ]] && OTHER_TOOL="codex"
say "Implement: $TOOL (swaps to $OTHER_TOOL on a usage limit)."
say "Review:    $REVIEW_ENGINE $REVIEW_MODEL at $REVIEW_EFFORT effort."

if [[ "${AGENT_EXCHANGE:-}" != 1 && "$BASE_BRANCH" == main ]]; then
  say "Permissions: offline Docker workers. Automatic publication for routine tickets on main."
  if [[ $DRY_RUN -eq 0 ]]; then trap summarize_run EXIT; fi
else
  say "Permissions: supervised publication. Inspect output previews before approval."
fi
i=0
while [[ -z "$MAX_TICKETS" || $i -lt $MAX_TICKETS ]]; do
  i=$((i + 1))
  say ""
  say "=== Ticket $i${MAX_TICKETS:+ / $MAX_TICKETS} ==="

  # The driver merges, so nothing it finished is in flight. What CAN be in
  # flight is a ticket a previous run was killed partway through -- and picking
  # that back up is the whole point of deriving the phase from git and GitHub
  # every pass. Refusing to start on it made the no-state-file design
  # unresumable in exactly the case it was built for. So the guard now refuses
  # only on a ticket/* PR this loop will NOT itself resume: a hand-opened one,
  # or one whose ticket has left the frontier.
  # Routine work locks each ticket and verifies its branch and publication
  # record. A PR in another epic cannot reserve this epic's frontier.
  if [[ $PARALLEL -eq 0 && $DRY_RUN -eq 0 &&
        ( "${AGENT_EXCHANGE:-}" == 1 || "$BASE_BRANCH" != main ) ]]; then
    if ! inflight="$(inflight_tickets)"; then
      echo "Error: could not list open PRs from GitHub." >&2
      exit 1
    fi
    if ! resumable="$(frontier_candidates)"; then
      echo "Error: could not list frontier candidates from GitHub." >&2
      exit 1
    fi
    foreign=""
    while read -r n; do
      [[ -z "$n" ]] && continue
      # Only a hand-opened branch can be ticket/<not a number>, and gh rejects
      # it as an issue ref, so it is foreign without a label read.
      if [[ ! "$n" =~ ^[0-9]+$ ]]; then
        foreign="$foreign ticket/$n"
        continue
      fi
      ticket_labels_now "$n"
      # A handed-back PR is intentionally left open and draft for inspection;
      # it must not prevent the driver from working unrelated tickets.
      if [[ $TICKET_HUMAN_NOW -eq 1 ]]; then continue; fi
      if [[ $TICKET_READY_NOW -eq 0 ]] || ! printf '%s\n' "$resumable" | grep -qx -- "$n"; then
        foreign="$foreign #$n"
      fi
    done <<< "$inflight"
    if [[ -n "$foreign" ]]; then
      say "Refusing to start: open ticket/* PR(s) this loop will not resume:$foreign."
      say "Merge them by hand, hand them back, or pass --parallel."
      exit 0
    fi
  fi

  if ! next_ticket; then
    if [[ $BLOCKED_SEEN -gt 0 ]]; then
      say "Frontier is empty: all $BLOCKED_SEEN remaining ready-for-agent" \
          "ticket(s) under #$EPIC are blocked."
    else
      say "Frontier is empty: no eligible ready-for-agent ticket under #$EPIC."
    fi
    say "Stopping after $((i - 1)) ticket(s)."
    exit 0
  fi
  unset TICKET_REVISION TICKET_EPIC
  PHASE_FAILURE=""
  PR_NUMBER=""
  NUM="$NEXT_TICKET"
  TAKEN="$TAKEN$NUM "
  lock_ticket "$NUM"
  if [[ $DRY_RUN -eq 0 && $i -gt 1 ]]; then
    git -C "$ROOT_DIR" fetch origin "$BASE_BRANCH" --quiet
  fi

  LABELS="$(ticket_field "$NUM" labels)"
  WT="$WORKTREE_PARENT/osrs-ticket-$NUM"
  LOG="$LOG_DIR/ticket-$NUM.log"
  # run-agent.sh's scratch space is scoped to one ticket.
  RUNNER_TEMP="$LOG_DIR/ticket-$NUM"
  INPUT_DIR="$ROOT_DIR/.scratch/agent-input-previews/ticket-$NUM"
  export RUNNER_TEMP

  if [[ $DRY_RUN -eq 1 ]]; then
    BODY="$(ticket_field "$NUM" body)"
    TITLE="$(ticket_field "$NUM" title)"
  else
    mkdir -p "$RUNNER_TEMP" "$INPUT_DIR"
    record_outcome "unfinished — inspect the private log before resuming"
    if APPROVED_ISSUE="$(agent_inputs issue "$NUM")"; then
      BODY="$(jq -r '.body' <<< "$APPROVED_ISSUE")"
      TITLE="$(jq -r '.title' <<< "$APPROVED_ISSUE")"
    elif [[ $? -eq $EXIT_INPUT_HOLD ]]; then
      hand_back "$NUM" "untrusted, incomplete or changed ticket inputs" "$LOG"
      unlock_ticket
      continue
    else
      echo "Could not load approved inputs for #$NUM from GitHub." >&2
      exit 1
    fi
  fi

  TICKET_MODEL="${MODEL:-$(ticket_model "$BODY")}"
  TICKET_EFFORT="${EFFORT:-$(ticket_effort "$BODY")}"
  TICKET_MODEL="${TICKET_MODEL:-$DEFAULT_MODEL}"
  TICKET_EFFORT="${TICKET_EFFORT:-$DEFAULT_EFFORT}"

  say "  ticket:   #$NUM $TITLE"
  say "  model:    $TICKET_MODEL / effort $TICKET_EFFORT"
  say "  worktree: $WT"
  say "  log:      $LOG"
  say "  scratch:  $RUNNER_TEMP"

  if [[ $DRY_RUN -eq 1 ]]; then
    # Derivation is read-only -- git refs, `gh pr list`, gh-pr-state.mjs -- so a
    # dry run can honestly report the phase the loop would enter next.
    CI_FIX_ROUNDS=0
    if [[ "${AGENT_EXCHANGE:-}" != 1 && "$BASE_BRANCH" == main ]] && ! jq -e 'any(.[]; .name == "research")' <<< "$LABELS" >/dev/null; then
      observe_ticket "$NUM" "$WT" any-open-pr false
      decide_phase
      if ! publication_status="$(inspect_publication "$NUM" "$WT" 2>&1)"; then
        say "  hold:     $publication_status"
      elif [[ -n "$publication_status" ]]; then
        say "  $publication_status"
      fi
    else
      derive_phase "$NUM" "$WT"
    fi
    say "  phase:    $PHASE ($PHASE_REASON)"
    say "  (dry run: no claim, no worktree, no agent, no PR, no merge)"
    continue
  fi

  if ! gh_retry issue edit "$NUM" --repo "$REPO" --add-assignee @me >/dev/null; then
    echo "Error: could not claim #$NUM by assigning it." >&2
    exit 1
  fi
  touch "$LOG"

  set +e
  if jq -e 'any(.[]; .name == "research")' <<< "$LABELS" >/dev/null; then
    finished="closed"
    run_research "$NUM" "$TICKET_MODEL" "$TICKET_EFFORT" "$WT"
  else
    finished="merged"
    work_ticket "$NUM" "$TITLE" "$TICKET_MODEL" "$TICKET_EFFORT" "$WT"
  fi
  ticket_status=$?
  set -e
  if [[ $ticket_status -eq $EXIT_INPUT_APPROVAL && "${AGENT_EXCHANGE:-}" != 1 ]]; then
    record_outcome "paused — check supervised output approval or worker setup in $LOG"
    say "  #$NUM paused for supervised approval or worker setup. See $LOG."
    unlock_ticket
    continue
  fi
  if [[ $ticket_status -eq $EXIT_SIGNED_OUT ]]; then
    record_outcome "stopped — a provider is signed out; sign in again and resume"
    say "  #$NUM stopped: a provider is signed out. Sign in again, then resume with the same options."
    unlock_ticket
    exit 1
  fi
  if [[ $ticket_status -eq $EXIT_INPUT_HOLD ]]; then
    hand_back "$NUM" "${PHASE_FAILURE:-untrusted, incomplete or changed ticket inputs}" "$LOG"
    unlock_ticket
    continue
  fi
  case $ticket_status in
    0) record_outcome "$finished${PR_NUMBER:+ PR #$PR_NUMBER}" ;;
    2) record_outcome "ready — merge disabled by --no-merge" ;;
  esac
  unlock_ticket

  case $ticket_status in
    0) say "  #$NUM $finished." ;;
    2) say "  #$NUM stopped short of merging."; exit 0 ;;
    "$EXIT_INPUT_APPROVAL") exit 1 ;;
    *)
      if [[ $KEEP_GOING -eq 1 || -n "${TICKET_REVISION:-}" ]]; then
        say "  #$NUM handed back, moving on."
      else
        exit 1
      fi ;;
  esac
done

say ""
say "Stopping after --max-tickets $MAX_TICKETS ticket(s)."
