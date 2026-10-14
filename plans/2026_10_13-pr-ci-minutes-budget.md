# Plan: keep GitHub Actions under 2,000 billed minutes a month

## Problem

The repository is private, so every GitHub-hosted job is billed, rounded up to
the whole minute per job. October 1–13 used **2,136 billed minutes** (PR CI
2,073, the Pages publisher 63). At that pace a month would cost about 4,900.

Measured from the Actions jobs API (each job's `completed_at - started_at`,
ceil to minutes; the self-hosted runner is free):

| PR CI job, Oct 1–13 | Billed | Median job | Notes |
|---|---|---|---|
| `go` | 1,059 | 337 s | e2e step 235 s median, unit tests 44 s |
| `web` | 387 | 285 s | Playwright 340 s median (116 tests, 4 projects, 2 workers) |
| `changes` | 222 | 7 s | one billed minute on every push |
| `runelite-plugin` | 201 | 100 s | Gradle cache never restores (see below) |
| `go-race` | 184 | 216 s | runs the same unit tests a second time, under `-race` |
| `scripts` | 20 | 17 s | |

**Where the minutes go.** Of PR CI's 2,073 minutes, 44% went to green runs on
heads that a review-fix push replaced right away, 8% to cancelled runs and 11%
to failed runs that led to a fix. Only 37% went to the final run of each PR.
The cause is `ticket-afk.sh`: it opens the PR (CI starts), reviews, and pushes
a fix (CI starts again), all before it reads CI. `derive-phase.mjs` deliberately
reviews first ("reviewing while CI runs is free"). On a private repo, that
overlap is not free. There were 2.55 runs per PR, and recent full-stack tickets
(#262, #266, #276) cost 60–136 minutes each.

**Per-run waste found while profiling:**

- **Unit tests run twice.** `go` runs them plain, and `go-race` runs them
  again under `-race`. The race run is a strict superset. No test has a `race`
  build tag.
- **The e2e critical path is one serial test.**
  `TestProductionBrowserJourneysUseQAHTTPSDeployment` takes 100 s of the
  package's 138 s locally. Its three specs (access 45 s, home 29 s, account
  21 s) run one after another, even though each already gets its own QA
  deployment, journal and mail budget. The other 264 e2e tests finish in
  parallel in about 32 s.
- **Real-time rotation waits.** Home rotation is a 7 s CSS animation
  (`onAnimationEnd={advance}` in `OpportunityShowcase.tsx`). The rotation and
  reduced-motion tests wait for it in real time: 69 of the browser suite's 305
  test-seconds (4 projects × ~17 s), plus 16 s on e2e's serial chain.
- **Cold caches on every first run.** Nothing builds on `main` except
  `pages.yml`, whose Go cache key (`go.sum` only) doesn't match the `go` job's
  key (`go.sum` + `e2e/go.sum`). `setup-gradle` writes caches only from the
  default branch, so Gradle never has a cache: the log says "Gradle User Home
  cache not found" every time. PR-scoped caches can't be shared across PRs,
  and about 50 of them (~190 MB each) fill the repo's 10 GB cache. A cold
  `-race` compile takes 44 s locally at `-p=2`, about a third of the race step.
- **Plugin tests run in one JVM fork.** That's 58 suite-seconds locally and
  about 97 s on CI. The tests bind port 0 and use temp folders, so separate
  forks don't share state.

Things that were checked and are **not** problems: Vite's `usePolling` (no
measurable difference), the Playwright browser download (~10 s; apt system deps
are 33 s of the 54 s install), and the Go test profile. The Go time is spread
over SQLite-heavy packages (`internal/journal` 42 s, `internal/tradelog/web`
31 s). The one outlier is `TestFetchItemStageUnknownItemIgnoresUnrelatedPriceFailure`
at 9 s.

## Projection

Volume from Sep 15 to Oct 13 was 121 PRs, about **125 a month** on average,
with a peak pace near 200 a month (Oct 3–11). Of those PRs, 92 were
`ticket/*`.

