import assert from "node:assert/strict";
import test from "node:test";

import {
  ciFromRun,
  newestRun,
  parseCiFixRounds,
  parseGeneralFindings,
  parseReviewedShas,
} from "./gh-pr-state.mjs";
import { spendMarker } from "./finish-fix.mjs";
import { decideReview } from "./pr-automation.mjs";

// ---------------------------------------------------------------------------
// newestRun / ciFromRun
//
// CI is read from the newest "PR CI" run on the head commit rather than from
// the commit's check runs: when a draft is marked ready on the same commit,
// the draft run's skipped checks are still there, and skipped reads as a pass.
// ---------------------------------------------------------------------------
function job(name, conclusion, status = "completed") {
  return { name, status, conclusion: status === "completed" ? conclusion : "" };
}

function run(overrides = {}) {
  return {
    databaseId: 7,
    status: "completed",
    conclusion: "success",
    attempt: 1,
    event: "pull_request",
    jobs: [job("changes", "success"), job("go", "success"), job("web", "skipped")],
    ...overrides,
  };
}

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
  const draftRerun = { databaseId: 10, createdAt: "2026-10-13T10:00:00Z", attempt: 3, status: "in_progress" };
  const readyRun = { databaseId: 11, createdAt: "2026-10-13T10:05:00Z", attempt: 1, status: "completed" };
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

