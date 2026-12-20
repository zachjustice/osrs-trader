import assert from "node:assert/strict";
import test from "node:test";

import { job, run } from "./ci-run.fixtures.mjs";
import { PHASES, ciVerdict, derivePhase } from "./derive-phase.mjs";
import { ciFromRun } from "./gh-pr-state.mjs";
import { ATTEMPT_CAP } from "./pr-automation.mjs";

const HEAD = "abc123def456";

// Runs are mapped through gh-pr-state.mjs's own ciFromRun, so these tests
// decide from exactly what the driver would gather.
const greenRun = run();
const redRun = run({ conclusion: "failure", jobs: [job("changes", "success"), job("go", "failure")] });
const draftRun = run({
  databaseId: 6,
  jobs: [job("changes", "skipped"), job("go", "skipped"), job("web", "skipped")],
});
// The moment after `changes` finishes and before its dependents have check runs.
const startingRun = run({ status: "in_progress", conclusion: "", jobs: [job("changes", "success")] });

// A ticket three phases in: branch pushed, PR open and ready at this head, its
// CI run green, the head reviewed, nothing outstanding. Each test perturbs one
// observation.
function observed(overrides = {}) {
  const { state, pr, ...rest } = overrides;
  return {
    hasBranch: true,
    hasWorktree: true,
    hasCommits: true,
    headSha: HEAD,
    ciFixCap: 2,
    pr: pr === undefined ? { number: 41, state: "OPEN", headRefOid: HEAD } : pr,
    state:
      state === null
        ? null
        : {
          isDraft: false,
          isFork: false, headSha: HEAD, identity: { pr: 41 },
          canPush: true,
          mergeable: "MERGEABLE",
          labels: [],
          attempts: 0,
          threads: [],
          ...ciFromRun(greenRun),
          reviewedShas: [HEAD],
          ...state,
        },
    ...rest,
  };
}

// The same ticket while it is still a draft: the newest run on its head is the
// draft run, which carries no verdict.
function draft(state = {}) {
  return observed({ state: { isDraft: true, ...ciFromRun(draftRun), ...state } });
}

function finding(overrides = {}) {
  return {
    id: "thread-1",
    marker: "agent-fixable",
    isResolved: false,
    model: "gpt-5.6-terra",
    effort: "high",
    ...overrides,
  };
}

// ---------------------------------------------------------------------------
// Observed state -> phase, one case per test.
// ---------------------------------------------------------------------------

test("no ticket branch -> implement", () => {
  const { phase } = derivePhase(observed({ hasBranch: false, hasWorktree: false, hasCommits: false, pr: null }));
  assert.equal(phase, PHASES.IMPLEMENT);
});

test("branch with no commits -> implement, re-entering rather than opening an empty PR", () => {
  const { phase } = derivePhase(observed({ hasCommits: false, pr: null }));
  assert.equal(phase, PHASES.IMPLEMENT);
});

test("a branch whose worktree is gone -> implement", () => {
  const { phase } = derivePhase(observed({ hasWorktree: false, pr: null }));
  assert.equal(phase, PHASES.IMPLEMENT);
});

test("commits but no PR -> open PR", () => {
  const { phase } = derivePhase(observed({ pr: null }));
  assert.equal(phase, PHASES.OPEN_PR);
});

test("PR open, no review marker for HEAD -> review", () => {
  const { phase } = derivePhase(observed({ state: { reviewedShas: [] } }));
  assert.equal(phase, PHASES.REVIEW);
});

test("a review marker for a DIFFERENT head does not count as reviewed", () => {
  const { phase } = derivePhase(observed({ state: { reviewedShas: ["0000000000"] } }));
  assert.equal(phase, PHASES.REVIEW);
});

test("PR open, head reviewed, unresolved agent-fixable findings -> fix", () => {
  const { phase } = derivePhase(observed({ state: { threads: [finding()] } }));
  assert.equal(phase, PHASES.FIX);
});

test("draft, head reviewed, nothing outstanding -> ready", () => {
  const { phase } = derivePhase(draft());
  assert.equal(phase, PHASES.READY);
});

test("draft with unresolved agent-fixable findings -> fix, still in draft", () => {
  const { phase } = derivePhase(draft({ threads: [finding()] }));
  assert.equal(phase, PHASES.FIX);
});

test("PR open, completed run red, budget left -> ci-fix", () => {
  const { phase } = derivePhase(observed({ state: ciFromRun(redRun) }));
  assert.equal(phase, PHASES.CI_FIX);
});

