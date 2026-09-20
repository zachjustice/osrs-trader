import assert from "node:assert/strict";
import test from "node:test";

import {
  ATTEMPT_CAP,
  LABEL_NEEDS_FIX,
  LABEL_READY_FOR_HUMAN,
  MODEL_TIERS,
  decideReview,
  selectNextFix,
} from "./pr-automation.mjs";

function thread(overrides = {}) {
  return {
    id: "thread-1",
    marker: "agent-fixable",
    isResolved: false,
    model: MODEL_TIERS.standard,
    effort: "high",
    ...overrides,
  };
}

test("decideReview: green CI, no findings, not a draft -> merge", () => {
  const decision = decideReview({ isDraft: false, checks: [{ conclusion: "success" }] });
  assert.equal(decision.action, "merge");
  assert.deepEqual(decision.addLabels, []);
  assert.deepEqual(decision.removeLabels, []);
  assert.equal(decision.setDraft, null);
});

test("decideReview: green CI, no findings, currently draft -> mark ready then merge", () => {
  const decision = decideReview({ isDraft: true, checks: [{ conclusion: "success" }] });
  assert.equal(decision.action, "merge");
  assert.equal(decision.setDraft, false);
});

test("decideReview: pending check -> no-op, never merge", () => {
  const decision = decideReview({ isDraft: false, checks: [{ conclusion: null }] });
  assert.equal(decision.action, "noop");
  assert.equal(decision.setDraft, null);
});

test("decideReview: failed check -> label and draft, never merge", () => {
  const decision = decideReview({ isDraft: false, checks: [{ conclusion: "failure" }] });
  assert.notEqual(decision.action, "merge");
  assert.equal(decision.action, "label");
  assert.deepEqual(decision.addLabels, [LABEL_READY_FOR_HUMAN]);
  assert.equal(decision.setDraft, true);
});

test("decideReview: all checks skipped (docs-only PR) -> treated as green", () => {
  const decision = decideReview({
    isDraft: true,
    checks: [{ conclusion: "skipped" }, { conclusion: "neutral" }],
  });
  assert.equal(decision.action, "merge");
});

test("decideReview: agent-fixable findings only -> needs-fix + draft", () => {
  const decision = decideReview({
    isDraft: false,
    checks: [{ conclusion: "success" }],
    threads: [thread({ marker: "agent-fixable" })],
  });
  assert.equal(decision.action, "label");
  assert.deepEqual(decision.addLabels, [LABEL_NEEDS_FIX]);
  assert.equal(decision.setDraft, true);
});

test("decideReview: human-judgment findings only -> ready-for-human + draft, no needs-fix", () => {
  const decision = decideReview({
    isDraft: false,
    checks: [{ conclusion: "success" }],
    threads: [thread({ id: "t2", marker: "needs-human" })],
  });
  assert.equal(decision.action, "label");
  assert.deepEqual(decision.addLabels, [LABEL_READY_FOR_HUMAN]);
  assert.equal(decision.setDraft, true);
});

test("decideReview: both kinds present -> both labels, draft", () => {
  const decision = decideReview({
    isDraft: false,
    checks: [{ conclusion: "success" }],
    threads: [
      thread({ id: "t1", marker: "agent-fixable" }),
      thread({ id: "t2", marker: "needs-human" }),
    ],
  });
  assert.equal(decision.action, "label");
  assert.deepEqual(decision.addLabels.sort(), [LABEL_NEEDS_FIX, LABEL_READY_FOR_HUMAN].sort());
  assert.equal(decision.setDraft, true);
});

test("decideReview: resolved threads are excluded from the outstanding count", () => {
  const decision = decideReview({
    isDraft: false,
    checks: [{ conclusion: "success" }],
    threads: [
      thread({ id: "t1", marker: "agent-fixable", isResolved: true }),
      thread({ id: "t2", marker: "needs-human", isResolved: true }),
    ],
  });
  assert.equal(decision.action, "merge");
});