| | Today | After this plan |
|---|---|---|
| CI runs per ticket PR | 2.55 | ~1.15 (final run plus an occasional ci-fix) |
| Go + web run | 21 billed | ~15 (`go` ~7, `web` ~7, `changes` 1) |
| Go + Plugin run | 14 billed | ~10 |
| Recent full-stack ticket PR | ~50 | ~15 |
| Month at 125 PRs | ~3,000+ | **~1,250–1,950** including Pages (~150) and cache warming (~30) |
| Month at 200 PRs | ~4,900 | ~1,850–3,050 |

The plan keeps the **average** month under 2,000 with full coverage. It
**does not guarantee** that at the early-October peak (D7).

## Decisions

**D1. CI runs only on PRs that are ready for review.** Drafts are the review
and fix loop. The `changes` job is skipped while a PR is a draft, so a draft
push costs 0 minutes. `ready_for_review` starts the run. `ticket-afk.sh` opens
PRs as drafts and marks them ready once a review comes back clean. Draft is
already this automation's "not ready" interlock (`pr-automation.mjs` holds
findings in draft and un-drafts to merge), so this extends that meaning.
Coverage is unchanged: every merged head still gets the full run.
*Cost:* a ticket waits one CI run (~8 min) after its last review, instead of
overlapping with it. *Rejected:* `[skip ci]` and label gating have the same
same-commit problem as D2 with worse ergonomics. Workflow-level path filters
and split workflows would break the automation, which reads only the "PR CI"
workflow and treats zero checks as pending.