test("PR open, completed run green, no blocking findings -> merge", () => {
  const { phase } = derivePhase(observed());
  assert.equal(phase, PHASES.MERGE);
});

test("ready-for-human -> skip", () => {
  const { phase } = derivePhase(observed({ state: { labels: ["ready-for-human"] } }));
  assert.equal(phase, PHASES.SKIP);
});

test("at or past the attempt cap -> skip", () => {
  for (const attempts of [ATTEMPT_CAP, ATTEMPT_CAP + 1]) {
    const { phase } = derivePhase(observed({ state: { attempts, threads: [finding()] } }));
    assert.equal(phase, PHASES.SKIP);
  }
});

// ---------------------------------------------------------------------------
// Ordering, which is where the table's meaning actually lives.
// ---------------------------------------------------------------------------

// Review never waits on CI. On a draft there are no test results to wait for, and on a PR
// that is already ready, a review that sends the head back to the fixer makes
// whatever its run says moot.
test("an unreviewed head is reviewed even while CI is pending", () => {
  const { phase } = derivePhase(
    observed({ state: { reviewedShas: [], checks: [{ name: "go", conclusion: null }] } }),
  );
  assert.equal(phase, PHASES.REVIEW);
});

test("an unreviewed head is reviewed even while CI is red", () => {
  const { phase } = derivePhase(
    observed({ state: { reviewedShas: [], checks: [{ name: "go", conclusion: "failure" }] } }),
  );
  assert.equal(phase, PHASES.REVIEW);
});

// Findings before CI: fixing them pushes a commit that re-runs CI anyway, so
// doing CI first would burn a ci-fix round on a branch about to change.
test("agent-fixable findings are fixed before a red CI is chased", () => {
  const { phase } = derivePhase(
    observed({ state: { threads: [finding()], checks: [{ name: "go", conclusion: "failure" }] } }),
  );
  assert.equal(phase, PHASES.FIX);
});

// The CI budget is consulted BEFORE decideReview, because decideReview treats
// red CI as ready-for-human outright -- that pure function and its tests stay
// untouched, and the driver's budget is what gets a second chance.
test("the ci-fix budget is spent before red CI becomes a skip", () => {
  const red = { checks: [{ name: "go", conclusion: "failure" }] };
  assert.equal(derivePhase(observed({ state: { ...red, ciFixRounds: 0 } })).phase, PHASES.CI_FIX);
  assert.equal(derivePhase(observed({ state: { ...red, ciFixRounds: 1 } })).phase, PHASES.CI_FIX);
  assert.equal(derivePhase(observed({ state: { ...red, ciFixRounds: 2 } })).phase, PHASES.SKIP);
});

// The budget has to come off the PR, not out of a shell variable: the driver
// keeps no state file, so a relaunch would otherwise hand back the full budget
// and the bound would stop bounding anything. There is deliberately no
// caller-supplied fallback to override it with.
test("the ci-fix budget is read from the PR's own recorded rounds", () => {
  const red = { checks: [{ name: "go", conclusion: "failure" }], ciFixRounds: 2 };
  assert.equal(derivePhase(observed({ state: red })).phase, PHASES.SKIP);
});

test("a PR that has recorded no rounds still gets its full budget", () => {
  const red = { checks: [{ name: "go", conclusion: "failure" }] };
  assert.equal(derivePhase(observed({ state: red })).phase, PHASES.CI_FIX);
});

test("a needs-human finding is never fixed and never merged", () => {
  const { phase } = derivePhase(observed({ state: { threads: [finding({ marker: "needs-human" })] } }));
  assert.equal(phase, PHASES.SKIP);
});

test("resolved findings do not hold the PR back", () => {
  const { phase } = derivePhase(
    observed({ state: { threads: [finding({ isResolved: true }), finding({ id: "t2", marker: "needs-human", isResolved: true })] } }),
  );
  assert.equal(phase, PHASES.MERGE);
});

// ---------------------------------------------------------------------------
// The ready phase. Marking a draft ready is what starts its one CI run, so it is
// granted only to a head the reviewer has seen, with nothing left for the fixer
// or a human.
// ---------------------------------------------------------------------------

test("a draft whose head has no review is reviewed, never marked ready", () => {
  for (const reviewedShas of [[], ["0000000000"]]) {
    const { phase } = derivePhase(draft({ reviewedShas }));
    assert.equal(phase, PHASES.REVIEW);
  }
});

