# PR workflow: automated review, fix, and merge

Opened PRs are reviewed, fixed, and merged by automation rather than by an agent
working the PR by hand. The runner is `ticket-afk.sh`'s local phase loop (see
"The local phase loop" below), which drives a ticket from implement to merged in
one process. It runs Codex non-interactively, falling back to the other provider
when a subscription usage limit is hit - see "Provider swap and usage limits"
below. The entire label/draft/merge decision is a pure function,
`.github/scripts/pr-automation.mjs` (`decideReview`, `selectAllFixes`), tested
by `.github/scripts/pr-automation.test.mjs`. Read that module before changing
PR-automation behavior; nothing about labels, draft status, CI conclusions,
forks, or the attempt cap should branch anywhere else.

The decision module and its tests run in `pr-ci.yml`'s `scripts` job, which also
runs `run-agent.test.sh` and `ticket-afk.test.sh`.

## What `decideReview` decides

Given a PR's state, `decideReview` returns an action plus label and draft
changes:

- **Fork, unpushable branch, attempt cap reached, or a review that failed schema
  validation**: `ready-for-human`, draft.
- **CI pending**: noop, wait.
- **CI red, or any human-judgment finding**: `ready-for-human` (plus `needs-fix`
  if agent-fixable findings also remain), draft.
- **Agent-fixable findings only**: `needs-fix`, draft.
- **CI green, no findings**: merge (undraft first if needed).

Draft status is the interlock: GitHub refuses to merge a draft PR, so a PR
mid-fix or awaiting judgment cannot merge regardless of what a comment or the
diff claims.

## The local phase loop

`ticket-afk.sh` picks the next unblocked ticket off an epic's frontier and
drives it to a merged PR in one process - implement, open PR, review, fix,
CI-fix, merge. It runs in the operator's terminal rather than in Actions
because an Actions job is unobservable while it runs and the operator wants a
`tail -f`.

It keeps **no state file**. Every pass re-derives the one phase to run next from
git and GitHub, so killing the driver mid-cycle and relaunching it resumes where
it was:

| Observed state | Phase |
| --- | --- |
| no `ticket/N` branch, no worktree for it, or no commits on it | implement |
| commits, no PR | open PR |
| local branch ahead of the PR's head | push |
| PR open, no review marker for `HEAD` | review |
| PR open, unresolved agent-fixable findings | fix |
| PR open, CI red, CI-fix budget left | ci-fix |
| PR open, CI pending (or checks not registered) | wait |
| PR open, CI green, no blocking findings | merge |
| `ready-for-human`, past `ATTEMPT_CAP`, or out of CI-fix budget | skip |

A `skip` hands the ticket to a person: the issue gets `ready-for-human`, loses
`ready-for-agent`, and gets one comment with the tail of the run log. That is
idempotent -- a ticket already handed back is recognized and not re-labelled or
re-commented -- and it ends the run unless `--keep-going` moves the loop to the
next ticket. The loop also stops when the frontier is empty, when everything left
is blocked, on a non-limit agent failure, on `--no-merge` once a ticket is
mergeable, and loudly on a GitHub error that outlives `gh_retry`.

GitHub's issue-list search can lag a label edit. The driver checks each
candidate's current labels directly before selecting it, so a just-handed-back
issue cannot be selected again. An open PR for a `ready-for-human` issue is left
for inspection and does not block `--keep-going` from working on unrelated
tickets; an active PR outside the frontier still blocks the run.

The implement prompt asks for `OUTCOME: complete` or `OUTCOME: blocked` with a
`BLOCKER:` reason. `implement-outcome.mjs` combines that report with the process
exit and git state. An explicit blocker stops even after a partial commit. A
successful run with a clean committed change enters PR review; an unexplained
legacy `STOP` tag cannot veto it. No commit, an uncommitted worktree, or a failed
process still hands the ticket back. PR review and CI decide whether the
committed change is acceptable.

