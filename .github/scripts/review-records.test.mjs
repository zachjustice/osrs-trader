import assert from "node:assert/strict";
import { chmodSync, copyFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { mergeReviewed } from "./apply-pr-decision.mjs";
import { derivePhase } from "./derive-phase.mjs";
import { readRecord, recordCiFix, recordFix, recordReview, releaseHolds } from "./review-records.mjs";

const identity = { repository: "org/app", pr: 1, id: "PR_1", branch: "ticket/7", base: "main" };
const headSha = "a".repeat(40);
const receipt = { id: "IC_1", body: "Reviewed" };
const thread = { id: "PRRT_1", marker: "agent-fixable", isResolved: false, body: "Fix this" };
const hold = { ...thread, marker: "needs-human" };
const target = { ...identity, headSha };

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "review-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const resume = () => {
    const record = readRecord(identity, dir);
    return {
      ...record, headSha, isDraft: false, isFork: false, canPush: true, mergeable: "MERGEABLE",
      checks: [{ name: "PR CI", conclusion: "success" }],
      ciRun: { id: 4, draft: false, status: "completed" },
      reviewedShas: record.review && !record.review.spent ? [record.review.sha] : [],
    };
  };
  return { dir, resume, path: join(dir, "org@app-1.json") };
}

function phase(state) {
  return derivePhase({
    state, headSha: state.headSha, hasBranch: true, hasWorktree: true, hasCommits: true,
    pr: { headRefOid: state.headSha, number: 1, state: "OPEN" },
  }).phase;
}

test("only the authenticated review permits resume, and only for the reviewed head", (t) => {
  const { dir, resume } = fixture(t);
  const initial = resume();
  assert.equal(phase(initial), "review");
  recordReview(initial, receipt, [], dir);
  assert.equal(phase(resume()), "merge");
  assert.equal(phase({ ...resume(), headSha: "b".repeat(40) }), "review");
  assert.throws(() => recordReview(initial, receipt, [], dir), /changed/);
});

test("an edited record, missing key or public file cannot authorize progression", (t) => {
  const { dir, path, resume } = fixture(t);
  recordReview(resume(), receipt, [hold], dir);
  const text = readFileSync(path, "utf8");
  writeFileSync(path, text.replace("needs-human", "agent-fixable"));
  assert.throws(resume, /verified/);
  writeFileSync(path, text);
  chmodSync(path, 0o644);
  assert.throws(resume, /owner-only/);
  chmodSync(path, 0o600);
  rmSync(join(dir, "key"));
  assert.throws(resume, /ENOENT/);
});

test("another repository, PR, node, branch or base cannot reuse a review", (t) => {
  const { dir, path, resume } = fixture(t);
  recordReview(resume(), receipt, [], dir);
  copyFileSync(path, join(dir, "other@app-1.json"));
  copyFileSync(path, join(dir, "org@app-2.json"));
  for (const change of [{ repository: "other/app" }, { pr: 2 }, { id: "other" },
    { branch: "ticket/5" }, { base: "other" }]) {
    assert.throws(() => readRecord({ ...identity, ...change }, dir), /verified/);
  }
});

test("a human hold survives a new head, and only explicit requeue clears it", (t) => {
  const { dir, resume } = fixture(t);
  recordReview(resume(), receipt, [hold], dir);
  assert.equal(phase(resume()), "skip");
  assert.equal(phase({ ...resume(), headSha: "b".repeat(40) }), "skip");
  assert.throws(() => recordReview(resume(), receipt, [], dir), /human/);
  releaseHolds(resume(), [hold], dir);
  assert.equal(phase(resume()), "merge");
});

test("fix and CI budgets survive restart, and both require another review", (t) => {
  const { dir, resume } = fixture(t);
  recordReview(resume(), receipt, [thread], dir);
  assert.equal(phase(resume()), "fix");
  assert.throws(() => recordFix(resume(), [{ threadId: "other" }], dir), /match/);
  recordFix(resume(), [{ threadId: thread.id, outcome: "fixed" }], dir);
  assert.equal(phase(resume()), "review");
  assert.throws(() => recordFix(resume(), [], dir), /current review/);
  recordReview(resume(), receipt, [], dir);
  recordCiFix(resume(), dir);
  assert.equal(phase(resume()), "review");
  assert.equal(resume().attempts, 1);
  assert.equal(resume().ciFixRounds, 1);
});

test("merge checks live state and pins the reviewed commit during the request", (t) => {
  const { dir, resume } = fixture(t);
  recordReview(resume(), receipt, [], dir);
  const attempts = [];
  function github(args) {
    attempts.push(args);
    assert.equal(args[args.indexOf("--repo") + 1], identity.repository);
    assert.equal(args[args.indexOf("--match-head-commit") + 1], headSha);
    throw new Error("head changed at merge");
  }
  const rejected = [
    { headSha: "b".repeat(40) }, { reviewedShas: [] }, { isDraft: true },
    { ciRun: null }, { checks: [] }, { checks: [{ conclusion: "failure" }] },
    { threads: [hold] }, { labels: ["ready-for-human"] }, { mergeable: "UNKNOWN" },
    { identity: { ...identity, pr: 2 } }, { identity: { ...identity, base: "other" } },
  ];
  for (const fields of rejected) {
    assert.throws(() => mergeReviewed(target, () => ({ ...resume(), ...fields }), github), /authorize/);
  }
  assert.equal(attempts.length, 0);
  assert.throws(() => mergeReviewed(target, resume, github), /head changed at merge/);
  assert.equal(attempts.length, 1);
});

test("failed fixes preserve a human hold even if publication was interrupted", (t) => {
  const { dir, resume } = fixture(t);
  recordReview(resume(), receipt, [thread], dir);
  recordFix(resume(), [{ threadId: thread.id, outcome: "failed" }], dir);
  assert.equal(phase(resume()), "skip");
  assert.throws(() => recordReview(resume(), receipt, [], dir), /human/);
  releaseHolds(resume(), [thread], dir);
  assert.equal(phase(resume()), "review");
});

test("a pending write or lost directory permissions stop resume", (t) => {
  const { dir, path, resume } = fixture(t);
  recordReview(resume(), receipt, [], dir);
  writeFileSync(path + ".pending", "");
  assert.throws(resume, /interrupted/);
  rmSync(path + ".pending");
  chmodSync(dir, 0o755);
  assert.throws(resume, /private/);
});
