import assert from "node:assert/strict";
import test from "node:test";

import { job, run } from "./ci-run.fixtures.mjs";
import { PHASES } from "./derive-phase.mjs";
import { ciFromRun } from "./gh-pr-state.mjs";
import { ATTEMPT_CAP } from "./pr-automation.mjs";
import { applyRequeue, planRequeue, renderRequeue } from "./requeue.mjs";

const HEAD = "abc123def456";
const redRun = run({ conclusion: "failure", jobs: [job("changes", "success"), job("go", "failure")] });

const needsHuman = {
  id: "PRRT_1",
  isResolved: false,
  marker: "needs-human",
  body: "**Decide the cache key**\n\nNeeds a call.\n\n<!-- pr-automation: needs-human -->",
};
const generalNeedsHuman = {
  id: "comment:IC_7",
  isResolved: false,
  marker: "needs-human",
  body: "Scope question.\n\n<!-- pr-automation: needs-human -->",
};
const agentFixable = { id: "PRRT_2", isResolved: false, marker: "agent-fixable", model: "gpt-6-luna", effort: "low" };

// The usual hand-back: a draft PR, reviewed at its head, that the review sent to
// a human with one needs-human finding.
function input({ issueLabels = ["ready-for-human"], state = {}, pr = {}, ...observed } = {}) {
  return {
    issueLabels,
    observed: {
      hasBranch: true,
      hasWorktree: true,
      hasCommits: true,
      headSha: HEAD,
      ciFixCap: 2,
      pr: { number: 41, state: "OPEN", headRefOid: HEAD, ...pr },
      state: {
        isDraft: true,
        isFork: false,
        canPush: true,
        mergeable: "MERGEABLE",
        labels: ["ready-for-human"],
        attempts: 1,
        threads: [needsHuman],
        ...ciFromRun(null),
        reviewedShas: [HEAD],
        ciFixRounds: 0,
        ...state,
      },
      ...observed,
    },
  };
}

test("a handed-back ticket spends its needs-human findings and swaps the labels", () => {
  const plan = planRequeue(input({ state: { threads: [needsHuman, generalNeedsHuman] } }));
  assert.equal(plan.ready, true);
  assert.deepEqual(plan.holds, []);
  assert.deepEqual(plan.actions.spend.map((finding) => finding.id), ["PRRT_1", "comment:IC_7"]);
  assert.deepEqual(plan.actions.removePrLabels, ["ready-for-human"]);
  assert.deepEqual(plan.actions.removeIssueLabels, ["ready-for-human"]);
  assert.deepEqual(plan.actions.addIssueLabels, ["ready-for-agent"]);
  assert.notEqual(plan.phase.phase, PHASES.SKIP);
  assert.equal(plan.phase.phase, PHASES.READY);
});

test("agent-fixable findings and the attempt count are left to the loop", () => {
  const plan = planRequeue(input({ state: { threads: [needsHuman, agentFixable], attempts: 3 } }));
  assert.deepEqual(plan.actions.spend.map((finding) => finding.id), ["PRRT_1"]);
  assert.equal(plan.report.attempts, 3);
  assert.equal(plan.phase.phase, PHASES.FIX);
});

test("the report names what holds the ticket", () => {
  const plan = planRequeue(input({ state: { reviewedShas: ["0ld0ld0ld0ld"], attempts: 2 } }));
  const text = renderRequeue(441, plan);
  assert.match(text, /issue labels:\s+ready-for-human/);
  assert.match(text, /PR labels:\s+ready-for-human/);
  assert.match(text, /PRRT_1: Decide the cache key/);
  assert.match(text, /last reviewed:\s+0ld0ld0ld0ld \(PR head is now abc123def456\)/);
  assert.match(text, new RegExp(`fix attempts:\\s+2/${ATTEMPT_CAP}`));
  assert.match(text, /CI:\s+absent/);
});

for (const [name, state, hold] of [
  ["the attempt cap", { attempts: ATTEMPT_CAP }, /attempts are at the cap/],
  ["red CI with its ci-fix budget spent", { isDraft: false, ...ciFromRun(redRun), ciFixRounds: 2 }, /ci-fix round\(s\) spent/],
  ["a merge conflict", { mergeable: "CONFLICTING" }, /conflicts with its base/],
  ["a thread a person left without a marker", { threads: [needsHuman, { id: "PRRT_9", isResolved: false }] }, /without a finding marker/],
]) {
  test(`${name} is named and nothing changes`, () => {
    const plan = planRequeue(input({ state }));
    assert.equal(plan.ready, false);
    assert.match(plan.holds.join("\n"), hold);
    assert.deepEqual(plan.actions, { spend: [], removeIssueLabels: [], addIssueLabels: [], removePrLabels: [] });
    assert.match(renderRequeue(441, plan), /Not ready[\s\S]*Nothing changed/);
  });
}

test("a closed PR is a hold the requeue names", () => {
  const plan = planRequeue(input({ pr: { state: "CLOSED" } }));
  assert.equal(plan.ready, false);
  assert.match(plan.holds[0], /closed without merging/);
});

test("a ticket that is not handed back changes nothing and says so", () => {
  const plan = planRequeue(input({ issueLabels: ["ready-for-agent"], state: { labels: [], threads: [] } }));
  assert.equal(plan.handedBack, false);
  assert.equal(plan.ready, false);
  assert.match(renderRequeue(441, plan), /not handed back.*nothing changed/);
});

test("a hand-back before any PR only moves the issue's labels", () => {
  const plan = planRequeue({
    issueLabels: ["ready-for-human"],
    observed: { hasBranch: true, hasWorktree: true, hasCommits: false, headSha: HEAD, pr: null, state: null },
  });
  assert.equal(plan.ready, true);
  assert.deepEqual(plan.actions.removePrLabels, []);
  assert.deepEqual(plan.actions.addIssueLabels, ["ready-for-agent"]);
  assert.equal(plan.phase.phase, PHASES.IMPLEMENT);
});

test("applying spends findings, then the PR's label, then the issue's", () => {
  const calls = [];
  const plan = planRequeue(input({ state: { threads: [needsHuman, generalNeedsHuman] } }));
  applyRequeue(
    { issue: 441, prNumber: 41, ownerRepo: "o/r", plan },
    {
      resolveThread: (id) => calls.push(["resolve", id]),
      markGeneralCommentSpent: (id, body) => calls.push(["spend", id, body.includes("needs-human")]),
      removeLabel: (number, label) => calls.push(["remove", number, label]),
      addLabels: (number, labels) => calls.push(["add", number, labels]),
    },
  );
  assert.deepEqual(calls, [
    ["resolve", "PRRT_1"],
    ["spend", "IC_7", true],
    ["remove", 41, "ready-for-human"],
    ["remove", 441, "ready-for-human"],
    ["add", 441, ["ready-for-agent"]],
  ]);
});

test("a plan that is not ready applies nothing", () => {
  const calls = [];
  const record = (...args) => calls.push(args);
  const plan = planRequeue(input({ state: { attempts: ATTEMPT_CAP } }));
  applyRequeue(
    { issue: 441, prNumber: 41, ownerRepo: "o/r", plan },
    { resolveThread: record, markGeneralCommentSpent: record, removeLabel: record, addLabels: record },
  );
  assert.deepEqual(calls, []);
});