test("decideReview: fixer finishing with ready-for-human still present -> stay draft, no ready flip", () => {
  const decision = decideReview({
    isDraft: true,
    checks: [{ conclusion: "success" }],
    labels: [LABEL_NEEDS_FIX, LABEL_READY_FOR_HUMAN],
    threads: [thread({ id: "t2", marker: "needs-human" })],
  });
  assert.notEqual(decision.action, "merge");
  assert.equal(decision.setDraft, null);
  assert.deepEqual(decision.removeLabels, [LABEL_NEEDS_FIX]);
});

test("decideReview: fixer finishing with no labels left -> remove needs-fix, mark ready", () => {
  const decision = decideReview({
    isDraft: true,
    checks: [{ conclusion: "success" }],
    labels: [LABEL_NEEDS_FIX],
    threads: [],
  });
  assert.equal(decision.action, "merge");
  assert.deepEqual(decision.removeLabels, [LABEL_NEEDS_FIX]);
  assert.equal(decision.setDraft, false);
});

test("decideReview: fork PR -> ready-for-human regardless of finding mix", () => {
  const decision = decideReview({
    isDraft: false,
    isFork: true,
    checks: [{ conclusion: "success" }],
    threads: [thread({ marker: "agent-fixable" })],
  });
  assert.notEqual(decision.action, "merge");
  assert.deepEqual(decision.addLabels, [LABEL_READY_FOR_HUMAN]);
  assert.equal(decision.setDraft, true);
});

test("decideReview: non-fork PR the fixer cannot push to -> same as a fork", () => {
  const decision = decideReview({
    isDraft: false,
    isFork: false,
    canPush: false,
    checks: [{ conclusion: "success" }],
    threads: [thread({ marker: "agent-fixable" })],
  });
  assert.notEqual(decision.action, "merge");
  assert.deepEqual(decision.addLabels, [LABEL_READY_FOR_HUMAN]);
  assert.equal(decision.setDraft, true);
});

test("decideReview: attempt count at and past the cap -> forced ready-for-human, stop", () => {
  for (const attempts of [ATTEMPT_CAP, ATTEMPT_CAP + 1]) {
    const decision = decideReview({
      isDraft: false,
      checks: [{ conclusion: "success" }],
      labels: [LABEL_NEEDS_FIX],
      threads: [thread({ marker: "agent-fixable" })],
      attempts,
    });
    assert.notEqual(decision.action, "merge");
    assert.ok(decision.addLabels.includes(LABEL_READY_FOR_HUMAN));
    assert.deepEqual(decision.removeLabels, [LABEL_NEEDS_FIX]);
  }
});

test("decideReview: a review payload that failed schema validation is never a clean pass", () => {
  const decision = decideReview({
    isDraft: false,
    checks: [{ conclusion: "success" }],
    reviewFailed: true,
  });
  assert.notEqual(decision.action, "merge");
  assert.deepEqual(decision.addLabels, [LABEL_READY_FOR_HUMAN]);
  assert.equal(decision.setDraft, true);
});

// gh-pr-state.mjs's parseGeneralFindings (issue #66) synthesizes threads for
// findings that landed as plain top-level PR comments instead of review
// threads. decideReview and selectNextFix must treat them exactly like a
// review-thread finding: same marker, same isResolved semantics, only the id
// shape and isInline differ.
function generalCommentThread(overrides = {}) {
  return thread({ id: "comment:IC_kwDOfinding1", isInline: false, ...overrides });
}

test("decideReview: a needs-human finding posted as a general comment blocks the merge and asks for a human", () => {
  const decision = decideReview({
    isDraft: false,
    checks: [{ conclusion: "success" }],
    threads: [generalCommentThread({ marker: "needs-human" })],
  });
  assert.notEqual(decision.action, "merge");
  assert.deepEqual(decision.addLabels, [LABEL_READY_FOR_HUMAN]);
});