**D2. The automation reads CI from the latest "PR CI" workflow *run* for the
head commit, not from `gh pr checks`.** When a draft becomes ready on the same
commit, the draft run's skipped check runs are still on that commit. `gh pr
checks` keeps the most recently *started* check of each name, so for a few
seconds it reports those old skipped checks, and skipped counts as passing.
Even without drafts there is already a window of about a second: dependent jobs'
check runs are created only after `changes` finishes, so a poll in that window
sees `changes` alone and reads green (job `created_at` vs `changes`
`completed_at` in run 38394598557). A workflow run's `status` is `completed`
only when every job is done. A run whose `changes` job was skipped is a draft
run and carries no CI verdict. *Rejected:* an aggregator job would give the
same signal but costs one billed minute per run.

**D3. One Go job. Unit tests run once: under `-race` when Go sources change,
plain otherwise.** `go vet ./...` at the root covers only `cmd/` and
`internal/`, because `e2e` is its own module. So vet runs only when those
sources change. Plain unit tests stay for web, Plugin and e2e-only PRs because
internal tests read `web/index.html`
(`internal/tradelog/web/policy_test.go:740`), the Plugin contract fixtures
(`plugin_contract_test.go:26`) and `e2e/testdata/plugin`
(`flipcopilot/fixtures_test.go:17`).

**D4. A cache-warming workflow on `main`.** It runs only when dependencies
change (about 5 times a month, ~4 min each) and on manual dispatch. It seeds the
Go module and build cache (race and plain test binaries, vet, `flip`, the e2e
module, `tools/qa`), the npm cache and the Gradle home, all under the same keys
PR jobs look up. PRs then restore from `main` and stop writing their own copies.

**D5. Rotation tests drive the animation instead of waiting for it.** The tests
assert that the slide clock's computed duration is 7,000 ms and that it is
running, then call `finish()` and assert that the slide advances. For reduced
motion, they install Playwright's clock and `runFor(8_000)`. That still catches
a timer-based rotation, and the existing assertion of no running animations
still covers the CSS path.

**D6. Parallel production browser specs. Plugin tests in two forks on CI.**
Both rely on isolation that already exists. Measure each before keeping it.

**D7. Peak months are an accepted risk.** The plan targets the average month.
A budget guard in `ticket-afk.sh` (pause new tickets near the limit) and the
self-hosted runner were both considered and declined. Re-measure after a week
(Integration step 8) and revisit if the average itself trends over 2,000.

**Not pursued:** dropping the Firefox, WebKit or mobile-WebKit projects or the
e2e browser journeys (they are coverage); serving Playwright from
`vite preview` (dev-only middleware sets `Referrer-Policy`, and the gain is
unmeasured); caching Playwright browsers; larger runners (always billed); and
`pages.yml` frequency (~150 a month, a product decision).

## Team

Four implementers work in parallel, each in its own git worktree branched from
`feature/ci-minutes-budget`. Their files don't overlap, so merging is
mechanical. The lead (the main session) integrates and does the single CI run.
Every agent follows `CLAUDE.md`:
comments explain why, no tautological tests, and no review trail in comments
or docs.

Because the agents start with no context, each brief below is self-contained.
Agents must **not push or open PRs**. CI minutes are the scarce resource, and
the lead runs CI exactly once.

### Agent A: CI workflows

**Owns:** `.github/workflows/pr-ci.yml`, a new `.github/workflows/warm-ci-caches.yml`,
the CI notes in `docs/architecture.md` and `CONTRIBUTING.md` (if they describe
CI), and `.github/pull_request_template.md` only if it mentions CI.

1. **Draft gating (D1).** Add `on.pull_request.types: [opened, synchronize,
   reopened, ready_for_review]`. On `changes`, add
   `if: github.event.pull_request.draft != true`, so `workflow_dispatch` still
   runs. Every other job already `needs: changes`, so it skips too. Add a short
   comment explaining why.
2. **Merge `go-race` into `go` (D3).** Rename the `go_race` filter output to
   `go_src` and keep its paths. In `go`:
   - `go vet ./...` runs only when `go_src` is true.
   - When `go_src` is true, run the race step exactly as it is today
     (`shell: bash`, `-race -gcflags=all=-d=checkptr=0 -json -timeout 5m ...
     | tee race.json`, keep the checkptr comment), followed by the
     `race-results` upload with `if: always()`.
   - When `go_src` is false, run plain `go test ./internal/... ./cmd/...`.
     Comment that internal tests read files under `web/`, `runelite-plugin/`
     and `e2e/testdata`.
   - Run unit tests before e2e. Set `timeout-minutes: 25` on `go`. Delete the
     `go-race` job.
3. **Drop `build-root-directory`** from both `setup-gradle` steps. v4 ignores
   it and logs a warning on every run.
4. **`warm-ci-caches.yml` (D4).** Triggers: `push` to `main` with `paths:`
   `go.mod`, `go.sum`, `e2e/go.mod`, `e2e/go.sum`, `web/package-lock.json`,
   `runelite-plugin/build.gradle`, `runelite-plugin/settings.gradle`,
   `runelite-plugin/gradle/wrapper/**`, and the workflow itself; plus
   `workflow_dispatch`. No schedule: `setup-go` never overwrites an existing
   key, so a scheduled run would compile and save nothing. Use one job so it
   bills once:
   - `setup-go` with **the same** `go-version-file` and `cache-dependency-path`
     (`go.sum` and `e2e/go.sum`) as the PR `go` job, so the keys match.
   - Steps: `go vet ./...`, `go build -o bin/flip ./cmd/flip`,
     `go test -race -gcflags=all=-d=checkptr=0 -run '^$' ./internal/... ./cmd/...`,
     `go test -run '^$' ./internal/... ./cmd/...`, then in `e2e/`
     `go test -run '^$' ./...` and `go build -o /dev/null ./tools/qa`.
   - `setup-node` with `cache: npm` and `npm ci` in `web/`.
   - `setup-java` 11, `setup-gradle` (default branch: writes), and
     `./gradlew testClasses` in `runelite-plugin/`.
   - Add a comment explaining that PR jobs restore these because PR caches can
     read the base branch's.
5. **Docs.** One or two sentences where CI is described: drafts don't run CI,
   and marking a PR ready starts it.

**Verify:** parse both files with `actionlint` if it's installed (otherwise
with a YAML parser), and check that every `needs.changes.outputs.*` reference
names an existing output. Report the final job list.

### Agent B: automation draft gating

**Owns:** `ticket-afk.sh`, `ticket-afk.test.sh`,
`.github/scripts/gh-pr-state.mjs`, `derive-phase.mjs`, and `pr-automation.mjs`
only if needed, plus their `*.test.mjs` files. Read the module headers first:
the scripts gather impurely and the decision modules stay pure.

1. **Open PRs as drafts.** Pass `--draft` to `gh pr create` in `run_open_pr`,
   and update the PR body sentence about gating.
2. **Gather CI from the run (D2).** In `gatherState`, read the PR's
   `headRefOid`. Then:
   - `gh run list --workflow "PR CI" --commit <sha> --json databaseId,status,conclusion,createdAt,event --limit 20`
     and take the newest by `createdAt`.
   - `gh run view <id> --json jobs` for that run's jobs.
   - Expose `checks` as that run's jobs (`name`, `conclusion`, with `null`
     while the run isn't `completed`) **plus** a pending entry while the run is
     not `completed`. That keeps `ciStatus` and `checksStatus` unchanged and
     closes the "only `changes` is visible" window.
   - Mark a run whose `changes` job is `skipped` as a draft run, and give it
     one pending entry, never an empty `checks`: `checksStatus` reads `[]` as
     green.
   - Keep the actionable error for a token that can't read Actions or checks.
3. **`derive-phase.mjs`.** Add a `READY` phase: the PR is a draft, its head
   has been reviewed, and there are no fixes. It goes after the fixes branch and
   before CI is consulted. A non-draft PR whose newest run is a draft run, or
   that has no run yet, is `WAIT_CI`. Update the comment claiming `changes` is
   unconditional. `MERGE` must still require a completed non-draft run.
4. **`ticket-afk.sh`.**
   - Add a `run_ready` phase (`gh_retry pr ready "$pr"`).
   - Rewrite `run_wait_ci` to poll the same gathered state and status rule as
     `derive-phase.mjs`, through a small exported entry point. Its current
     bucket check would read a skipped draft run as conclusive and spin until
     `PHASE_CAP`.
   - Wire `ready)` into the phase dispatch.
5. **Tests that exercise logic.** Pure tests in `derive-phase.test.mjs`:
   - draft, reviewed and clean → `READY`
   - draft with findings → `FIX`
   - non-draft whose newest run is a draft run → `WAIT_CI`
   - run in progress where only `changes` has succeeded → `WAIT_CI`
   - completed green run, no findings → `MERGE`
   - completed failed run → `CI_FIX`

   Pure run-selection tests in `gh-pr-state.test.mjs`: newest by `createdAt`,
   draft-run detection, and a re-run attempt.

   In `ticket-afk.test.sh`, stub `gh run list`, `gh run view`, `gh pr ready`
   and `gh pr create --draft`. The forced-limit rehearsal must still prove that
   a usage limit never reaches `hand_back`.
6. **Back-compat.** A PR that is already open and not a draft must flow exactly
   as before. Add a test for it.

**Verify:** `node --test '.github/scripts/*.test.mjs'`,
`bash .github/scripts/run-agent.test.sh`, `bash ticket-afk.test.sh`. The
riskiest failure is merging without CI, so report each test that guards
against it by name.

### Agent C: browser test speed

**Owns:** `web/tests/home.critical.pw.ts`, `web/tests/home.production.pw.ts`,
shared helpers in `web/tests/` if needed, and
`e2e/cli_web_production_browser_test.go`.

1. **Rotation (D5).** In both specs:
   - Replace "wait up to 9 s for the name to change" with: the slide clock's
     `getAnimations()[0].effect.getComputedTiming().duration` is 7000, its
     `playState` is `running`, then `finish()` it, and assert the name changes
     (and focus stays on the item picker where the test checks it).
   - In the reduced-motion tests, replace `waitForTimeout(8000)` with
     `page.clock.install()` before `goto` and `page.clock.runFor(8_000)` before
     the "unchanged" assertion.
   - Confirm that `finish()` dispatches `animationend` in chromium, firefox,
     webkit and mobile-webkit. If an engine doesn't, set `currentTime` just
     short of the end and wait for the event instead. Never fall back to a
     multi-second real wait.
2. **Parallel production specs (D6).** Make each `t.Run` subtest in
   `TestProductionBrowserJourneysUseQAHTTPSDeployment` call `t.Parallel()`.
   Each subtest already starts its own QA deployment. Check how this interacts
   with the parent test and with `go test -parallel 4`. Keep the doc comment
   accurate.

**Verify:**
- From `web/`: `CI=1 npx playwright test` three times, all green.
- From the repo root: build `bin/flip` and `web` per `e2e/README.md`, then run
  `cd e2e && FLIP_BIN=$PWD/../bin/flip go test -parallel 4 -count=1 ./...`
  three times, all green.
- Report the browser suite's test-seconds before and after (baseline 305) and
  the e2e package wall time (baseline 138 s locally). Chromium needs the
  sandbox disabled on macOS.

### Agent D: JVM and Go test time

**Owns:** `runelite-plugin/build.gradle`, and the test file for
`TestFetchItemStageUnknownItemIgnoresUnrelatedPriceFailure` in `cmd/flip`.

1. **Plugin forks (D6).** Measure `./gradlew test --rerun-tasks` with
   `maxParallelForks` 1 and 2. CI has 2 vCPUs, so the setting must resolve to
   2 there. Keep it only if it's at least 25% faster and green three runs in a
   row.
2. **The 9 s Go test.** Find the real wait (timeout or backoff). If an existing
   seam lets the test shorten it, use it. Don't add production surface just to
   do so; if no seam exists, leave the test alone and say why.

**Verify:** `./gradlew build`, then `go test -race ./cmd/flip/...` with
before and after timings.

## Integration (lead)

1. Create `feature/ci-minutes-budget` from `main`. Launch A–D in parallel with
   `isolation: "worktree"`, then merge their branches. They own disjoint files.
2. Run the full local suite once:
   - `go vet ./...` and `go test ./internal/...`
   - e2e per `e2e/README.md`
   - `cd web && npm run check && npm run test:browser`
   - `node --test '.github/scripts/*.test.mjs'`, `bash ticket-afk.test.sh`
   - `cd runelite-plugin && ./gradlew build`
3. Run `/code-review` against `main`.
4. Commit, open the PR **as a draft**, and push once. The PR's own workflow
   applies, so the draft run should skip every job and bill 0 minutes; confirm
   that. Then mark it ready, which gives exactly one full run.
5. Check that run:
   - There is no `go-race` job, and `race-results` uploaded.
   - Billed minutes per job are near the targets: `go` ≤ 7, `web` ≤ 7,
     `runelite-plugin` ≤ 2.
   - Note how much the e2e step and the browser tests shrank.
6. After merge, `warm-ci-caches` runs because its own path changed. In the next
   PR's log, confirm that `setup-go` reports a cache hit restored from `main`
   and that `setup-gradle` restores a Gradle home.
7. Rehearse the automation with `./ticket-afk.sh 1 --no-merge` on one real
   ticket. Expect: the draft opens, review → fix runs with 0 CI minutes, then
   ready, one CI run, and it stops as mergeable.
8. A week later, re-measure billed minutes per PR against the projection.

**This plan's own cost in October:** about 40 minutes (one full run plus the
rehearsal). About 1,000 minutes remain for Oct 13–31. Until this merges, every
ticket costs today's ~25–50 minutes.
