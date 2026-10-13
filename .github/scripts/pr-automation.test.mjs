import assert from "node:assert/strict";
import test from "node:test";

import {
  ATTEMPT_CAP,
  LABEL_NEEDS_FIX,
  LABEL_READY_FOR_HUMAN,
  MODEL_TIERS,
  decideReview,
  humanHold,
  roundModelEffort,
  selectAllFixes,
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

// A green run on a draft's head predates the PR going back to draft. Marking
// it ready again starts the run that counts, and that is derive-phase's ready
// phase, never this decision.
test("decideReview: green CI, no findings, currently draft -> neither merge nor mark ready", () => {
  const decision = decideReview({ isDraft: true, checks: [{ conclusion: "success" }] });
  assert.notEqual(decision.action, "merge");
  assert.equal(decision.setDraft, null);
});

test("decideReview: pending check -> no-op, never merge", () => {
  const decision = decideReview({ isDraft: false, checks: [{ conclusion: null }] });
  assert.equal(decision.action, "noop");
  assert.equal(decision.setDraft, null);
});

// gh-pr-state.mjs reports a head without a verdict (no run, or a draft run) as
// one pending entry. finish-fix.mjs executes this decision right after a fix
// push, on a head nobody has reviewed: it must neither merge nor un-draft there.
test("decideReview: no verdict never merges and never marks the PR ready", () => {
  const noVerdict = [{ name: "PR CI", conclusion: null }];
  for (const isDraft of [true, false]) {
    for (const labels of [[], [LABEL_NEEDS_FIX]]) {
      for (const threads of [[], [thread({ isResolved: true })]]) {
        const decision = decideReview({ isDraft, checks: noVerdict, labels, threads });
        assert.notEqual(decision.action, "merge");
        assert.equal(decision.setDraft, null);
      }
    }
  }
});

// Under drafts CI has no verdict for the whole review/fix loop. The review
// phase's bookkeeping still has to label a human-judgment finding then, or the
// PR would be marked ready, spend a CI run, and only be held after it.
test("decideReview: findings are labelled while CI has no verdict", () => {
  const noVerdict = [{ name: "PR CI", conclusion: null }];
  const human = decideReview({ isDraft: true, checks: noVerdict, threads: [thread({ marker: "needs-human" })] });
  assert.deepEqual(human.addLabels, [LABEL_READY_FOR_HUMAN]);
  assert.equal(human.action, "label");

  const fixable = decideReview({ isDraft: false, checks: noVerdict, threads: [thread()] });
  assert.deepEqual(fixable.addLabels, [LABEL_NEEDS_FIX]);
  assert.equal(fixable.setDraft, true);
});

test("decideReview: a fix round that clears its findings drops needs-fix while CI has no verdict", () => {
  const decision = decideReview({
    isDraft: true,
    checks: [{ name: "PR CI", conclusion: null }],
    labels: [LABEL_NEEDS_FIX],
    threads: [thread({ isResolved: true })],
  });
  assert.deepEqual(decision.removeLabels, [LABEL_NEEDS_FIX]);
  assert.equal(decision.setDraft, null);
});

// apply-pr-decision.mjs no longer has a way to mark a PR ready, so this is the
// whole of "nothing that executes decideReview starts a CI run".
test("decideReview: setDraft is only ever true or null", () => {
  const checkSets = [[], [{ conclusion: null }], [{ conclusion: "success" }], [{ conclusion: "failure" }]];
  const threadSets = [[], [thread()], [thread({ marker: "needs-human" })], [thread({ isResolved: true })]];
  for (const isDraft of [true, false]) {
    for (const checks of checkSets) {
      for (const threads of threadSets) {
        for (const extra of [{}, { isFork: true }, { canPush: false }, { attempts: ATTEMPT_CAP }, { reviewFailed: true }]) {
          const { setDraft } = decideReview({ isDraft, checks, threads, ...extra });
          assert.ok(setDraft === true || setDraft === null, `setDraft ${setDraft}`);
        }
      }
    }
  }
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
    isDraft: false,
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

test("decideReview: fixer finishing with no findings left -> remove needs-fix, stay draft for re-review", () => {
  const decision = decideReview({
    isDraft: true,
    checks: [{ conclusion: "success" }],
    labels: [LABEL_NEEDS_FIX],
    threads: [],
  });
  assert.equal(decision.action, "label");
  assert.deepEqual(decision.removeLabels, [LABEL_NEEDS_FIX]);
  assert.equal(decision.setDraft, null);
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
// threads. decideReview and selectAllFixes must treat them exactly like a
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

// ---------------------------------------------------------------------------
// humanHold
//
// derive-phase.mjs asks this before marking a draft ready, so it must agree
// with decideReview on what goes to a human, without reading CI.
// ---------------------------------------------------------------------------

test("humanHold: every reason decideReview routes to a human holds, whatever CI says", () => {
  const held = [
    { isFork: true },
    { canPush: false },
    { attempts: ATTEMPT_CAP },
    { reviewFailed: true },
    { threads: [thread({ marker: "needs-human" })] },
    { threads: [generalCommentThread({ marker: "needs-human" })] },
    { threads: [thread({ marker: undefined })] },
    { threads: [thread(), thread({ id: "t2", marker: "needs-human" })] },
  ];
  for (const state of held) {
    for (const checks of [[{ conclusion: null }], [{ conclusion: "success" }]]) {
      assert.ok(humanHold({ ...state, checks }), JSON.stringify(state));
      assert.ok(decideReview({ isDraft: true, ...state, checks }).addLabels.includes(LABEL_READY_FOR_HUMAN));
    }
  }
});

test("humanHold: agent-fixable or resolved findings and red CI are not a human's", () => {
  for (const state of [
    {},
    { threads: [thread()] },
    { threads: [thread({ marker: "needs-human", isResolved: true })] },
    { checks: [{ conclusion: "failure" }] },
    { attempts: ATTEMPT_CAP - 1 },
  ]) {
    assert.equal(humanHold(state), null, JSON.stringify(state));
  }
});

// ---------------------------------------------------------------------------
// selectAllFixes / roundModelEffort
//
// The local phase loop (ticket-afk.sh) batches a whole review round into one
// fix run, so it needs every unresolved agent-fixable thread at once.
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
  const cases = [
    { model: undefined, effort: "high" },
    { model: "gpt-4-turbo", effort: "high" },
    { model: MODEL_TIERS.cheap, effort: "max" },
    { model: MODEL_TIERS.cheap, effort: "ultra" },
    { model: "$(rm -rf /)", effort: "high" },
  ];
  for (const { model, effort } of cases) {
    const [fix] = selectAllFixes({ threads: [thread({ model, effort })] });
    assert.equal(fix.model, MODEL_TIERS.standard);
    assert.equal(fix.effort, "high");
  }
});

test("selectAllFixes: a marker naming an allowlisted model and effort is returned unchanged", () => {
  const [fix] = selectAllFixes({
    threads: [thread({ model: MODEL_TIERS.deep, effort: "xhigh" })],
  });
  assert.equal(fix.model, MODEL_TIERS.deep);
  assert.equal(fix.effort, "xhigh");
});

test("selectAllFixes: each tier's model reaches the returned entry verbatim", () => {
  for (const model of Object.values(MODEL_TIERS)) {
    const [fix] = selectAllFixes({ threads: [thread({ model, effort: "medium" })] });
    assert.equal(fix.model, model);
  }
});

test("selectAllFixes: unknown or malformed marker text is treated as human-judgment, never fixable", () => {
  for (const marker of [undefined, "", "AGENT-FIXABLE", "agent_fixable", "fixable"]) {
    assert.deepEqual(
      selectAllFixes({ threads: [thread({ marker })] }),
      [],
      `marker ${JSON.stringify(marker)} must not be selected`,
    );
  }
});

test("selectAllFixes: a needs-human marker carrying a model is still never selected", () => {
  assert.deepEqual(
    selectAllFixes({ threads: [thread({ marker: "needs-human", model: MODEL_TIERS.deep })] }),
    [],
  );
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
