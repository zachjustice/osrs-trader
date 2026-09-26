import assert from "node:assert/strict";
import test from "node:test";

import {
  ATTEMPT_CAP,
  LABEL_NEEDS_FIX,
  LABEL_READY_FOR_HUMAN,
  MODEL_TIERS,
  decideReview,
  roundModelEffort,
  selectAllFixes,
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

// ---------------------------------------------------------------------------
// selectAllFixes / roundModelEffort
//
// The local phase loop (ticket-afk.sh) batches a whole review round into one
// fix run, so it needs every unresolved agent-fixable thread at once rather
// than selectNextFix's single oldest one. Same guards, same normalization --
// only the cardinality differs.
// ---------------------------------------------------------------------------

test("selectAllFixes: returns every unresolved agent-fixable thread in thread order", () => {
  const fixes = selectAllFixes({
    threads: [
      thread({ id: "resolved", isResolved: true }),
      thread({ id: "human", marker: "needs-human" }),
      thread({ id: "first" }),
      thread({ id: "second" }),
    ],
  });
  assert.deepEqual(
    fixes.map((fix) => fix.threadId),
    ["first", "second"],
  );
});

test("selectAllFixes: its first entry is exactly what selectNextFix would pick", () => {
  const state = {
    threads: [
      thread({ id: "human", marker: "needs-human" }),
      thread({ id: "first", model: MODEL_TIERS.deep, effort: "xhigh" }),
      thread({ id: "second" }),
    ],
  };
  assert.deepEqual(selectAllFixes(state)[0], selectNextFix(state));
});

test("selectAllFixes: nothing fixable -> empty array, never null", () => {
  for (const threads of [[], [thread({ marker: "needs-human" })], [thread({ isResolved: true })]]) {
    assert.deepEqual(selectAllFixes({ threads }), []);
  }
});

test("selectAllFixes: fork, unpushable branch, and the attempt cap each yield nothing", () => {
  const threads = [thread({ id: "a" }), thread({ id: "b" })];
  assert.deepEqual(selectAllFixes({ threads, isFork: true }), []);
  assert.deepEqual(selectAllFixes({ threads, canPush: false }), []);
  assert.deepEqual(selectAllFixes({ threads, attempts: ATTEMPT_CAP }), []);
});

test("selectAllFixes: a general-comment finding is selected alongside review threads", () => {
  const fixes = selectAllFixes({
    threads: [thread({ id: "inline" }), generalCommentThread()],
  });
  assert.deepEqual(
    fixes.map((fix) => [fix.threadId, fix.isInline]),
    [
      ["inline", true],
      ["comment:IC_kwDOfinding1", false],
    ],
  );
});

test("selectAllFixes: every entry's model and effort is normalized, never the raw value", () => {
  const fixes = selectAllFixes({
    threads: [
      thread({ id: "bad-model", model: "$(rm -rf /)", effort: "high" }),
      thread({ id: "bad-effort", model: MODEL_TIERS.deep, effort: "ultra" }),
    ],
  });
  for (const fix of fixes) {
    assert.equal(fix.model, MODEL_TIERS.standard);
    assert.equal(fix.effort, "high");
  }
});

// The round, not the finding, is the unit: one agent run answers the whole
// round, so it must run at the deepest tier and highest effort any finding in
// the round asked for. Taking the minimum, or the first finding's tier, would
// silently downgrade a deep finding that happens to be listed second.
test("roundModelEffort: takes the deepest tier any finding names", () => {
  const { model } = roundModelEffort([
    { model: MODEL_TIERS.cheap, effort: "low" },
    { model: MODEL_TIERS.deep, effort: "low" },
    { model: MODEL_TIERS.standard, effort: "low" },
  ]);
  assert.equal(model, MODEL_TIERS.deep);
});

test("roundModelEffort: takes the highest effort any finding names, independent of tier", () => {
  const { model, effort } = roundModelEffort([
    { model: MODEL_TIERS.deep, effort: "low" },
    { model: MODEL_TIERS.cheap, effort: "xhigh" },
  ]);
  assert.equal(model, MODEL_TIERS.deep);
  assert.equal(effort, "xhigh");
});

test("roundModelEffort: a single finding round runs at exactly that finding's tier", () => {
  for (const model of Object.values(MODEL_TIERS)) {
    for (const effort of ["low", "medium", "high", "xhigh"]) {
      assert.deepEqual(roundModelEffort([{ model, effort }]), { model, effort });
    }
  }
});

test("roundModelEffort: an empty round falls back to the standard default", () => {
  assert.deepEqual(roundModelEffort([]), { model: MODEL_TIERS.standard, effort: "high" });
});

test("roundModelEffort: an unrecognized model or effort never wins the maximum", () => {
  const { model, effort } = roundModelEffort([
    { model: "gpt-9-omega", effort: "ultra" },
    { model: MODEL_TIERS.cheap, effort: "low" },
  ]);
  assert.equal(model, MODEL_TIERS.cheap);
  assert.equal(effort, "low");
});
