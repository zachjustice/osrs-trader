#!/usr/bin/env bash
# Forced-limit rehearsal for ticket-afk.sh, run against a throwaway repo with
# `gh` and both agent CLIs stubbed.
#
# It exists for one invariant: a usage limit must never reach hand_back. That is
# what burned tickets before the phase loop -- a rate-limited `claude -p` exits
# non-zero, the driver read that as "the agent wants a human", stripped
# ready-for-agent and commented on the issue. Here both engines report a limit on
# the first implement attempt, and the test asserts the driver swapped, waited,
# retried, and left the issue's labels and comments alone.
#
# Run: bash ticket-afk.test.sh
set -uo pipefail

SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# pwd -P so the harness exercises the same physical paths production does:
# mktemp -d hands back /var/folders/... on macOS, and /var is a symlink.
WORK="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$WORK"' EXIT

ORIGIN="$WORK/origin.git"
REPO_DIR="$WORK/work"
STUBS="$WORK/bin"
RECORD="$WORK/gh-calls.log"
STATE="$WORK/stub-state"
mkdir -p "$STUBS" "$STATE"

git init --quiet --bare "$ORIGIN"
git init --quiet -b main "$REPO_DIR"
mkdir -p "$REPO_DIR/.github"
cp -R "$SRC_DIR/.github/scripts" "$REPO_DIR/.github/scripts"
cp -R "$SRC_DIR/.github/prompts" "$REPO_DIR/.github/prompts"
cp "$SRC_DIR/ticket-afk.sh" "$REPO_DIR/ticket-afk.sh"
git -C "$REPO_DIR" config user.email test@example.com
git -C "$REPO_DIR" config user.name Test
git -C "$REPO_DIR" add -A
git -C "$REPO_DIR" commit --quiet -m "base"
git -C "$REPO_DIR" remote add origin "$ORIGIN"
git -C "$REPO_DIR" push --quiet -u origin main

# ---------------------------------------------------------------------------
# gh stub: answers the handful of reads one iteration makes, and RECORDS every
# call so the test can assert on what was never done.
# ---------------------------------------------------------------------------
cat > "$STUBS/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$RECORD"
joined="$*"
case "$joined" in
  *"pr view 1"*"--json state"*)
    # What GitHub says after `pr merge` ran: still open, i.e. the merge did not
    # take. The driver must not clean up on this.
    printf 'OPEN' ;;
  *"pr view 1"*"isCrossRepository"*)
    # gh-pr-state.mjs's gatherState. The reviewed marker names the worktree's
    # real HEAD, which is what makes derive-phase walk past the review row.
    printf '{"isDraft":false,"isCrossRepository":false,"labels":[],"comments":[{"id":"IC_1","body":"Reviewed via stub. <!-- pr-automation: reviewed sha=%s -->"}]}' \
      "$(git -C "$WT_PATH" rev-parse HEAD 2>/dev/null || echo unknown)" ;;
  *"pr view 1"*"--json comments"*)   printf '{"comments":[]}' ;;
  *"pr checks 1"*)                   printf '[{"name":"go","bucket":"pass","workflow":"PR CI"}]' ;;
  *"api graphql"*)
    printf '{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}' ;;
  *"pr merge"*)                      ;;
  *"pr list"*"--head ticket/87"*)
    if [[ ! -f "$STATE/committed" ]]; then
      printf '[]'
    elif [[ -f "$STATE/merge-scenario" ]]; then
      # Open at the pushed head, so derive-phase walks review -> merge.
      printf '[{"number":1,"state":"OPEN","headRefOid":"%s"}]' \
        "$(git -C "$WT_PATH" rev-parse HEAD 2>/dev/null || echo unknown)"
    else
      # A merged PR, so the first scenario reaches a clean terminal phase
      # instead of trying to open a real PR.
      printf '[{"number":1,"state":"MERGED","headRefOid":"deadbeef"}]'
    fi ;;
  # The inflight guard, which reads ticket NUMBERS rather than a count. Empty
  # unless a scenario names some in $STATE/inflight.
  *"pr list"*"--state open"*)        cat "$STATE/inflight" 2>/dev/null ;;
  *"api user"*)                      printf 'stub-login' ;;
  *"issue list"*)                     printf '87\n' ;;
  *"api repos/"*"/issues/87"*)        printf '0' ;;
  *"issue view 87"*"--json body"*)    printf 'Body.\n\n## Model and effort\n\n**Sonnet 5, high effort.**\n' ;;
  *"issue view 87"*"--json title"*)   printf 'A stub ticket' ;;
  *"issue edit 87"*"--add-assignee"*) ;;
  *)                                  ;;