test("ciFromRun: a run whose `changes` job skipped is a draft run with no verdict", () => {
  const draftRun = run({ jobs: [job("changes", "skipped"), job("go", "skipped"), job("web", "skipped")] });
  const { checks, ciRun } = ciFromRun(draftRun);
  assert.equal(ciRun.draft, true);
  assert.deepEqual(checks.map((check) => check.conclusion), [null]);
  assert.equal(mergesOn(checks), false);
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
  const { checks, ciRun } = ciFromRun(run({ status: "queued", conclusion: "", attempt: 2, jobs: [] }));
  assert.equal(ciRun.attempt, 2);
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

// post-review-findings.mjs's two fallback paths (issue #66): a finding with
// no file/line, and the 422-outside-the-diff fallback. Both land as plain
// top-level PR comments ending in exactly the marker postFinding renders.
function comment(overrides = {}) {
  return { id: "IC_kwDOfinding1", body: "Some finding text\n\n<!-- pr-automation: needs-human -->", ...overrides };
}

test("parseGeneralFindings: a needs-human general comment becomes a synthetic unresolved thread", () => {
  const [finding] = parseGeneralFindings([comment()]);
  assert.equal(finding.id, "comment:IC_kwDOfinding1");
  assert.equal(finding.isResolved, false);
  assert.equal(finding.marker, "needs-human");
  assert.equal(finding.isInline, false);
});

test("parseGeneralFindings: an agent-fixable general comment carries model/effort", () => {
  const [finding] = parseGeneralFindings([
    comment({ body: "Fix this\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->" }),
  ]);
  assert.equal(finding.marker, "agent-fixable");
  assert.equal(finding.model, "gpt-5.6-terra");
  assert.equal(finding.effort, "high");
});

test("parseGeneralFindings: the outside-the-diff fallback prefix doesn't stop marker parsing", () => {
  const [finding] = parseGeneralFindings([
    comment({
      body: "_(internal/tradelog/web/policy.go:54, outside the diff)_\n\nSome finding text\n\n<!-- pr-automation: agent-fixable model=gpt-6-luna effort=medium -->",
    }),
  ]);
  assert.equal(finding.marker, "agent-fixable");
  assert.equal(finding.model, "gpt-6-luna");
});

test("parseGeneralFindings: comments without a marker are ignored", () => {
  const findings = parseGeneralFindings([comment({ body: "Just a comment, no marker." })]);
  assert.deepEqual(findings, []);
});

test("parseGeneralFindings: the fixer's own attempts-marker reply is not mistaken for a finding", () => {
  const findings = parseGeneralFindings([comment({ body: "<!-- pr-automation: fixer-attempts:1 -->" })]);
  assert.deepEqual(findings, []);
});

test("parseGeneralFindings: a spent finding (marker already replaced) is not re-ingested", () => {
  const findings = parseGeneralFindings([
    comment({ body: "Fix this\n\n<!-- pr-automation: fixed -->" }),
  ]);
  assert.deepEqual(findings, []);
});

// The actual mechanism finish-fix.mjs uses to keep selectAllFixes from
// re-picking a fixed general-comment finding (issue #66's acceptance
// bullet: "not re-selected afterwards"): spend the marker with
// finish-fix.mjs's spendMarker, then re-run parseGeneralFindings on the
// mutated comment the way gh-pr-state.mjs would on the next run.
test("parseGeneralFindings: a finding disappears once finish-fix.mjs's spendMarker has run on it", () => {
  const original = comment({
    body: "Fix this\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->",
  });
  assert.equal(parseGeneralFindings([original]).length, 1);

  const spent = { ...original, body: spendMarker(original.body) };
  assert.deepEqual(parseGeneralFindings([spent]), []);
});

test("parseGeneralFindings: the reviewer's summary comment is not mistaken for a finding", () => {
  const findings = parseGeneralFindings([
    comment({ body: "CI is green and no findings remain; merging.\n\n<!-- pr-automation: summary -->" }),
  ]);
  assert.deepEqual(findings, []);
});

// ---------------------------------------------------------------------------
// parseReviewedShas
//
// The local phase loop derives "has this head been reviewed yet?" from GitHub
// alone -- no state file -- so post-review-findings.mjs leaves a reviewed
// marker naming the exact sha it reviewed, and this reads them back. Without
// it a relaunch cannot tell "PR opened, never reviewed" from "reviewed, no
// findings", and would re-review on every pass.
// ---------------------------------------------------------------------------
test("parseReviewedShas: collects the sha from each reviewed marker", () => {
  const shas = parseReviewedShas([
    { body: "Reviewed `abc1234` via codex: no findings.\n\n<!-- pr-automation: reviewed sha=abc1234def -->" },
    { body: "Reviewed `999` via claude: 2 findings.\n\n<!-- pr-automation: reviewed sha=999888777 -->" },
  ]);
  assert.deepEqual(shas, ["abc1234def", "999888777"]);
});

test("parseReviewedShas: comments without the marker are ignored", () => {
  const shas = parseReviewedShas([
    { body: "A finding.\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->" },
    { body: "<!-- pr-automation: fixer-attempts:2 -->" },
    { body: "Plain human comment mentioning sha=deadbeef" },
    {},
  ]);
  assert.deepEqual(shas, []);
});

// The reviewed marker must not look like a finding to the marker parser, or a
// review pass would count as an outstanding finding and block its own merge.
test("parseReviewedShas: a reviewed marker is not a finding", () => {
  const body = "Reviewed `abc` via codex: no findings.\n\n<!-- pr-automation: reviewed sha=abc -->";
  assert.deepEqual(parseGeneralFindings([{ id: "IC_1", body }]), []);
});

// ---------------------------------------------------------------------------
// parseCiFixRounds
//
// The CI-fix budget has to be durable for the same reason the reviewed marker
// does: ticket-afk.sh keeps no state file, so a budget held in a shell variable
// is reset by every relaunch and the "2 rounds" bound stops bounding anything.
// ---------------------------------------------------------------------------
test("parseCiFixRounds: no markers -> zero rounds spent", () => {
  assert.equal(parseCiFixRounds([{ body: "A normal comment" }, {}]), 0);
});

test("parseCiFixRounds: takes the highest round recorded", () => {
  const comments = [
    { body: "Chased red CI.\n\n<!-- pr-automation: ci-fix round=1 -->" },
    { body: "Chased red CI again.\n\n<!-- pr-automation: ci-fix round=2 -->" },
  ];
  assert.equal(parseCiFixRounds(comments), 2);
});

// Comment order is not guaranteed, and a re-post must not lower the count.
test("parseCiFixRounds: out-of-order and duplicate markers still give the maximum", () => {
  const comments = [
    { body: "<!-- pr-automation: ci-fix round=2 -->" },
    { body: "<!-- pr-automation: ci-fix round=1 -->" },
    { body: "<!-- pr-automation: ci-fix round=2 -->" },
  ];
  assert.equal(parseCiFixRounds(comments), 2);
});

test("parseCiFixRounds: a ci-fix marker is neither a finding nor a review record", () => {
  const comments = [{ id: "IC_1", body: "<!-- pr-automation: ci-fix round=1 -->" }];
  assert.deepEqual(parseGeneralFindings(comments), []);
  assert.deepEqual(parseReviewedShas(comments), []);
});