// A human-judgment finding reaches its label during the review phase. Should the
// label not be there, the draft still goes to a human rather than spending a CI
// run first and being skipped only after it.
test("a draft holding a finding for a human is handed back, not marked ready", () => {
  for (const marker of ["needs-human", undefined, "agent_fixable"]) {
    const { phase } = derivePhase(draft({ threads: [finding({ marker })] }));
    assert.equal(phase, PHASES.SKIP, `marker ${JSON.stringify(marker)}`);
  }
});

test("a fork or an unpushable draft is handed back, not marked ready", () => {
  assert.equal(derivePhase(draft({ isFork: true })).phase, PHASES.SKIP);
  assert.equal(derivePhase(draft({ canPush: false })).phase, PHASES.SKIP);
});

// GitHub runs no pull_request workflow on a conflicting PR, so marking it ready
// would start nothing and wait-ci would wait out its whole limit for a verdict
// that cannot come.
test("a PR that conflicts with its base resolves the conflict before review or CI", () => {
  assert.equal(derivePhase(draft({ mergeable: "CONFLICTING", reviewedShas: [] })).phase, PHASES.CONFLICT);
  assert.equal(
    derivePhase(observed({ state: { mergeable: "CONFLICTING", ...ciFromRun(null) } })).phase,
    PHASES.CONFLICT,
  );
});

test("an interrupted local merge resumes conflict resolution", () => {
  assert.equal(derivePhase(observed({ mergeInProgress: true })).phase, PHASES.CONFLICT);
});

test("a conflicting PR held for a person does not start a merge", () => {
  assert.equal(derivePhase(observed({ state: { mergeable: "CONFLICTING", isFork: true } })).phase, PHASES.SKIP);
  assert.equal(derivePhase(observed({ state: { mergeable: "CONFLICTING", attempts: ATTEMPT_CAP } })).phase, PHASES.SKIP);
});

test("mergeability GitHub has not computed yet does not hold a draft back", () => {
  assert.equal(derivePhase(draft({ mergeable: "UNKNOWN" })).phase, PHASES.READY);
});

// What a draft's run says is not consulted: whatever ran there either tested
// nothing (a draft run) or predates the PR going back to draft, and marking it
// ready starts the run that counts.
test("a reviewed, clean draft is marked ready whatever its head's runs say", () => {
  for (const ci of [ciFromRun(null), ciFromRun(draftRun), ciFromRun(greenRun), ciFromRun(redRun)]) {
    assert.equal(derivePhase(draft(ci)).phase, PHASES.READY);
  }
});

// ---------------------------------------------------------------------------
// A ready PR's verdict comes from a completed, non-draft run on its head.
// ---------------------------------------------------------------------------

// Normal for the seconds between the ready phase and GitHub creating the
// ready_for_review run; the draft run is still the newest one on the head.
test("a ready PR whose newest run is a draft run waits for CI", () => {
  const { phase } = derivePhase(observed({ state: ciFromRun(draftRun) }));
  assert.equal(phase, PHASES.WAIT_CI);
});

test("a ready PR with no run on its head waits for CI", () => {
  const { phase } = derivePhase(observed({ state: ciFromRun(null) }));
  assert.equal(phase, PHASES.WAIT_CI);
});

test("a run where only `changes` has finished green waits for CI", () => {
  const { phase } = derivePhase(observed({ state: ciFromRun(startingRun) }));
  assert.equal(phase, PHASES.WAIT_CI);
});

test("a re-run of a red run waits for its new attempt rather than chasing the old failure", () => {
  const rerun = run({ status: "queued", conclusion: "", jobs: [] });
  assert.equal(derivePhase(observed({ state: ciFromRun(rerun) })).phase, PHASES.WAIT_CI);
});

test("merge needs a completed, non-draft run on the head, never less", () => {
  const noVerdict = [
    ciFromRun(null),
    ciFromRun(draftRun),
    ciFromRun(startingRun),
    // Green-looking checks without the run they came from, and a run with an
    // empty check list: neither is a verdict.
    { checks: [{ name: "go", conclusion: "success" }], ciRun: undefined },
    { checks: [], ciRun: ciFromRun(greenRun).ciRun },
  ];
  for (const ci of noVerdict) {
    const { phase } = derivePhase(observed({ state: ci }));
    assert.notEqual(phase, PHASES.MERGE, JSON.stringify(ci));
    assert.equal(phase, PHASES.WAIT_CI, JSON.stringify(ci));
  }
});

