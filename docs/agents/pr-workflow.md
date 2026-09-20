# PR workflow: automated review, fix, and merge

Opened PRs are reviewed, fixed, and merged by two decoupled GitHub Actions
workflows running Codex non-interactively on a self-hosted runner (falling
back to Claude when Codex's subscription usage limit is hit - see "Codex/
Claude fallback" below), not by an agent working the PR by hand. The entire
label/draft/merge decision is a pure function,
`.github/scripts/pr-automation.mjs` (`decideReview`, `selectNextFix`), tested
by `.github/scripts/pr-automation.test.mjs`. Read that module before changing
PR-automation behavior; nothing about labels, draft status, CI conclusions,
forks, or the attempt cap should branch anywhere else.

**Status**: the decision module and its tests are landed and run in
`pr-ci.yml`'s `scripts` job. `.github/workflows/pr-reviewer.yml` and
`pr-fixer.yml`, the JSON output schema
(`.github/scripts/review-findings.schema.json`), and the Codex prompts
(`.github/prompts/pr-review.md`, `.github/prompts/pr-fix.md`) are landed with
merge authority disabled — `pr-reviewer.yml` comments "would merge here"
instead of calling `gh pr merge` (`PR_AUTOMATION_MERGE_ENABLED: "false"`),
per rollout step 3. The `needs-fix` label, the runner, and
`PR_AUTOMATION_TOKEN` are still outstanding (rollout step 0), and the three
dry runs plus enabling merge authority are rollout step 4 — none of that has
executed against a real PR yet, so treat the workflow layer as unverified
until those runs happen. The Codex/Claude fallback (below) rides on top of
this same unverified rollout and does not change the merge-authority gating.

## State diagram

```
PR opened / ready_for_review
        |
        v
   pr-reviewer  --(CI pending)--> noop, wait
        |
        |--(fork | can't push | attempt cap | review failed)--> ready-for-human, draft
        |
        |--(CI red | human-judgment findings)--> ready-for-human [+ needs-fix], draft
        |
        |--(agent-fixable findings only)--> needs-fix, draft
        |
        `--(CI green, no findings)--> merge (undraft first if needed)

PR labeled needs-fix
        |
        v
    pr-fixer  --(fixed one finding, more remain)--> re-dispatch itself
        |
        |--(fixed one finding, nothing left)--> drop needs-fix, mark ready --> pr-reviewer re-fires
        |
        `--(fix didn't land: push rejected, verification failed, ...)--> ready-for-human, draft
```

Draft status is the interlock: GitHub refuses to merge a draft PR, so a PR
mid-fix or awaiting judgment cannot merge regardless of what a comment or the
diff claims.

## The two workflows

- **`pr-reviewer.yml`**: triggers on `pull_request: [opened, ready_for_review]`
  and `workflow_dispatch` (manual re-run / dry run). Waits on PR CI, runs
  Codex against the diff, posts each finding as its own review comment with an
  invisible marker, then calls `decideReview` and executes the result: merge,
  label, or noop. Re-reads PR state immediately before merging, so a stale
  pass or duplicate event can't merge a PR that has since changed. Runs on a
  pinned model (`gpt-5.6-sol`, `model_reasoning_effort=high`) so a model
  default changing elsewhere never changes how a PR is judged.
- **`pr-fixer.yml`**: triggers on `pull_request: [labeled]` gated to
  `needs-fix`, plus `workflow_dispatch` (how it re-enqueues itself for a
  multi-finding PR — always a fresh run, never an internal loop). Calls
  `selectNextFix`, fixes exactly that one finding on the model/effort the
  marker names, runs the full local verification suite (build, vet, unit
  tests, e2e) and refuses to push a fix it can't get green, replies, resolves
  the thread, then hands back to `decideReview`'s effective logic to decide
  whether to re-dispatch itself or mark the PR ready for review.

Each workflow splits into a `wait-for-ci` job on `ubuntu-latest` and a Codex
job on the self-hosted runner (`needs: wait-for-ci`), so a long CI wait never
occupies the runner's single slot. Fork PRs are kept off the runner, but the
two workflows do it differently: `pr-reviewer.yml`'s `review` job carries
`if: needs.wait-for-ci.outputs.is-fork == 'false'`, a job-level condition
computed from `gh pr view --json isCrossRepository` in `wait-for-ci`.
`pr-fixer.yml` has no equivalent job-level fork condition; its `fix` job runs
whenever `select` reports `has-fix == 'true'`, and `has-fix` can only become
true if `selectNextFix` returned a result — `selectNextFix`/`decideReview`
never let that happen for a fork PR (`routeToHuman` only ever adds
`ready-for-human`), so the exclusion lives in the decision module rather than
the workflow YAML for that path. Every job carries `timeout-minutes`, turning
an offline runner into a red job rather than GitHub's 24-hour silent queue.

## One finding per run

The fixer fixes exactly one agent-fixable finding per invocation and merely
mentions anything else it notices. A failed run therefore has a small,
attributable blast radius, and re-enqueueing (a fresh `workflow_dispatch`, not
a loop inside the job) keeps that invariant from being quietly violated by a
multi-finding PR. The fixer never merges, never touches human-judgment
findings, and never clears `ready-for-human` — those stay `pr-reviewer`'s job,
keeping the two workflows genuinely decoupled.

## Finding markers

Each review finding ends with exactly one invisible HTML-comment marker (the
`pr-automation:` prefix avoids collision with other bots' markers):

```
<!-- pr-automation: agent-fixable model=gpt-5.6-luna effort=medium -->
<!-- pr-automation: needs-human -->
```

Query outstanding findings via the GraphQL `reviewThreads` query (thread
resolution needs the thread's node id, not the REST comment id — there is no
`gh` shortcut for `resolveReviewThread`). An unresolved thread with the
`agent-fixable` marker is fixable; anything else — `needs-human`, an
unrecognized marker, a missing one — is fail-safe treated as needing a human.
`selectNextFix` picks the oldest unresolved agent-fixable thread and ignores
the rest.

A finding with no file/line, or one whose file/line falls outside the PR's
diff, can't be posted as a review comment at all — `post-review-findings.mjs`
falls back to a plain top-level PR comment carrying the same marker. Those
never show up in `reviewThreads`, so `gh-pr-state.mjs`'s `parseGeneralFindings`
scans the same top-level comments `gatherState` already fetches for the
attempts marker and turns each markered one into a synthetic thread (id
`comment:<graphql-id>`, always unresolved). `decideReview` and `selectNextFix`
see it exactly like a review-thread finding. It has no thread to resolve, so
the fixer marks it handled by rewriting its own marker to a spent form
(`<!-- pr-automation: fixed -->`) instead of calling `resolveReviewThread`.

The fixer answers a finding by replying *inside that finding's review
thread* (GraphQL `addPullRequestReviewThreadReply`), not with a top-level PR
comment — "Fixed using `<model>`" only means something next to the finding it
answers. The reply names the concrete change: the agent's required `NOTE:`
line, plus the list of files the fix touched.

An attempt count rides in a marker on that reply
(`<!-- pr-automation: fixer-attempts:N -->`), bumped each fixer run. It is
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
| `cheap` | `gpt-5.6-luna` | Mechanical, single-site fixes: gofmt, a lint nit, a typo, a rename, one more table-test case. |
| `standard` | `gpt-5.6-terra` | Default. Ordinary changes spanning a few files: a missing error path, a new test, a small refactor. |
| `deep` | `gpt-5.6-sol` | Domain reasoning or cross-package invariants: scoring, filtering, allocation, replay, concurrency, the `market.db`/`journal.db` boundary. |

Effort is `low | medium | high | xhigh`, defaulting to `high`; `max` and
`ultra` are excluded. The assigned tier appears in the reviewer's summary
comment and the tier actually used appears in the fixer's reply, so routing is
auditable without reading the HTML markers directly. A re-raised finding whose
prior fix attempt is visible in the thread gets escalated to a higher tier
than the one that already failed — that's the review prompt's job, not the
decision module's; there is no separate escalation state.

The model name in a marker is untrusted input (a comment anyone with write
access can edit) that reaches `codex exec -m` as a command argument.
`pr-automation.mjs`'s `MODEL_TIERS` allowlist is the single point that
constrains it: an absent, unrecognized, or malformed model or effort falls
back to `standard` at `high` silently, never the raw value and never an
error. The review's own output schema also restricts `fixModel`/`fixEffort`
to the same enums at generation time, but the module re-checks at consumption
time because the schema governs what the reviewer wrote, not what the thread
says by the time the fixer reads it.

## Labels

`needs-fix` means a machine (the fixer) owns the PR next; `ready-for-human`
means the operator does. Both can be present at once on a mixed PR — a
human-judgment finding and an agent-fixable one on the same PR get both
labels, and the PR stays in draft until both are cleared. See
[`docs/agents/triage-labels.md`](triage-labels.md) for the canonical label set
and how `ready-for-human`'s meaning broadens on PRs.

## Checks, verification, and merge conventions

`pr-ci.yml` is the source of truth for what "CI" means; the workflows poll
`gh pr checks` rather than re-deriving the command list. `pr-ci.yml`
path-filters its jobs, so `skipped`/`neutral` count as green — only an actual
failure or a still-pending check blocks a merge. See
[`CONTRIBUTING.md`](../../CONTRIBUTING.md) for what counts as a clean PR and
the merge conventions the automation follows (squash-merge on a clean pass).

## The runner and concurrent PRs

Codex runs on a self-hosted runner on the operator's Mac (`self-hosted,
macOS, ARM64, codex`), using the operator's interactive Codex subscription
auth (`~/.codex/auth.json`) rather than a metered API key — `CODEX_HOME` is
set explicitly since launchd gives services a reduced environment. That auth
is shared with the operator's interactive sessions; if Codex misbehaves in
one place, check for activity in the other. Every Codex job in both workflows
competes for that single runner slot, so with several PRs in flight the
reviewer and fixer passes queue rather than run in parallel — expect a queue
depth, not a stall, when multiple PRs are mid-cycle. If the Mac is asleep,
jobs queue in GitHub rather than running; a PR opened during that window
needs a manual `workflow_dispatch` once the runner is back.

## Codex/Claude fallback

Codex's subscription has a usage ceiling (`verify-agent-runner.yml`'s first
real run hit it directly: `You've hit your usage limit ... try again at
<date>`), and the review-fix cycle would otherwise stall until that window
resets. `.github/scripts/run-agent.sh` wraps every Codex invocation in both
workflows: it runs `codex exec` exactly as before, and only if Codex's own
output matches a recognized usage-limit signature (`"usage limit"`,
`"purchase more credits"`, `"upgrade to (pro|plan)"`, case-insensitively)
does it retry the same prompt with `claude -p`. Any other Codex failure — a
real bug, a timeout, a schema-validation failure — is left alone and still
fails the step exactly as it did before this fallback existed, so a genuine
bug keeps routing to `ready-for-human` instead of being silently retried on
a different model.

This is deliberately a runner-side execution concern, not a PR-state
decision: `pr-automation.mjs`, `review-findings.schema.json`, the marker
format, and the prompts are all untouched. The three Codex model names a
marker can carry (`gpt-5.6-luna|terra|sol`) are treated purely as tier
tokens end-to-end; `run-agent.sh` owns a static tier→model lookup and only
resolves a Claude model at the moment a fallback actually fires:

| Codex model | Claude model | Tier |
| --- | --- | --- |
| `gpt-5.6-luna` | `claude-haiku-4-5` | cheap |
| `gpt-5.6-terra` | `claude-sonnet-5` | standard |
| `gpt-5.6-sol` | `claude-opus-5` | deep |

Pinned versions, not aliases, for the same reason the Codex model is pinned
in `pr-reviewer.yml`: a model default changing elsewhere must never change
how a PR is judged.

Auth is a `CLAUDE_CODE_OAUTH_TOKEN` GitHub secret (generated once via
`claude setup-token` off a Claude Pro/Max seat) rather than a metered API
key — subscription-based, like Codex's `~/.codex/auth.json`, so "Claude also
ran out" is the same kind of event as today's Codex error rather than a
runaway bill.

Since Claude's CLI has no confirmed direct equivalent to Codex's
`--output-schema` enforcement, a Claude-produced review is passed through
`.github/scripts/validate-review-findings.mjs` — a small structural check
(not a general JSON Schema validator) that reads `review-findings.schema.json`'s
own required-field lists before treating the result as a clean pass. A
malformed Claude response fails the review step the same way a
Codex schema-validation failure already does.

Whichever engine actually ran is recorded to `agent-provider.txt` in
`RUNNER_TEMP` and surfaced for auditability: an `::notice::` in both
workflows' logs, and — in the fixer — appended to the commit message (e.g.
`pr-automation fix: gpt-5.6-terra (claude fallback: claude-sonnet-5)`).

`verify-agent-runner.yml` (renamed from `verify-codex-runner.yml`) matrixes
over both providers' models directly (not through `run-agent.sh`, since its
job is testing each provider's raw CLI path, not the fallback logic), so an
operator can tell "Codex is out, but the Claude fallback is ready" apart from
"both providers are broken" with one manual run.

## Not automated

Branch protection on `main` (required status checks, no required approvals —
approvals would block self-merge, since every PR here shares one author) is
recommended to the operator and applied by hand, never by an agent. This
doc's "PRs as a request surface" question is a separate flag, owned by
[`docs/agents/issue-tracker.md`](issue-tracker.md); this workflow doesn't
change it.
