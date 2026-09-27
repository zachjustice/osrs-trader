import assert from "node:assert/strict";
import test from "node:test";

import { PHASES, derivePhase } from "./derive-phase.mjs";
import { ATTEMPT_CAP } from "./pr-automation.mjs";

const HEAD = "abc123def456";

// A ticket three phases in: branch pushed, PR open at this head, CI green, the
// head reviewed, nothing outstanding. Each test perturbs one observation.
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
            isFork: false,
            canPush: true,
            labels: [],
            attempts: 0,
            threads: [],
            checks: [{ name: "go", conclusion: "success" }],
            reviewedShas: [HEAD],
            ...state,
          },
    ...rest,
  };
}

function finding(overrides = {}) {
  return {
    id: "thread-1",
    marker: "agent-fixable",
    isResolved: false,
    model: "gpt-6-terra",
    effort: "high",
    ...overrides,
  };
}

// ---------------------------------------------------------------------------
// The table, row by row (plans/2026_09_26-ticket-afk-phase-loop.md, step 1).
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

test("PR open, CI red, budget left -> ci-fix", () => {
  const { phase } = derivePhase(
    observed({ state: { checks: [{ name: "go", conclusion: "failure" }] } }),
  );
  assert.equal(phase, PHASES.CI_FIX);
});

test("PR open, CI green, no blocking findings -> merge", () => {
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

// The review phase runs concurrently with CI on purpose: the implement agent
// has already run the suite, so red CI here is rare and reviewing while CI runs
// is free. Gating review on green would serialize every ticket behind CI.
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
// Sync, PR lifecycle, and the CI-not-yet-registered trap.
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

// pr-ci.yml's `changes` job is unconditional, so a PR always ends up with at
// least one "PR CI" check. An empty list therefore means the checks have not
// registered yet -- and decideReview's vacuous-green case would merge on it.
test("zero CI checks is 'not registered yet', never green", () => {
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
    observed(),
  ];
  for (const input of cases) {
    const { phase, reason } = derivePhase(input);
    assert.ok(Object.values(PHASES).includes(phase), `unknown phase ${phase}`);
    assert.ok(reason && reason.length > 0, `no reason for ${phase}`);
  }
});