// ticket-afk.sh's wait-ci phase acts on the difference: pending is a run that
// will conclude, absent is a head that has no such run.
test("ciVerdict tells a missing verdict apart from one in progress", () => {
  assert.equal(ciVerdict(ciFromRun(null)).status, "absent");
  assert.equal(ciVerdict(ciFromRun(draftRun)).status, "absent");
  assert.equal(ciVerdict(ciFromRun(startingRun)).status, "pending");
  assert.equal(ciVerdict(ciFromRun(redRun)).status, "failed");
  assert.equal(ciVerdict(ciFromRun(greenRun)).status, "green");
});

// A non-draft PR whose head already has a run goes on from that run: it is
// reviewed, merged or CI-fixed without being returned to draft first.
test("an already-open non-draft PR flows on its existing run", () => {
  assert.equal(derivePhase(observed({ state: { reviewedShas: [] } })).phase, PHASES.REVIEW);
  assert.equal(derivePhase(observed()).phase, PHASES.MERGE);
  assert.equal(derivePhase(observed({ state: ciFromRun(redRun) })).phase, PHASES.CI_FIX);
});

// ---------------------------------------------------------------------------
// Sync, PR lifecycle, and the empty-check-list trap.
// ---------------------------------------------------------------------------

test("local commits ahead of the PR head -> push, before anything is decided", () => {
  const { phase } = derivePhase(
    observed({ headSha: "newnewnew", state: { reviewedShas: ["newnewnew"] } }),
  );
  assert.equal(phase, PHASES.PUSH);
});

test("a merged PR -> done", () => {
  const { phase } = derivePhase(observed({ pr: { number: 41, state: "MERGED", headRefOid: HEAD } }));
  assert.equal(phase, PHASES.DONE);
});

test("a PR closed without merging -> skip", () => {
  const { phase } = derivePhase(observed({ pr: { number: 41, state: "CLOSED", headRefOid: HEAD } }));
  assert.equal(phase, PHASES.SKIP);
});

// gh-pr-state.mjs never reports a run as an empty list, but decideReview's
// vacuous-green case would merge on one, so the phase rule holds the line too.
test("an empty check list is never green", () => {
  const { phase } = derivePhase(observed({ state: { checks: [] } }));
  assert.equal(phase, PHASES.WAIT_CI);
});

test("pending CI with nothing else outstanding -> wait", () => {
  const { phase } = derivePhase(observed({ state: { checks: [{ name: "go", conclusion: null }] } }));
  assert.equal(phase, PHASES.WAIT_CI);
});

test("skipped and neutral checks are green, as pr-ci.yml's path filters intend", () => {
  const { phase } = derivePhase(
    observed({ state: { checks: [{ conclusion: "skipped" }, { conclusion: "neutral" }] } }),
  );
  assert.equal(phase, PHASES.MERGE);
});

test("a fork PR is never merged or fixed by the loop", () => {
  const { phase } = derivePhase(observed({ state: { isFork: true, threads: [finding()] } }));
  assert.equal(phase, PHASES.SKIP);
});

// ---------------------------------------------------------------------------
// Every phase carries a reason, because it is what the per-ticket log shows and
// what a hand-back comment quotes.
// ---------------------------------------------------------------------------
test("every derivation names a phase and a non-empty reason", () => {
  const cases = [
    observed({ hasBranch: false, pr: null }),
    observed({ pr: null }),
    observed({ headSha: "other" }),
    observed({ pr: { number: 41, state: "MERGED", headRefOid: HEAD } }),
    observed({ state: { reviewedShas: [] } }),
    observed({ state: { threads: [finding()] } }),
    observed({ state: { checks: [{ conclusion: "failure" }] } }),
    observed({ state: { checks: [{ conclusion: null }] } }),
    observed({ state: { labels: ["ready-for-human"] } }),
    observed({ state: ciFromRun(null) }),
    observed({ state: ciFromRun(draftRun) }),
    draft(),
    draft({ mergeable: "CONFLICTING" }),
    observed(),
  ];
  for (const input of cases) {
    const { phase, reason } = derivePhase(input);
    assert.ok(Object.values(PHASES).includes(phase), `unknown phase ${phase}`);
    assert.ok(reason && reason.length > 0, `no reason for ${phase}`);
  }
});