That table is a pure function, `.github/scripts/derive-phase.mjs`
(`derivePhase`), tested row by row in `derive-phase.test.mjs` - the same split
`pr-automation.mjs` uses. The driver's bash only gathers observations and
executes; a branch condition appearing in `ticket-afk.sh` belongs in the module
instead. Three choices in it are deliberate:

- **Review does not wait for CI.** The implement agent already ran the suite, so
  red CI here is rare, and reviewing while CI runs is free.
- **Findings are fixed before a red CI is chased.** A fix round pushes a commit
  that re-runs CI anyway.
- **Red CI gets its own budget of 2 rounds, consulted before `decideReview`**,
  because `decideReview` treats red CI as `ready-for-human` outright. That pure
  function and its tests are untouched; the driver's budget is what grants the
  second chance. The budget is recorded on the PR
  (`<!-- pr-automation: ci-fix round=N -->`, read back by `parseCiFixRounds`)
  rather than counted in the driver's own process, for the same reason as the
  reviewed marker: a count in a shell variable is handed back in full by every
  relaunch, and "2 rounds" would bound nothing. For the same reason the module
  does *not* reuse
  `decideReview`'s vacuously-green reading of an empty check list: `pr-ci.yml`'s
  `changes` job is unconditional, so zero "PR CI" checks means they have not
  registered yet, and calling that green would merge before CI ever ran.

Durability comes from GitHub, not from local files. Findings land as real review
threads with their existing markers, and each review round leaves a
`<!-- pr-automation: reviewed sha=... -->` comment naming the head it reviewed
(`post-review-findings.mjs`'s `buildReviewedComment`, read back by
`gh-pr-state.mjs`'s `parseReviewedShas`). Without that marker a relaunch could
not tell "PR opened, never reviewed" from "reviewed, nothing found".

### The round is the unit

The local loop answers a whole review round in one agent run and then
re-reviews it. That takes three things:

- `pr-automation.mjs`'s `selectAllFixes` (every unresolved agent-fixable thread,
  with the fork/canPush/cap guards) and `roundModelEffort` (the deepest tier and
  highest effort any finding in the round names - a single run must not silently
  downgrade a finding that happens to be listed second).
- `.github/prompts/pr-fix-round.md`, which asks for an `OUTCOMES:` JSON array
  with one entry per finding. `parse-round-outcomes.mjs` reads it and guarantees
  exactly one entry per selected finding: anything dropped, malformed, or
  reported with an outcome other than the literal `fixed` comes back `failed`,
  which routes the PR to a human rather than resolving a finding nobody fixed.
- `finish-fix.mjs`'s `runBatch`, which replies in and resolves every thread in
  the round and charges the round **one** attempt (every reply carries the same
  `fixer-attempts:N`, and `fetchAttempts` takes the max). It dispatches nothing
  - the driver runs the next phase itself.
- A scoped re-review. `review-context.mjs` appends the last reviewed head and
  every finding so far, with its reply, to the review prompt, and
  `pr-review.md`'s "Scope" limits that follow-up review to those findings, the
  change set since that head, and the acceptance criteria.

### No local gate

An earlier version of the driver ran the whole suite locally before opening a
PR, including a rule that no e2e test file or frozen fixture had been modified.
Both are gone. That gate came from epic #36, where every ticket was
behavior-preserving; it is actively wrong for #6, whose tickets each *require* a
new e2e test. `pr-ci.yml` is the authority, and the review pass is the second
opinion. One hand-back survives from it: an implement run that produced no
commits is a real failure, not a verification result. The implement outcome
check also requires a clean worktree, so the PR contains all of the agent's
intended files.

### Dependency edges are load-bearing

The frontier's "zero open blockers" test reads GitHub's native issue
dependencies, not the `## Blocked by` prose in a ticket body. #6's children
reported `blocked_by: 0` while their bodies named real blockers, which made the
frontier numeric-order luck; the edges were backfilled from that prose before
the loop was first run. A new epic's children need the same backfill, or the
loop will start a ticket whose prerequisites have not merged.

