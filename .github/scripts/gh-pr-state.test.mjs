import assert from "node:assert/strict";
import test from "node:test";

import { job, run } from "./ci-run.fixtures.mjs";
import {
  ciFromRun,
  newestRun,
  prRun,
} from "./gh-pr-state.mjs";
import { decideReview } from "./pr-automation.mjs";

// ---------------------------------------------------------------------------
// newestRun / ciFromRun
//
// CI is read from the newest "PR CI" run on the head commit rather than from
// the commit's check runs: when a draft is marked ready on the same commit,
// the draft run's checks still describe an untested head.
// ---------------------------------------------------------------------------

// What every consumer of checks reads: decideReview's merge gate is the one
// that treats an empty list as green.
function mergesOn(checks) {
  return decideReview({ isDraft: false, checks }).action === "merge";
}

test("newestRun: picks the newest run by creation, whatever order the list is in", () => {
  const runs = [
    { databaseId: 10, createdAt: "2026-10-13T10:00:00Z" },
    { databaseId: 12, createdAt: "2026-10-13T12:00:00Z" },
    { databaseId: 11, createdAt: "2026-10-13T11:00:00Z" },
  ];
  assert.equal(newestRun(runs).databaseId, 12);
  assert.equal(newestRun([...runs].reverse()).databaseId, 12);
});

// Re-running keeps a run's createdAt and bumps its attempt. Re-running the
// draft run must not make it the verdict again over the ready run after it.
test("newestRun: a re-run of an older run does not displace the run after it", () => {
  const draftRerun = { databaseId: 10, createdAt: "2026-10-13T10:00:00Z", status: "in_progress" };
  const readyRun = { databaseId: 11, createdAt: "2026-10-13T10:05:00Z", status: "completed" };
  assert.equal(newestRun([draftRerun, readyRun]).databaseId, 11);
});

test("newestRun: same creation second falls back to the later run id", () => {
  const at = "2026-10-13T10:00:00Z";
  assert.equal(newestRun([{ databaseId: 21, createdAt: at }, { databaseId: 20, createdAt: at }]).databaseId, 21);
});

test("newestRun: no runs -> null", () => {
  assert.equal(newestRun([]), null);
});

test("ciFromRun: no run is one pending entry, never an empty list", () => {
  const { checks, ciRun } = ciFromRun(null);
  assert.equal(ciRun, null);
  assert.deepEqual(checks.map((check) => check.conclusion), [null]);
  assert.equal(mergesOn(checks), false);
});

test("ciFromRun: a draft with a failed aggregate and skipped tests has no test verdict", () => {
  const draftRun = run({ conclusion: "failure", jobs: [
    job("changes", "skipped"), job("go", "skipped"), job("web", "skipped"), job("PR checks", "failure"),
  ] });
  const { checks, ciRun } = ciFromRun(draftRun);
  assert.equal(ciRun.draft, true);
  assert.deepEqual(checks.map((check) => check.conclusion), [null]);
  assert.equal(mergesOn(checks), false);
});

test("ciFromRun: wait for change detection when a completed aggregate failure is only partially reported", () => {
  for (const jobs of [
    [job("PR checks", "failure")],
    [job("go", "skipped"), job("web", "skipped")],
    [job("PR checks", "failure"), job("go", "skipped")],
  ]) {
    const { checks } = ciFromRun(run({ conclusion: "failure", jobs }));
    assert.deepEqual(checks.map(check => check.conclusion), [null]);
    assert.equal(mergesOn(checks), false);
  }
});

// Observed on a real draft run: completed, conclusion skipped, and for a few
// seconds `gh run view` listed only two of its five jobs.
test("ciFromRun: a skipped run is a draft run even before `changes` is listed", () => {
  const partial = run({ conclusion: "skipped", jobs: [job("scripts", "skipped"), job("web", "skipped")] });
  const { checks, ciRun } = ciFromRun(partial);
  assert.equal(ciRun.draft, true);
  assert.deepEqual(checks.map((check) => check.conclusion), [null]);
  assert.equal(mergesOn(checks), false);
});