esac
exit 0
STUB
chmod +x "$STUBS/gh"

# ---------------------------------------------------------------------------
# Agent stubs: both report a usage limit on their first invocation. On the
# second, claude does the work (a commit, which is what run_implement checks).
# ---------------------------------------------------------------------------
for engine in claude codex; do
  cat > "$STUBS/$engine" <<STUB
#!/usr/bin/env bash
count_file="\$STATE/$engine-count"
count=\$(( \$(cat "\$count_file" 2>/dev/null || echo 0) + 1 ))
printf '%s' "\$count" > "\$count_file"
printf '%s\\n' "$engine invocation \$count" >> "\$STATE/order"
if [[ \$count -le 1 ]]; then
  echo "You've hit your usage limit."
  exit 1
fi
if [[ "$engine" == "claude" ]]; then
  git commit --quiet --allow-empty -m "stub implement" && touch "\$STATE/committed" && echo "committed"
fi
exit 0
STUB
  chmod +x "$STUBS/$engine"
done

export PATH="$STUBS:$PATH"
# WT_PATH lets the gh stub read the worktree's real HEAD, so the reviewed marker
# it reports back matches what derive-phase is comparing against.
WT_PATH="$WORK/wt/osrs-ticket-87"
export RECORD STATE WT_PATH

# LIMIT_RETRY_INTERVAL=2 so the wait is observable but the test is not. It is
# used only because the stub names no reset time; a real reset stamp is floored
# at parse-limit-reset.mjs's MIN_WAIT_SECONDS.
OUT="$WORK/driver-out.txt"
LIMIT_RETRY_INTERVAL=2 PHASE_CAP=6 \
  "$REPO_DIR/ticket-afk.sh" 1 6 --base-branch main \
  --worktree-dir "$WORK/wt" > "$OUT" 2>&1
DRIVER_STATUS=$?

FAILURES=0
check() {
  local what="$1"; shift
  if "$@"; then
    printf 'ok   %s\n' "$what"
  else
    printf 'FAIL %s\n' "$what"
    FAILURES=$((FAILURES + 1))
  fi
}
# -- because every pattern here starts with a dash: without it grep reads
# "--add-label ready-for-human" as an option and fails, which would make each
# not_in_rec assertion pass for the wrong reason.
in_out()      { grep -qF -- "$1" "$OUT"; }
not_in_out()  { ! grep -qF -- "$1" "$OUT"; }
in_rec()      { grep -qF -- "$1" "$RECORD"; }
not_in_rec()  { ! grep -qF -- "$1" "$RECORD"; }

check "the driver exits 0 rather than failing on the limit" test "$DRIVER_STATUS" -eq 0
check "the implement phase ran" in_out "implement"
check "claude was tried first" grep -q '^claude invocation 1$' "$STATE/order"
check "codex picked the phase up after claude's limit" grep -q '^codex invocation 1$' "$STATE/order"
check "the swap was announced" in_out "retrying the same prompt on codex"
check "both engines limited was detected" in_out "both engines reported a usage limit"
check "the driver waited in process" in_out "waiting out the usage limit"
check "the phase was retried after the wait" grep -q '^claude invocation 2$' "$STATE/order"
check "the ticket reached a terminal phase" in_out "merged"

# Positive control: prove the recording works at all, so the three assertions
# below are about what the driver did and not about an empty file.
check "gh calls were recorded" in_rec "--add-assignee @me"

# The point of the whole exercise.
check "ready-for-agent was never stripped" not_in_rec "--remove-label ready-for-agent"
check "ready-for-human was never added"    not_in_rec "--add-label ready-for-human"
check "no comment was posted on the issue" not_in_rec "issue comment"

