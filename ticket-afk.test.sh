#!/usr/bin/env bash
# Forced-limit rehearsal for ticket-afk.sh, run against a throwaway repo with
# `gh` and both agent CLIs stubbed.
#
# A usage limit must never reach hand_back. That is
# what burned tickets before the phase loop -- a rate-limited `claude -p` exits
# non-zero, the driver read that as "the agent wants a human", stripped
# ready-for-agent and commented on the issue. Here both engines report a limit on
# the first implement attempt, and the test asserts the driver swapped, waited,
# retried, and left the issue's labels and comments alone.
#
# Native relationship fixtures also exercise filtering, pagination, scheduling,
# blocker validation, and GitHub failures through the actual driver.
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
  *"pr create"*)                     touch "$STATE/pr-created" ;;
  *"pr list"*"--head ticket/87"*)
    if [[ ! -f "$STATE/committed" ]] \
        || { [[ -f "$STATE/stop-scenario" ]] && [[ ! -f "$STATE/pr-created" ]]; }; then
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
  *"pr list"*"--head ticket/"*) printf '[]' ;;
  # The inflight guard, which reads ticket NUMBERS rather than a count. Empty
  # unless a scenario names some in $STATE/inflight.
  *"pr list"*"--state open"*)        cat "$STATE/inflight" 2>/dev/null ;;
  *"api user"*)                      printf 'stub-login' ;;
  *"/sub_issues?per_page=100"*)
    if [[ -f "$STATE/fail-children" ]]; then echo "GitHub unavailable" >&2; exit 23; fi
    if [[ -f "$STATE/children.json" ]]; then
      cat "$STATE/children.json"
    else
      printf '[[{"number":87,"repository_url":"https://api.github.com/repos/zachjustice/osrs-trader","state":"open","labels":[{"name":"ready-for-agent"}],"assignees":[{"login":"stub-login"}],"body":""}]]'
    fi ;;
  *"api "*"/issues/"*)
    num="${joined#*/issues/}"; num="${num%% *}"
    query="${!#}"
    if [[ -f "$STATE/blocker-$num.json" ]]; then
      jq -r "$query" "$STATE/blocker-$num.json"
    else
      printf '{"issue_dependencies_summary":{"blocked_by":0}}' | jq -r "$query"
    fi
    exit $? ;;
  *"issue view "*"--json body"*) printf 'Body.\n\n## Model and effort\n\n**Sonnet 5.5, high effort.**\n' ;;
  *"issue view "*"--json title"*) printf 'A stub ticket' ;;
  *"issue view 99"*"--json labels"*)  printf 'ready-for-agent' ;;
  *"issue view "*"--json labels"*)
    if [[ -f "$STATE/human" ]]; then
      printf 'ready-for-human'
    else
      printf 'ready-for-agent'
    fi ;;
  *"issue edit 87"*"--add-assignee"*) ;;
  *"issue edit 87"*"--add-label ready-for-human"*) touch "$STATE/human" ;;
  *)                                  ;;
esac
exit 0
STUB
chmod +x "$STUBS/gh"
cat > "$STUBS/sleep" <<'STUB'
#!/usr/bin/env bash
[[ "$1" == 5 ]] && exit 0
exec /bin/sleep "$@"
STUB
chmod +x "$STUBS/sleep"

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
if [[ "\${AGENT_REPLY_MODE:-}" == "stop" && "$engine" == "claude" ]]; then
  git commit --quiet --allow-empty -m "stub implement" && touch "\$STATE/committed"
  printf 'Committed cleanly.\\n\\nImplemented the ticket.\\n\\n<promise>STOP</promise>\\n'
  exit 0
fi
if [[ "\${AGENT_REPLY_MODE:-}" == "blocked" && "$engine" == "claude" ]]; then
  git commit --quiet --allow-empty -m "stub partial work" && touch "\$STATE/committed"
  printf 'Partial implementation committed.\\n\\nOUTCOME: blocked\\nBLOCKER: Needs an operator decision.\\n'
  exit 0
fi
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
rm -f "$STATE/human" # simulate a person re-queuing the handed-back ticket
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