### Claiming a ticket, and picking it back up

A ticket is claimed by assigning it to the driver's own GitHub login, and the
frontier is every unblocked `ready-for-agent` child of the epic that is either
unassigned or **already assigned to that same login** -- the latter first. The
second set is what makes the no-state-file design resumable: the loop claims a
ticket the moment it starts it, so without it a killed run could never pick its
own work back up, and phase derivation would have nothing to derive a phase
for. A ticket assigned to anyone else is left alone.

For the same reason, the inflight guard (`--parallel` to disable) does not
refuse on just any open `ticket/*` PR. It refuses only on one this loop will
*not* resume -- hand-opened, or for a ticket that has left the frontier --
because the PR a killed run left behind is precisely what the next run is
meant to walk back into.

## Finding markers

Each review finding ends with exactly one invisible HTML-comment marker (the
`pr-automation:` prefix avoids collision with other bots' markers):

```
<!-- pr-automation: agent-fixable model=gpt-6-luna effort=medium -->
<!-- pr-automation: needs-human -->
```

Query outstanding findings via the GraphQL `reviewThreads` query (thread
resolution needs the thread's node id, not the REST comment id — there is no
`gh` shortcut for `resolveReviewThread`). An unresolved thread with the
`agent-fixable` marker is fixable; anything else — `needs-human`, an
unrecognized marker, a missing one — is fail-safe treated as needing a human.
`selectAllFixes` picks every unresolved agent-fixable thread, oldest first, and
ignores the rest.

A finding with no file/line, one whose line falls outside every hunk of the
PR's diff, or one naming a file the PR doesn't touch at all, can't be posted
as a review comment — GitHub rejects the last two with a 422 naming
`pull_request_review_thread.line` and `pull_request_review_thread.path`
respectively, and `post-review-findings.mjs` treats both as a routine
reviewer miss and falls back to a plain top-level PR comment carrying the
same marker. Those
never show up in `reviewThreads`, so `gh-pr-state.mjs`'s `parseGeneralFindings`
scans the same top-level comments `gatherState` already fetches for the
attempts marker and turns each markered one into a synthetic thread (id
`comment:<graphql-id>`, always unresolved). `decideReview` and `selectAllFixes`
see it exactly like a review-thread finding. It has no thread to resolve, so
`finish-fix.mjs` marks it handled by rewriting its own marker to a spent form
(`<!-- pr-automation: fixed -->`) instead of calling `resolveReviewThread`.

A fix round answers each finding by replying *inside that finding's review
thread* (GraphQL `addPullRequestReviewThreadReply`), not with a top-level PR
comment — "Fixed using `<model>`" only means something next to the finding it
answers. The reply names the concrete change: the agent's required `NOTE:`
line, plus the list of files the fix touched.

An attempt count rides in a marker on that reply
(`<!-- pr-automation: fixer-attempts:N -->`), bumped once per fix round. It is
appended to the reply rather than posted as its own comment, because a
comment whose entire body is an HTML comment renders as an empty box on the
PR. `gatherState` reads the marker from review-thread comments *and* from
top-level PR comments, so PRs from before that change still count. Past
`ATTEMPT_CAP` (5, in `pr-automation.mjs`) the module forces `ready-for-human`
and stops, so the review-fix cycle always terminates even if a finding keeps
recurring.

## Model tiers

The reviewer assigns each agent-fixable finding a tier, since the review pass
is the only point in the cycle that has read the diff, the surrounding code,
and the finding together:

| Tier | Model | For |
| --- | --- | --- |
| `cheap` | `gpt-6-luna` | Mechanical, single-site fixes: gofmt, a lint nit, a typo, a rename, one more table-test case. |
| `standard` | `gpt-5.6-terra` | Default. Ordinary changes spanning a few files: a missing error path, a new test, a small refactor. |
| `deep` | `gpt-6-sol` | Domain reasoning or cross-package invariants: scoring, filtering, allocation, replay, concurrency, the `market.db`/`journal.db` boundary. |

Effort is `low | medium | high | xhigh`, defaulting to `high`; `max` and
`ultra` are excluded. The assigned tier is in each finding's marker and the tier
actually used appears in the fix round's reply, so routing is auditable. A
re-raised finding whose prior fix attempt is visible in the thread gets
escalated to a higher tier than the one that already failed — that's the review
prompt's job, not the decision module's; there is no separate escalation state.

The model name in a marker is untrusted input (a comment anyone with write
access can edit) that reaches `codex exec -m` as a command argument.
`pr-automation.mjs`'s `MODEL_TIERS` allowlist is the single point that
constrains it: an absent, unrecognized, or malformed model or effort falls
back to `standard` at `high` silently, never the raw value and never an
error. The review's own output schema also restricts `fixModel`/`fixEffort`
to the same enums at generation time, but the module re-checks at consumption
time because the schema governs what the reviewer wrote, not what the thread
says by the time the fix round reads it.

## Labels

`needs-fix` means a machine (the driver's fix phase) owns the PR next;
`ready-for-human` means the operator does. Both can be present at once on a mixed PR — a
human-judgment finding and an agent-fixable one on the same PR get both
labels, and the PR stays in draft until both are cleared. See
[`docs/agents/triage-labels.md`](triage-labels.md) for the canonical label set
and how `ready-for-human`'s meaning broadens on PRs.

## Checks, verification, and merge conventions

`pr-ci.yml` is the source of truth for what "CI" means; the driver polls
`gh pr checks` rather than re-deriving the command list. `pr-ci.yml`
path-filters its jobs, so `skipped`/`neutral` count as green — only an actual
failure or a still-pending check blocks a merge. See
[`CONTRIBUTING.md`](../../CONTRIBUTING.md) for what counts as a clean PR and
the merge conventions the automation follows (squash-merge on a clean pass).

## Provider swap and usage limits

Both subscriptions have a usage ceiling (Codex's reads `You've hit your usage
limit ... try again at <date>`), and the cycle would otherwise stall until that
window resets.
`.github/scripts/run-agent.sh` wraps every agent invocation. It takes the engine
to try FIRST and, only if that engine's own output matches a recognized
usage-limit signature, retries the same prompt on the other engine at the
equivalent tier. Any other failure — a real bug, a timeout, a
schema-validation failure — is left alone and still fails with the engine's
own exit status, so a genuine bug keeps routing to `ready-for-human` instead of
being silently retried on a different model.

The direction depends on the phase: the review, fix and ci-fix phases try Codex
first, the implement phase tries Claude first with the ticket's own annotated
model. Three modes — `review`, `fix`, `implement`
— differ only in how each CLI is invoked and whether the output is
schema-validated.

Two invariants, tested in `parse-limit-reset.test.mjs` and `run-agent.test.sh`
(a harness with both CLIs stubbed):

1. **Detection reads the agent's output, never its exit status.** `claude -p` can
   print its limit message and still exit 0, and both CLIs exit non-zero for a
   dozen reasons that deserve a human. Three things keep that from throwing away
   work the agent actually did, because this repo's own tickets discuss request
   budgets and quotas constantly (#94's replay detection, #6's device grants):
   the signature is phrases an engine emits about *itself* (`"rate limit
   exceeded"`, not the substring `"rate limit"`); only the transcript's tail is
   scanned, and only its last 5 lines when the run otherwise looks successful;
   and in `review` mode a payload that passes `review-findings.schema.json` is
   never re-read at all, because a schema-valid findings document IS a review
   even when one of its findings is about rate limiting. The signature list
   is not stable across CLI releases: ticket #87 hit `claude -p`'s session-cap
   wording (`"You've hit your session limit · resets 9:30pm
   (America/New_York)"`), which matched none of the existing phrases and
   reached a hand-back instead of a swap. `parse-limit-reset.mjs` also parses
   that wall-clock-plus-timezone reset form now, alongside the epoch, ISO, and
   relative-duration ones. Treat a hand-back for an unrecognized "exited
   non-zero" reason as a prompt to check the raw transcript for CLI wording
   the signature list hasn't seen yet, not only as a real failure.
2. **A usage limit never reaches a hand-back.** That is what burned tickets
   before the phase loop: a rate-limited `claude -p` exits non-zero, and the old
   driver read that as "the agent wants a human", stripped `ready-for-agent` and
   commented on the issue. When both engines report a limit -- or when the second
   engine is not installed at all, where exiting 127 would burn the ticket just
   as effectively -- `run-agent.sh` exits `EX_TEMPFAIL` (75) — a status distinct from every real failure —
   and leaves the engine's message in `agent-limit.txt`. The operator started
   `ticket-afk.sh` by hand, so there is no supervisor to relaunch it: the driver
   waits in process, parsing a reset time out of the CLI's own message when one
   is present (`parse-limit-reset.mjs`, floored at 60s and capped at 6h) and
   otherwise retrying every 10 minutes, logging each attempt so a `tail -f`
   shows waiting rather than hanging. Phase derivation is what makes that safe:
   after the wait the ticket re-enters at whatever phase it reached.
   `ticket-afk.test.sh` drives the whole thing with both CLIs reporting a limit
   and asserts the issue keeps `ready-for-agent` with no comment on it.

This is deliberately a runner-side execution concern, not a PR-state decision:
`review-findings.schema.json`, the finding-marker format, and `pr-review.md` are
untouched by it, and `decideReview` is unaffected. The three Codex model names a
marker can carry (`gpt-6-luna|terra|sol`) are treated purely as tier
tokens end-to-end; `run-agent.sh` owns a static tier→model lookup and only
resolves a Claude model at the moment a fallback actually fires:

| Codex model | Claude model | Tier | Ticket annotation |
| --- | --- | --- | --- |
| `gpt-6-luna` | `claude-haiku-4-5` | cheap | Haiku |
| `gpt-5.6-terra` | `claude-sonnet-5-5` | standard | Sonnet |
| `gpt-6-sol` | `claude-opus-5-5` | deep | Opus |

The lookup is bidirectional, and a ticket's bare `**Sonnet 5.5, high effort.**`
annotation resolves through the same tier to the same pinned model.

Pinned versions, not aliases, for the same reason `ticket-afk.sh` pins its
review model: a model default changing elsewhere must never change how a PR is
judged.

Since Claude's CLI has no confirmed direct equivalent to Codex's
`--output-schema` enforcement, a Claude-produced review is passed through
`.github/scripts/validate-review-findings.mjs` — a small structural check
(not a general JSON Schema validator) that reads `review-findings.schema.json`'s
own required-field lists before treating the result as a clean pass. A
malformed Claude response fails the review step the same way a
Codex schema-validation failure already does.

Whichever engine actually ran is recorded to `agent-provider.txt` in
`RUNNER_TEMP` and named in the review round's own `reviewed` comment.
`RUNNER_TEMP` defaults to `/tmp`; `ticket-afk.sh` points it at a per-ticket
directory under `.scratch/afk-logs/`, so findings, transcripts and the
provider/limit files belong to one ticket. `run-agent.sh` prints plain stderr
lines, which is what a `tail -f` of the ticket log shows.

## Not automated

Branch protection on `main` (required status checks, no required approvals —
approvals would block self-merge, since every PR here shares one author) is
recommended to the operator and applied by hand, never by an agent. This
doc's "PRs as a request surface" question is a separate flag, owned by
[`docs/agents/issue-tracker.md`](issue-tracker.md); this workflow doesn't
change it.