test("selectNextFix: an agent-fixable finding posted as a general comment is selected like any other", () => {
  const fix = selectNextFix({ threads: [generalCommentThread({ marker: "agent-fixable" })] });
  assert.equal(fix.threadId, "comment:IC_kwDOfinding1");
  assert.equal(fix.isInline, false);
});

test("selectNextFix: returns the oldest unresolved agent-fixable thread, ignoring resolved and human-judgment ones", () => {
  const fix = selectNextFix({
    threads: [
      thread({ id: "resolved", marker: "agent-fixable", isResolved: true }),
      thread({ id: "human", marker: "needs-human" }),
      thread({ id: "first-fixable", marker: "agent-fixable" }),
      thread({ id: "second-fixable", marker: "agent-fixable" }),
    ],
  });
  assert.equal(fix.threadId, "first-fixable");
});

test("selectNextFix: returns null when only human-judgment threads remain", () => {
  const fix = selectNextFix({
    threads: [thread({ id: "human", marker: "needs-human" })],
  });
  assert.equal(fix, null);
});

test("selectNextFix: fork PR -> null", () => {
  const fix = selectNextFix({
    isFork: true,
    threads: [thread({ marker: "agent-fixable" })],
  });
  assert.equal(fix, null);
});

test("selectNextFix: non-fork PR the fixer cannot push to -> null", () => {
  const fix = selectNextFix({
    canPush: false,
    threads: [thread({ marker: "agent-fixable" })],
  });
  assert.equal(fix, null);
});

test("selectNextFix: spurious fire with no unresolved agent-fixable threads -> null, never a re-fix", () => {
  const fix = selectNextFix({
    threads: [thread({ marker: "agent-fixable", isResolved: true })],
  });
  assert.equal(fix, null);
});

test("selectNextFix: attempt count at the cap -> null", () => {
  const fix = selectNextFix({
    threads: [thread({ marker: "agent-fixable" })],
    attempts: ATTEMPT_CAP,
  });
  assert.equal(fix, null);
});

test("selectNextFix: unknown or malformed marker text is treated as human-judgment, never fixable", () => {
  for (const marker of [undefined, "", "AGENT-FIXABLE", "agent_fixable", "fixable"]) {
    const fix = selectNextFix({ threads: [thread({ marker })] });
    assert.equal(fix, null, `marker ${JSON.stringify(marker)} must not be selected`);
  }
});

test("selectNextFix: a marker naming an allowlisted model and effort is returned unchanged", () => {
  const fix = selectNextFix({
    threads: [thread({ model: MODEL_TIERS.deep, effort: "xhigh" })],
  });
  assert.equal(fix.model, MODEL_TIERS.deep);
  assert.equal(fix.effort, "xhigh");
});

test("selectNextFix: invalid model or effort falls back to standard at high, never the raw value, never an error", () => {
  const cases = [
    { model: undefined, effort: "high" },
    { model: "gpt-4-turbo", effort: "high" },
    { model: MODEL_TIERS.cheap, effort: "max" },
    { model: MODEL_TIERS.cheap, effort: "ultra" },
    { model: "$(rm -rf /)", effort: "high" },
  ];
  for (const { model, effort } of cases) {
    const fix = selectNextFix({ threads: [thread({ model, effort })] });
    assert.equal(fix.model, MODEL_TIERS.standard);
    assert.equal(fix.effort, "high");
  }
});

test("selectNextFix: a needs-human marker carrying a model is still never selected", () => {
  const fix = selectNextFix({
    threads: [thread({ marker: "needs-human", model: MODEL_TIERS.deep })],
  });
  assert.equal(fix, null);
});

test("selectNextFix: each tier's model reaches the returned decision verbatim", () => {
  for (const model of Object.values(MODEL_TIERS)) {
    const fix = selectNextFix({ threads: [thread({ model, effort: "medium" })] });
    assert.equal(fix.model, model);
  }
});