printf '\n--- scenario 4: an unexplained STOP after a clean commit ---\n'
git -C "$REPO_DIR" worktree remove --force "$WORK/wt2/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
touch "$STATE/stop-scenario"
: > "$RECORD"
WT_PATH="$WORK/wt4/osrs-ticket-87"
export WT_PATH
AGENT_REPLY_MODE=stop PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 1 6 --base-branch main \
  --worktree-dir "$WORK/wt4" > "$WORK/stop-out.txt" 2>&1
STOP_STATUS=$?

OUT="$WORK/stop-out.txt"
check "the unexplained STOP does not hand the ticket back" test "$STOP_STATUS" -eq 0
check "the contradictory tag is explained in the log" in_out "ignored an unexplained STOP tag"
check "a PR is opened for the committed work" in_rec "pr create"
check "the ticket is not labelled for a human" not_in_rec "--add-label ready-for-human"

printf '\n--- scenario 5: a real blocker after a partial commit ---\n'
git -C "$REPO_DIR" worktree remove --force "$WORK/wt4/osrs-ticket-87" >/dev/null 2>&1 || true
git -C "$REPO_DIR" branch -D ticket/87 >/dev/null 2>&1 || true
git -C "$REPO_DIR" push --quiet origin --delete ticket/87 >/dev/null 2>&1 || true
rm -rf "$STATE"; mkdir -p "$STATE"
: > "$RECORD"
WT_PATH="$WORK/wt5/osrs-ticket-87"
export WT_PATH
AGENT_REPLY_MODE=blocked PHASE_CAP=8 \
  "$REPO_DIR/ticket-afk.sh" 1 6 --base-branch main \
  --worktree-dir "$WORK/wt5" > "$WORK/block-out.txt" 2>&1
BLOCK_STATUS=$?

OUT="$WORK/block-out.txt"
check "the explicit blocker hands the ticket back" test "$BLOCK_STATUS" -ne 0
check "the hand-back retains the blocker reason" in_out "Needs an operator decision."
check "no PR is opened for partial work" not_in_rec "pr create"
check "the ticket is labelled for a human" in_rec "--add-label ready-for-human"

printf '\n--- scenario 6: a handed-back PR and stale sub-issue labels ---\n'
printf '87\n' > "$STATE/inflight"
: > "$RECORD"
"$REPO_DIR/ticket-afk.sh" 1 6 --base-branch main \
  --worktree-dir "$WORK/wt6" > "$WORK/handed-back-out.txt" 2>&1
HANDED_BACK_STATUS=$?

OUT="$WORK/handed-back-out.txt"
check "a handed-back PR does not block later iterations" not_in_out "Refusing to start"
check "stale sub-issue labels do not reselect a handed-back ticket" in_out "Frontier is empty"
check "the driver exits cleanly after excluding the hand-back" test "$HANDED_BACK_STATUS" -eq 0


printf '\n--- scenario 7: native filtering, assignment priority and paginated order ---\n'
rm -rf "$STATE"; mkdir -p "$STATE"
python3 - "$STATE" <<'FIXTURES'
import json,sys
from pathlib import Path
d=Path(sys.argv[1])
def child(n, **kw):
    result = dict(number=n, repository_url="https://api.github.com/repos/zachjustice/osrs-trader",
                  state="open", labels=[{"name":"ready-for-agent"}], assignees=[], body="")
    result.update(kw)
    return result
pages=[
 [child(95),child(94,assignees=[{"login":"stub-login"}]),
  child(1,state="closed"),child(2,labels=[]),
  child(3,assignees=[{"login":"someone-else"}]),
  child(4,repository_url="https://api.github.com/repos/other/repo",body="## Parent\n\n#6"),
  child(93,body="## Parent\n\n#999"),child(92,assignees=[{"login":"stub-login"}])],
 [child(91,assignees=[{"login":"someone-else"},{"login":"stub-login"}]),child(90)]]