printf '\n--- scenario 2: a merge that did not take ---\n'
# ---------------------------------------------------------------------------
# Second scenario: the merge phase is reached but GitHub reports the PR did not
# merge. The cleanup that follows a merge deletes the worktree and the local
# branch, so this is the driver's only irreversible step -- it must hand the
# ticket back with the work intact rather than report success.
# ---------------------------------------------------------------------------
rm -rf "$WORK/wt2" "$STATE"; mkdir -p "$STATE"
: > "$RECORD"
touch "$STATE/merge-scenario"
WT_PATH="$WORK/wt2/osrs-ticket-87"
export WT_PATH
# Best-effort: scenario 1 may not have pushed the branch at all.
git -C "$REPO_DIR" worktree remove --force "$WORK/wt/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true

LIMIT_RETRY_INTERVAL=2 PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 1 6 --base-branch main \
  --worktree-dir "$WORK/wt2" > "$WORK/merge-out.txt" 2>&1
MERGE_STATUS=$?

OUT="$WORK/merge-out.txt"
check "the driver reports the ticket was handed back" test "$MERGE_STATUS" -ne 0
check "the merge phase was reached" in_out "merge"
check "an unmerged PR is not reported as merged" in_out "did not merge"
check "the branch and worktree are kept" in_out "worktree kept"
check "the local branch still exists" \
  git -C "$REPO_DIR" show-ref --verify --quiet refs/heads/ticket/87
check "the worktree still exists" test -d "$WORK/wt2/osrs-ticket-87"
# Positive control for this scenario: the merge really was attempted, so the
# assertions above are about the guard and not about never getting there.
check "the merge was attempted" in_rec "pr merge"
# ...and that it got there through real phase derivation (gh-pr-state.mjs read
# the PR's checks and threads) rather than by short-circuiting. The stub reports
# the PR already open at the worktree's HEAD with a reviewed marker for it, so
# this scenario walks straight to merge without re-running a review agent.
check "PR state was really gathered" in_rec "pr checks 1"

printf '\n--- scenario 3: the inflight guard vs. resuming a killed run ---\n'
# ---------------------------------------------------------------------------
# The loop keeps no state file, so a killed run is resumed by re-deriving the
# phase from git and GitHub. The inflight guard used to refuse to start at all
# whenever ANY ticket/* PR was open -- including the one the killed run had just
# opened -- which made the routine case unresumable. It must now refuse only on
# a PR this loop will not itself pick up.
#
# Scenario 2 left ticket/87's branch, worktree and open PR exactly as a killed
# run would, so this re-enters on that.
# ---------------------------------------------------------------------------
: > "$RECORD"
printf '87\n' > "$STATE/inflight"
LIMIT_RETRY_INTERVAL=2 PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 1 6 --base-branch main \
  --worktree-dir "$WORK/wt2" > "$WORK/resume-out.txt" 2>&1 || true

OUT="$WORK/resume-out.txt"
check "an open PR for a resumable ticket does not block the start" \
  not_in_out "Refusing to start"
check "the killed run's own ticket is picked back up" in_out "ticket:   #87"
check "it resumes at a derived phase rather than re-implementing" in_out "merge"

# The safety net the guard actually exists for: a ticket/* PR that is NOT on
# this loop's frontier -- hand-opened, or for a ticket someone else claimed.
: > "$RECORD"
printf '99\n' > "$STATE/inflight"
LIMIT_RETRY_INTERVAL=2 \
  "$REPO_DIR/ticket-afk.sh" 1 6 --base-branch main \
  --worktree-dir "$WORK/wt3" > "$WORK/foreign-out.txt" 2>&1
FOREIGN_STATUS=$?

OUT="$WORK/foreign-out.txt"
check "a ticket/* PR the loop will not resume still stops it" in_out "Refusing to start"
check "the refusal names the ticket"                          in_out "#99"
check "refusing to start is not a failure"  test "$FOREIGN_STATUS" -eq 0
check "it stopped before claiming anything" not_in_rec "--add-assignee @me"

if [[ $FAILURES -ne 0 ]]; then
  printf '\n--- scenario 1 driver output ---\n'
  cat "$WORK/driver-out.txt"
  printf '\n--- scenario 2 driver output ---\n'
  cat "$WORK/merge-out.txt" 2>/dev/null
  printf '\n--- gh calls (scenario 2) ---\n'
  cat "$RECORD"
  printf '\nticket-afk.sh: %s check(s) failed\n' "$FAILURES"
  exit 1
fi

printf '\nticket-afk.sh: all checks passed\n'
