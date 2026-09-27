# Plan: a hands-off phase loop for #6's sub-issues

Turn `ticket-afk.sh` from a one-shot "implement and open a PR" driver into an
unattended per-ticket phase loop that implements, reviews, fixes, and merges
each of #6's eleven sub-issues (#87-#97) into `user-login`, and that survives a
Claude or Codex usage limit by swapping providers and then waiting in process.

Branch off `user-login`, not `main`: `main`'s copy of `ticket-afk.sh` is 13
commits stale and lacks `--base-branch`, the `gh_retry` wrapper, and the
`pipefail` fixes that nine landed tickets already depend on.

## Why this shape

The review/fix state machine already exists and is engine-agnostic:
`gh-pr-state.mjs` gathers PR state (threads, markers, CI check conclusions,
attempt count), `pr-automation.mjs` decides purely, `post-review-findings.mjs`
and `apply-pr-decision.mjs` execute. Only the *runner* is being moved, from a
self-hosted Actions job into the operator's terminal, because an Actions job is
unobservable while it runs. `pr-reviewer.yml` and `pr-fixer.yml` stay disabled
and remain available by `workflow_dispatch`; `pr-automation.test.mjs` keeps
covering the decision logic either way.

The local gate is deleted. The implement agent already runs the checks, and
`pr-ci.yml` is the authority on the ones that matter. The gate's one
non-test rule -- "no e2e test file or frozen fixture was modified" -- goes with
it: that rule came from epic #36, where every ticket was behavior-preserving,
and it is actively wrong for #6, whose tickets each *require* a new e2e test
(#89's final acceptance criterion, and its siblings').

## Step 0 -- Prep (one-time, no script changes)

- Backfill native GitHub dependency edges for #87-#97 from each body's
  `## Blocked by` list, via `gh api repos/{repo}/issues/{n}/dependencies/blocked_by`.
  Today all eleven report `blocked_by: 0` while their bodies name real
  blockers, so `open_blockers` is decorative and the frontier is numeric-order
  luck. With real edges the loop stops on its own when everything left is
  blocked.
- Verify the backfill by re-reading `issue_dependencies_summary` for all
  eleven and diffing against the parsed prose.
- Prune the stale `osrs-ticket-77` worktree (ticket/77 merged as #86).

## Step 1 -- Phase derivation and worktree reuse

Replace the linear body of the iteration with a phase derived at ticket entry
from git and GitHub only -- no new state file:

| Observed state | Phase |
| --- | --- |
| no `ticket/N` branch | implement |
| branch with commits, no PR | open PR |
| PR open, no review marker for `HEAD` | review |
| PR open, unresolved agent-fixable findings | fix |
| PR open, CI red, CI-fix budget left | ci-fix |
| PR open, CI green, no blocking findings | merge |
| `ready-for-human`, or over `ATTEMPT_CAP` | skip; next ticket |

Two existing behaviors have to change for this to be re-enterable:

- `[[ -e "$WT" ]] && exit 1` becomes "reuse the existing worktree if it is on
  `ticket/N`, fail only on a genuine collision." A relaunch always finds the
  worktree it left behind.
- The `PARALLEL=0` inflight guard stays but is now effectively dead: the driver
  merges, so nothing is in flight at the top of the next iteration. Keep it as
  a safety net against a hand-opened PR.

## Step 2 -- Delete the gate, keep the "no commits" check

- Remove `run_gate` and its `GATE_FAILURE` marker plumbing entirely, along
  with the `gofmt`/`npm`/`go` command preflight that existed only for it.
  `gh`, `git`, and `node` remain required.
- Keep the "agent made no commits" hand-back: an implement run that produced
  nothing is a real failure, not a verification result.
- The PR body's gate paragraph is rewritten to say the PR is gated on `pr-ci.yml`
  and a local agent review.

## Step 3 -- Review phase (local runner, existing engine)

Per round, on the PR head:

```
run-agent.sh review gpt-5.6-sol high .github/prompts/pr-review.md <findings.json>
node .github/scripts/post-review-findings.mjs <pr> "$(git rev-parse HEAD)" <findings.json>
```

Findings land on the real PR as review threads with their existing markers, so
the loop's state is durable: kill the driver mid-cycle and the next run reads
where it was from GitHub. Review runs immediately after the PR is opened,
concurrently with CI -- it does not wait for green, because in practice the
implement agent has already run the suite and a red CI here is rare.

`run-agent.sh` needs three changes to work outside Actions:
- `RUNNER_TEMP` already defaults to `/tmp`; point it at the driver's log dir
  instead so the findings and provider files are per-ticket.
- Bidirectional provider swap (Step 5).
- Replace `::warning::`/`::error::` workflow commands with plain stderr lines.

## Step 4 -- Fix phase, batched by round

The round -- not the finding -- is the unit, so one agent run addresses every
agent-fixable finding and is followed by one re-review. Two additions to the
existing scripts, both unit-testable alongside `pr-automation.test.mjs`:

- `pr-automation.mjs`: a `selectAllFixes(state)` beside `selectNextFix`,
  returning every unresolved agent-fixable thread (same fork/canPush/cap
  guards), and a `select-all-fixes` CLI verb. `selectNextFix` is left alone so
  the workflows keep working.
- `finish-fix.mjs`: a batch mode taking a JSON array of
  `{threadId, outcome, note}` that replies in and resolves each thread, bumps
  the attempt counter **once**, and never dispatches `pr-fixer.yml`. The
  existing per-thread argv path is untouched.

The fix prompt is `.github/prompts/pr-fix.md` concatenated with every selected
finding's body. Model and effort come from the highest tier any finding in the
round names, via `MODEL_TIERS`.

## Step 5 -- Providers and the usage limit

- **implement**: `claude -p` with the ticket's own annotated model and effort
  (`ticket_model`/`ticket_effort`; #89 says Sonnet 5, high).
- **review**: `codex exec` at `gpt-5.6-sol`, high.
- **fix** / **ci-fix**: the tier the round's findings name.

`run-agent.sh` becomes bidirectional: it takes the engine to try first and, if
that engine's own output matches the usage-limit signature, retries the same
prompt on the other engine via `MODEL_TIERS` (extended with the inverse
mapping). Two invariants:

- **Detection reads the agent's output, never its exit status.** Both CLIs exit
  non-zero for a dozen unrelated reasons that genuinely deserve a human.
- **A usage limit must never reach `hand_back`.** That is what burned tickets
  before: a rate-limited `claude -p` exits non-zero, and the old script read
  that as "the agent wants a human", stripped `ready-for-agent`, and commented
  on the issue.

When *both* engines report a limit for the same phase, the driver waits in
process rather than exiting -- the operator starts the script by hand, so there
is no supervisor to relaunch it. It parses a reset time out of the CLI's own
message when one is present, otherwise retries every 10 minutes, logging each
attempt so a `tail -f` shows waiting rather than hanging. Phase derivation
(Step 1) is what makes the retry safe: it re-enters at whatever phase the
branch and PR say the ticket reached, so a limit mid-implement resumes
implement and a limit mid-review resumes review. A Ctrl-C during the wait costs
nothing; restarting lands on the same phase.

## Step 6 -- CI and merge

- Poll `gh pr checks` for `pr-ci.yml`'s checks until conclusive.
- **Red CI** gets its own budget of 2 rounds, separate from the review
  `ATTEMPT_CAP`: fetch `gh run view --log-failed`, run a ci-fix round, push,
  re-poll. This budget lives in the driver and is consulted *before*
  `decideReview`, because `decideReview` treats red CI as `ready-for-human`
  outright -- the pure function and its tests stay untouched.
- **Merge** when CI is green and a review round returns no blocking findings,
  by letting `decideReview` reach `action: "merge"` and running
  `apply-pr-decision.mjs` with `PR_AUTOMATION_MERGE_ENABLED=true`. It squashes
  and deletes the branch.
- After merging: remove the worktree, `git fetch origin user-login`, and cut
  the next ticket from the updated base. #89 needs #87's schema merged, which
  is why nothing stacks.

## Step 7 -- Observability and stopping

- Per-ticket logs stay in `.scratch/afk-logs/ticket-N.log`, every phase
  `tee`d, with a phase banner per entry so `tail -f` reads as a timeline.
- The loop stops on: empty frontier, all remaining tickets blocked, a ticket
  handed back to a human, or a non-limit agent failure. `hand_back` stays for
  exactly those, and is unreachable from a usage limit.

## Verification

- `node --test .github/scripts/` for `selectAllFixes` and `finish-fix`'s batch
  mode, including that a batch bumps `attempts` by one and dispatches nothing.
- `./ticket-afk.sh 1 6 --base-branch user-login --dry-run` prints the frontier
  in real dependency order (#87 or #88 first, never #97).
- One supervised end-to-end run on the cheapest ticket, watched via `tail -f`,
  before leaving it unattended.
- A forced-limit rehearsal: stub the agent command with a script that prints a
  usage-limit line, and prove the driver swaps providers, then waits, and that
  the ticket keeps `ready-for-agent` with no issue comment.

---

## Implementation log (2026-09-26)

Steps 0-7 are landed. Two verification items are the operator's, below.

**Step 0.** Backfilled native `blocked_by` edges for #87-#97 from each body's
`## Blocked by` prose, and verified every edge against the parsed prose. Also
backfilled #98 and #99, which appeared after this plan was written: they are
children of #10 and #11 rather than #6, so they never reach this epic's
frontier, but leaving their edges blank would leave the same landmine for an
`--epic 10` run. Pruned the stale `osrs-ticket-77` worktree. The dry run now
reports #87 unblocked and the other ten blocked, which is the check this step
existed for.

**New tested seams.** Four, all run by `pr-ci.yml`'s `scripts` job:

- `derive-phase.mjs` (`derivePhase`) -- step 1's table as a pure function over
  observations, with `derive-phase.test.mjs` covering every row and the
  orderings that give the table its meaning. The plan left this in bash; ~80
  lines of untested branching on labels, markers, CI conclusions and two budgets
  is exactly what `pr-automation.mjs` exists not to be, so `ticket-afk.sh` now
  only gathers observations and executes.
- `parse-limit-reset.mjs` (`isUsageLimit`, `parseResetDelaySeconds`) -- step 5's
  detection and reset-time parsing, so the signature that must never
  misclassify a failure is under test rather than a grep in bash.
- `parse-round-outcomes.mjs` -- reads a batched round's `OUTCOMES:` block and
  guarantees one entry per selected finding, defaulting anything dropped or
  malformed to `failed`.
- `run-agent.test.sh` and `ticket-afk.test.sh` -- bash harnesses with `gh` and
  both CLIs stubbed, for the process wiring no unit test reaches: which engine
  ran and with which model, what exit status a usage limit produces, and the two
  driver scenarios (a doubly-limited implement phase, and a merge that did not
  take).

**Deviations, and why.**

1. *A separate round prompt.* Step 4 said the fix prompt is `pr-fix.md`
   concatenated with the findings. `pr-fix.md` says "fix **only** the one
   finding" and asks for exactly one `OUTCOME:` line, so concatenating it with
   five findings produces a prompt that contradicts itself and cannot report
   per-finding outcomes. Added `.github/prompts/pr-fix-round.md` instead, which
   borrows `pr-fix.md`'s verification rules and asks for an `OUTCOMES:` array;
   each prompt now names the other.
2. *A reviewed-sha marker had to be invented.* Step 1's "no review marker for
   `HEAD`" row assumed one existed; nothing recorded a review. Added
   `buildReviewedComment`/`parseReviewedShas` -- a visible comment carrying
   `<!-- pr-automation: reviewed sha=... -->`, deliberately not matched by
   `MARKER_RE` so a review record never counts as an outstanding finding.
3. *Zero CI checks is pending, not green.* `decideReview` reads an empty check
   list as vacuously green. `pr-ci.yml`'s `changes` job is unconditional, so
   zero "PR CI" checks means they have not registered yet, and reusing that
   reading would merge before CI ever ran. `derivePhase` has its own
   `ciStatus` for that one difference; `decideReview` is untouched.
4. *A `push` phase.* Step 1's table has no row for "local branch is ahead of the
   PR's head", which a killed driver leaves behind. Deciding anything from PR
   state in that situation decides about the wrong diff.
5. *`--no-merge`.* Added so the first live runs can exercise every phase without
   merge authority, which is what the supervised run below needs.

6. *The merge is verified before anything is deleted.* Step 6 says merging is
   `apply-pr-decision.mjs` with `PR_AUTOMATION_MERGE_ENABLED=true`, then "remove
   the worktree". Doing that on the pipeline's exit status alone means a merge
   refused by branch protection, a conflict, or a network blip deletes the
   worktree and the local branch and reports the ticket merged. `run_merge` now
   asks GitHub whether the PR is actually `MERGED` and hands the ticket back with
   the work on disk otherwise. This is the driver's only irreversible step, and
   `ticket-afk.test.sh`'s second scenario drives it: the PR reaches the merge
   phase, GitHub reports it still open, and the branch and worktree survive.

7. *A `PHASE_CAP` backstop.* Not in the plan. The real bounds are `ATTEMPT_CAP`
   and `CI_FIX_CAP`, but both are per-PR budgets read off GitHub; neither bounds
   a phase that somehow neither advances nor terminates. Unattended, that is an
   infinite loop burning tokens, so the pass counter caps at 24 and hands back.

8. *Two bash suites in `pr-ci.yml`, and `AGENT_PROVIDER` on `pr-reviewer.yml`.*
   Verification named only `node --test .github/scripts/`. `run-agent.test.sh`
   and `ticket-afk.test.sh` are new tested seams the plan did not anticipate
   (see above) and are worth no less in CI than the unit tests; the path
   filters are what keeps them off unrelated PRs. `AGENT_PROVIDER` is the
   provider string `post-review-findings.mjs` now records in the reviewed
   marker -- the workflow has to pass it for its own review comments to carry
   the same attribution the driver's do.

9. *`jq` joins `gh`, `git` and `node` as a hard dependency.* Step 2 says "`gh`,
   `git`, and `node` remain required". The driver reads every JSON answer with
   `jq`, as `run-agent.sh` and `pr-reviewer.yml` already did, so the preflight
   names it too.

**Fixed after review.** A two-axis `/code-review` pass found these; each is now
covered by a test:

- *The frontier could read a GitHub outage as "everything is blocked".*
  `open_blockers` was called in a command substitution, so its `exit 1` exited
  only the subshell and its empty output counted the candidate as blocked. That
  is the exact failure `gh_retry`'s own header says was designed out for
  `frontier_candidates`. It now returns a status and passes the count out in a
  variable, and rejects a non-numeric answer.
- *A missing second engine burned a ticket.* `run_one` on an absent CLI gets
  status 127 with no limit signature, so `run-agent.sh` exited 127 and the driver
  hand-backed -- despite its own warning promising a wait. It now reports
  `EX_TEMPFAIL` when the swap target is not installed, and requires the review
  engine up front, since review, fix and ci-fix all need it.
- *A review could be discarded for discussing quotas.* Limit detection ran on the
  findings payload, so a single finding about rate limiting would fail the
  review, swap engines, and could park the driver on a review that had already
  finished. A schema-valid payload is now never re-read, and an otherwise
  successful run is scanned only in its last 5 lines.
- *The CI-fix budget was bounded per process, not per PR.* Held in a shell
  variable, it was handed back in full by every relaunch -- and the no-state-file
  design makes relaunching routine. It is now recorded on the PR
  (`<!-- pr-automation: ci-fix round=N -->`) and read back by `parseCiFixRounds`.
- *`wait_for_limit` could kill the driver.* `[[ -s "$limit_file" ]] && tail -5`
  was the last command in a `{...} | tee` group, and errexit is live again by the
  time the wait runs, so an absent limit file aborted the run mid-ticket.
- *`hand_back` was not idempotent.* Phase derivation routes an already-handed-back
  ticket straight to it, so each relaunch added another identical comment. It now
  recognizes the label and returns.
- *Unchecked statuses.* An empty `select-all-fixes` result slipped past the
  `count == 0` guard and ran an agent on a prompt with no findings; a failed
  `pr_for_branch` read as "a PR already exists, continuing"; `git push` was masked
  behind `gh pr create` in one pipeline. Each is checked, and the phases that had
  no `PHASE_FAILURE` now name their own failure.
- *`run-agent.sh` resolved its own directory with `pwd`, not `pwd -P`*, which is
  the symlink trap below.
- *One tautological test.* `assert("dispatchFixer" in deps === false)` tested the
  test's own fake. Replaced with the observable behaviour that took the
  self-dispatch's place: a leftover finding ends the round with `needs-fix` still
  on the PR, and the driver picks the next round up from phase derivation.

Also from that pass, and applied: the four verbatim copies of the
agent-invocation block are one `run_phase_agent`; `STATE_FILE` is used rather
than re-spelled; the `RUN_AGENT_SAFE`/`--safe`/`YOLO` double negative is resolved
once at startup; `--safe` now actually takes the prompts back on codex instead of
being silently ignored; phase decisions and worktree moves are `tee`d into the
ticket log so `tail -f` shows the whole timeline; and `run_wait_ci` no longer
prints "CI left pending" on its success path.

**Fixed after a second review pass.** A repeat two-axis `/code-review` found
these; the first three are covered by new tests:

- *The inflight guard defeated the resume invariant it sat next to.* It refused
  to start whenever ANY `ticket/*` PR was open -- including the one a killed run
  had just opened, which is the routine case the no-state-file design exists
  for. Worse, the frontier excluded every assigned ticket, and the loop assigns
  a ticket the moment it starts it, so even past the guard a killed run could
  not find its own work. The frontier now also takes tickets assigned to the
  driver's own login, resumable ones first, and the guard refuses only on a PR
  this loop will not itself pick up. `ticket-afk.test.sh`'s third scenario
  drives both halves.
- *A failed fix round was not charged an attempt.* `finish-fix.mjs`'s batch call
  was the last statement of `run_fix` with no `PIPESTATUS` check, so a failure
  returned 0, spent no attempt, and let the next pass re-derive `fix` and re-run
  the agent on the same findings until `PHASE_CAP`.
- *`run_review` checked the wrong pipeline stage.* `PIPESTATUS[0]` is
  `gh-pr-state.mjs`, but the failure it names is the label update -- the LAST
  node in the pipeline, whose status was discarded. All three stages are checked.
- *The stop sentinel could fire on the prompt that describes it.* `codex exec`
  echoes its prompt into the transcript `run_implement` greps, so an unanchored
  `<promise>STOP</promise>` match could hand the ticket back on the instruction
  rather than on the agent's answer. The match is anchored to a line of its own,
  and the prompt only ever names the tag mid-sentence.
- *`hand_back` could abort halfway through itself.* Its two writes called `gh`
  raw, so under errexit a blip moved the label without posting the reason, or
  killed the driver inside its own failure path. Both go through `gh_retry` and
  warn rather than abort. `gh pr create`, `gh pr checks` and `gh run view` stay
  raw on purpose -- for them a non-zero status is an answer, not a blip -- and
  `gh_retry`'s header now says so.
- *Leftover Actions syntax in two locally-run scripts.* `finish-fix.mjs` and
  `post-review-findings.mjs` still printed `::warning::` lines, which reach the
  operator's `tail -f` rather than a workflow log.
- *Duplication.* The four copies of push-tee-check are one `push_branch`; the
  six hand-rolled `say ... | tee -a "$LOG"` sites use the `log_say` that exists
  to be exactly that; `derivePhase`'s `ciFixRounds` parameter is gone, since the
  driver sourced it from the same `state.ciFixRounds` the module already prefers.

**Two bugs this work turned up, worth knowing about.**

- `.github/scripts`'s `main()` guard compares `resolve(process.argv[1])` against
  `import.meta.url`, which is the realpath. Hand any of these modules a path
  that reaches it through a symlink and the guard silently fails: `main()` never
  runs, the module exits 0 having printed nothing. `ticket-afk.sh` resolves
  `ROOT_DIR` with `pwd -P` for that reason.
- `local a="$1" b="x$a"` does not work: bash makes every name in one `local`
  statement local (and unset) before running the assignments, so under `set -u`
  the second assignment dies on an unbound variable.

**Left to the operator.** Both cost real tokens and merge real PRs:

- One supervised end-to-end run on #87, watched via
  `tail -f .scratch/afk-logs/ticket-87.log`. `--no-merge` first if you want to
  see review and fix rounds land on a real PR without merging it.
- Enabling it unattended for the rest of the epic
  (`./ticket-afk.sh 11 6 --base-branch user-login --keep-going`).

The forced-limit rehearsal the plan asked for did NOT need a live run: it is
`ticket-afk.test.sh`, which stubs both CLIs to report a usage limit and asserts
the driver swapped, waited, retried, and left `ready-for-agent` on the issue
with no comment.