(d/"children.json").write_text(json.dumps(pages))
FIXTURES
: > "$RECORD"
"$REPO_DIR/ticket-afk.sh" 10 6 --dry-run > "$WORK/frontier-out.txt" 2>&1
FRONTIER_STATUS=$?
OUT="$WORK/frontier-out.txt"
actual="$(sed -n 's/^  ticket:   #\([0-9]*\) .*/\1/p' "$OUT" | paste -sd, -)"
check "native filters preserve sibling order across pages within priority groups" test "$actual" = "94,92,91,95,93,90"
check "native selection succeeds without parent body metadata" test "$FRONTIER_STATUS" -eq 0
check "all sub-issue pages are requested" in_rec "--paginate --slurp"
check "selection never uses issue search" not_in_rec "issue list"
check "dry runs never invoke agents" test ! -f "$STATE/order"

printf '\n--- scenario 8: native open and closed blockers ---\n'
printf '{"issue_dependencies_summary":{"blocked_by":1,"total_blocked_by":2}}' > "$STATE/blocker-94.json"
printf '{"issue_dependencies_summary":{"blocked_by":0,"total_blocked_by":2}}' > "$STATE/blocker-92.json"
"$REPO_DIR/ticket-afk.sh" 1 6 --dry-run > "$WORK/blockers-out.txt" 2>&1
OUT="$WORK/blockers-out.txt"
check "open blockers exclude a ticket; closed prerequisites allow selection" in_out "ticket:   #92"

printf '\n--- scenario 9: missing and invalid dependency summaries ---\n'
for summary in '{}' '{"issue_dependencies_summary":{"blocked_by":null}}' \
  '{"issue_dependencies_summary":{"blocked_by":true}}' \
  '{"issue_dependencies_summary":{"blocked_by":"0"}}' \
  '{"issue_dependencies_summary":{"blocked_by":-1}}' \
  '{"issue_dependencies_summary":{"blocked_by":0.5}}'; do
  printf '%s' "$summary" > "$STATE/blocker-94.json"
  "$REPO_DIR/ticket-afk.sh" 1 6 --dry-run > "$WORK/invalid-out.txt" 2>&1
  invalid_status=$?
  OUT="$WORK/invalid-out.txt"
  check "invalid summary fails the driver: $summary" test "$invalid_status" -ne 0
  check "invalid summary is reported as a GitHub error" in_out "could not fetch #94's blocker count"
done

printf '\n--- scenario 10: exhausted GitHub retries ---\n'
touch "$STATE/fail-children"
: > "$RECORD"
"$REPO_DIR/ticket-afk.sh" 1 6 --dry-run > "$WORK/retries-out.txt" 2>&1
retry_status=$?
OUT="$WORK/retries-out.txt"
check "exhausted retries fail the driver" test "$retry_status" -ne 0
check "failure is not reported as an empty frontier" not_in_out "Frontier is empty"
check "all four attempts ran" test "$(grep -c '/sub_issues?' "$RECORD")" -eq 4
# Call the actual wrapper in isolation to check its original command status.
wrapper="$(sed -n '/^gh_retry() {/,/^}/p' "$REPO_DIR/ticket-afk.sh")"
( eval "$wrapper"; GH_RETRIES=1; GH_RETRY_DELAY=0
  gh_retry api "repos/zachjustice/osrs-trader/issues/6/sub_issues?per_page=100" >/dev/null 2>&1 )
check "retry wrapper preserves the command's exit status" test "$?" -eq 23


if [[ $FAILURES -ne 0 ]]; then
  printf '\n--- scenario 1 driver output ---\n'
  cat "$WORK/driver-out.txt"
  printf '\n--- scenario 2 driver output ---\n'
  cat "$WORK/merge-out.txt" 2>/dev/null
  printf '\n--- scenario 3 resume output ---\n'
  cat "$WORK/resume-out.txt" 2>/dev/null
  printf '\n--- scenario 3 foreign output ---\n'
  cat "$WORK/foreign-out.txt" 2>/dev/null
  printf '\n--- scenario 4 driver output ---\n'
  cat "$WORK/stop-out.txt" 2>/dev/null
  printf '\n--- scenario 5 driver output ---\n'
  cat "$WORK/block-out.txt" 2>/dev/null
  printf '\n--- scenario 6 driver output ---\n'
  cat "$WORK/handed-back-out.txt" 2>/dev/null
  printf '\n--- gh calls (scenario 2) ---\n'
  cat "$RECORD"
  printf '\nticket-afk.sh: %s check(s) failed\n' "$FAILURES"
  exit 1
fi

printf '\nticket-afk.sh: all checks passed\n'