// Dependent jobs get check runs only after `changes` finishes, so a starting run
// briefly shows `changes` alone and green.
test("ciFromRun: an in-progress run is pending even when every job it shows passed", () => {
  const { checks, ciRun } = ciFromRun(
    run({ status: "in_progress", conclusion: "", jobs: [job("changes", "success")] }),
  );
  assert.equal(ciRun.draft, false);
  assert.ok(checks.some((check) => check.conclusion == null));
  assert.equal(mergesOn(checks), false);
});

test("ciFromRun: an unfinished job is pending, not its empty conclusion", () => {
  const { checks } = ciFromRun(
    run({ status: "in_progress", conclusion: "", jobs: [job("changes", "success"), job("go", "", "in_progress")] }),
  );
  assert.equal(checks.find((check) => check.name === "go").conclusion, null);
});

// gh run view reports the latest attempt's jobs, which may not exist yet.
test("ciFromRun: a re-run attempt that has not started its jobs is pending, not green", () => {
  const { checks } = ciFromRun(run({ status: "queued", conclusion: "", jobs: [] }));
  assert.deepEqual(checks.map((check) => check.conclusion), [null]);
  assert.equal(mergesOn(checks), false);
});

test("ciFromRun: a completed run reports each job, path-filtered skips included", () => {
  const { checks, ciRun } = ciFromRun(run());
  assert.equal(ciRun.draft, false);
  assert.deepEqual(
    checks.map((check) => [check.name, check.conclusion]),
    [
      ["changes", "success"],
      ["go", "success"],
      ["web", "skipped"],
      ["PR CI", "success"],
    ],
  );
  assert.equal(mergesOn(checks), true);
});

test("ciFromRun: a failed job fails the run's checks", () => {
  const { checks } = ciFromRun(run({ conclusion: "failure", jobs: [job("changes", "success"), job("go", "failure")] }));
  assert.equal(mergesOn(checks), false);
  assert.equal(decideReview({ isDraft: false, checks }).addLabels.includes("ready-for-human"), true);
});

// A run that never got as far as jobs (an invalid workflow file) has none to
// report, and an empty list would read green.
test("ciFromRun: a completed run with no jobs carries its own conclusion", () => {
  const { checks } = ciFromRun(run({ conclusion: "startup_failure", jobs: [] }));
  assert.deepEqual(checks, [{ name: "PR CI", conclusion: "startup_failure" }]);
  assert.equal(mergesOn(checks), false);
});

test("ciFromRun: a completed job with no conclusion is a failure, never a pass", () => {
  const { checks } = ciFromRun(run({ jobs: [job("changes", "success"), { name: "go", status: "completed" }] }));
  assert.equal(checks.find((check) => check.name === "go").conclusion, "failure");
});

test("a reported success without the gating job remains pending", () => {
  const { checks } = ciFromRun(run({ jobs: [] }));
  assert.equal(mergesOn(checks), false);
});

test("only PR workflow runs for this repository, PR, source, base and commit count", () => {
  const identity = { repository: "owner/repo", pr: 3, branch: "ticket/1", base: "main" };
  const sha = "b".repeat(40);
  const pr = { number: 3, base: { ref: "main" }, head: { ref: "ticket/1", sha } };
  const valid = {
    created_at: "2026-12-11T00:00:00Z", id: 2, event: "pull_request", head_sha: sha,
    head_repository: { full_name: "owner/repo" }, pull_requests: [pr],
  };
  const others = [
    { event: "workflow_dispatch" }, { head_repository: { full_name: "another/repo" } },
    { head_sha: "a".repeat(40) }, { pull_requests: [] },
    { pull_requests: [{ ...pr, number: 5 }] },
    { pull_requests: [{ ...pr, base: { ref: "other" } }] },
    { pull_requests: [{ ...pr, head: { ref: "ticket/2", sha } }] },
  ].map((fields, i) => ({ ...valid, id: i + 3, ...fields }));
  assert.equal(prRun(others, identity, sha), null);
  assert.equal(prRun([valid, ...others], identity, sha).databaseId, valid.id);
});

test("neutral or missing gate evidence cannot replace a successful workflow and gate", () => {
  for (const candidate of [
    run({ conclusion: "neutral", jobs: [] }),
    run({ conclusion: "neutral" }),
    run({ jobs: [job("changes", "neutral")] }),
  ]) assert.equal(mergesOn(ciFromRun(candidate).checks), false);
});
