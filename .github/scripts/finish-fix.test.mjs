import assert from "node:assert/strict";
import test from "node:test";

import { buildReplyBody, runBatch, spendMarker } from "./finish-fix.mjs";

const base = { model: "gpt-5.6-terra", effort: "high", attempts: 2 };

test("buildReplyBody: a fixed reply carries the agent's note", () => {
  const body = buildReplyBody({
    ...base,
    outcome: "fixed",
    note: "Added the 403 response to handleLogout's Swagger block.",
    files: ["internal/tradelog/web/auth.go"],
  });
  assert.match(body, /\*\*Fixed\*\* using `gpt-5.6-terra` at `high` effort\./);
  assert.match(body, /Added the 403 response to handleLogout's Swagger block\./);
  assert.match(body, /- `internal\/tradelog\/web\/auth\.go`/);
});

test("buildReplyBody: a noteless fix still says what changed", () => {
  const body = buildReplyBody({
    ...base,
    outcome: "fixed",
    note: "",
    files: ["a.go", "b.go"],
  });
  assert.match(body, /Changed files:/);
  assert.match(body, /- `a\.go`/);
  assert.match(body, /- `b\.go`/);
});

test("buildReplyBody: a noteless fix with no file list says so explicitly", () => {
  const body = buildReplyBody({ ...base, outcome: "fixed", note: "  ", files: [] });
  assert.match(body, /_The agent reported no detail about the change\._/);
});

test("buildReplyBody: a failed reply explains and routes to a human", () => {
  const body = buildReplyBody({
    ...base,
    outcome: "failed",
    note: "go vet failed on the generated spec.",
  });
  assert.match(body, /\*\*Not fixed\*\*/);
  assert.match(body, /go vet failed on the generated spec\./);
  assert.match(body, /ready-for-human/);
});

test("buildReplyBody: a failed reply without a note falls back to a reason", () => {
  const body = buildReplyBody({ ...base, outcome: "failed" });
  assert.match(body, /The agent reported it could not fix this finding\./);
});

// The marker is what gh-pr-state.mjs reads back to enforce ATTEMPT_CAP, and
// it now lives in this reply instead of a standalone (visually empty) PR
// comment - so every reply must end with exactly one.
test("buildReplyBody: every reply ends with exactly one attempts marker", () => {
  for (const outcome of ["fixed", "failed"]) {
    const body = buildReplyBody({ ...base, outcome, attempts: 3 });
    assert.match(body, /<!-- pr-automation: fixer-attempts:3 -->$/);
    assert.equal(body.match(/fixer-attempts:/g).length, 1);
  }
});

// The reply must not look like a finding to gh-pr-state.mjs's marker parser,
// or the fixer's own reply could be mistaken for a fresh finding.
test("buildReplyBody: the reply carries no disposition marker", () => {
  const body = buildReplyBody({ ...base, outcome: "fixed", note: "x", files: ["a.go"] });
  assert.doesNotMatch(body, /agent-fixable|needs-human/);
});

// spendMarker is how finish-fix.mjs marks a general-comment finding (issue
// #66) handled - a review thread gets resolveReviewThread instead. Whatever
// this produces must stop gh-pr-state.mjs's parseGeneralFindings from
// treating the comment as an outstanding finding again.
test("spendMarker: replaces an agent-fixable marker with the spent form", () => {
  const body = spendMarker(
    "Fix this.\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->",
  );
  assert.match(body, /<!-- pr-automation: fixed -->$/);
  assert.doesNotMatch(body, /agent-fixable/);
});

test("spendMarker: replaces a needs-human marker with the spent form", () => {
  const body = spendMarker("Needs a human.\n\n<!-- pr-automation: needs-human -->");
  assert.match(body, /<!-- pr-automation: fixed -->$/);
  assert.doesNotMatch(body, /needs-human/);
});

test("spendMarker: everything but the marker itself is preserved", () => {
  const body = spendMarker("_(a.go:1, outside the diff)_\n\nSummary text.\n\n<!-- pr-automation: needs-human -->");
  assert.match(body, /^_\(a\.go:1, outside the diff\)_\n\nSummary text\./);
});

// ---------------------------------------------------------------------------
// runBatch
//
// The local phase loop (ticket-afk.sh) answers a whole review round with one
// agent run, so it finishes every finding in the round at once. The unit is the
// round: one attempt counter bump and one label/draft decision. Nothing
// dispatches a next step, because the driver is what runs the next phase.
// ---------------------------------------------------------------------------

function fakeDeps({
  threads = [],
  attempts = 0,
  labels = [],
  checks = [{ conclusion: "success" }],
  isDraft = false,
} = {}) {
  const calls = { replies: [], resolved: [], comments: [], spent: [], applied: [] };
  let gathered = 0;
  const deps = {
    calls,
    gatherState: () => {
      gathered += 1;
      return {
        isDraft,
        isFork: false,
        canPush: true,
        checks,
        labels,
        attempts,
        threads: threads.map((thread) => ({ ...thread })),
      };
    },
    gatherCount: () => gathered,
    replyInThread: (pr, threadId, body) => calls.replies.push({ pr, threadId, body }),
    resolveThread: (threadId) => calls.resolved.push(threadId),
    postComment: (pr, body) => calls.comments.push({ pr, body }),
    markGeneralCommentSpent: (id, body) => calls.spent.push({ id, body }),
    applyLabelsAndDraft: (pr, decision) => calls.applied.push({ pr, decision }),
  };
  return deps;
}

function finding(overrides = {}) {
  return {
    id: "thread-1",
    marker: "agent-fixable",
    isResolved: false,
    model: "gpt-5.6-terra",
    effort: "high",
    body: "Fix this.\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->",
    ...overrides,
  };
}

const batchArgs = {
  prNumber: "42",
  ownerRepo: "zachjustice/quality-flipping-algorithm",
  model: "gpt-5.6-terra",
  effort: "high",
};

test("runBatch: replies in and resolves every thread in the round", () => {
  const deps = fakeDeps({ threads: [finding({ id: "t1" }), finding({ id: "t2" })] });
  runBatch(
    {
      ...batchArgs,
      results: [
        { threadId: "t1", outcome: "fixed", note: "Renamed the helper." },
        { threadId: "t2", outcome: "fixed", note: "Added the missing error path." },
      ],
    },
    deps,
  );
  assert.deepEqual(deps.calls.replies.map((reply) => reply.threadId), ["t1", "t2"]);
  assert.deepEqual(deps.calls.resolved, ["t1", "t2"]);
  assert.match(deps.calls.replies[0].body, /Renamed the helper\./);
  assert.match(deps.calls.replies[1].body, /Added the missing error path\./);
});

// This is the invariant the batch exists for: a round is one attempt, however
// many findings it answered. Bumping per finding would burn ATTEMPT_CAP in a
// single round on a PR with five findings.
test("runBatch: a batch bumps the attempt counter exactly once", () => {
  const deps = fakeDeps({ threads: [finding({ id: "t1" }), finding({ id: "t2" }), finding({ id: "t3" })], attempts: 2 });
  const { attempts } = runBatch(
    {
      ...batchArgs,
      results: ["t1", "t2", "t3"].map((threadId) => ({ threadId, outcome: "fixed", note: "n" })),
    },
    deps,
  );
  assert.equal(attempts, 3);
  for (const reply of deps.calls.replies) {
    assert.match(reply.body, /<!-- pr-automation: fixer-attempts:3 -->$/);
  }
});

// gh-pr-state.mjs's fetchAttempts takes the max across comments, so three
// replies all carrying the same N read back as one bump, not three.
test("runBatch: every reply in the round carries the same attempt number", () => {
  const deps = fakeDeps({ threads: [finding({ id: "t1" }), finding({ id: "t2" })], attempts: 0 });
  runBatch(
    { ...batchArgs, results: [{ threadId: "t1", outcome: "fixed" }, { threadId: "t2", outcome: "fixed" }] },
    deps,
  );
  const markers = deps.calls.replies.map((reply) => reply.body.match(/fixer-attempts:(\d+)/)[1]);
  assert.deepEqual(markers, ["1", "1"]);
});

// The batch just ends: the driver derives the next phase from the PR itself. So a
// leftover finding must leave the PR labelled for another round and NOT cause any
// call beyond the replies and the label update.
test("runBatch: a leftover finding ends the round instead of re-dispatching", () => {
  const deps = fakeDeps({ threads: [finding({ id: "t1" }), finding({ id: "left-over" })] });
  const { decision } = runBatch(
    { ...batchArgs, results: [{ threadId: "t1", outcome: "fixed", note: "n" }] },
    deps,
  );
  assert.equal(decision.action, "label");
  assert.ok(decision.addLabels.includes("needs-fix"));
  assert.equal(deps.calls.applied.length, 1);
  // Exactly one reply, one resolve, one label update -- nothing else ran.
  assert.equal(deps.calls.replies.length, 1);
  assert.equal(deps.calls.resolved.length, 1);
  assert.equal(deps.calls.comments.length, 0);
  assert.equal(deps.calls.spent.length, 0);
});

test("runBatch: a general-comment finding is commented on and its marker spent, never resolved", () => {
  const generalId = "comment:IC_kwDOfinding1";
  const deps = fakeDeps({ threads: [finding({ id: generalId, isInline: false })] });
  runBatch({ ...batchArgs, results: [{ threadId: generalId, outcome: "fixed", note: "n" }] }, deps);
  assert.equal(deps.calls.comments.length, 1);
  assert.deepEqual(deps.calls.spent.map((entry) => entry.id), ["IC_kwDOfinding1"]);
  assert.deepEqual(deps.calls.resolved, []);
  assert.deepEqual(deps.calls.replies, []);
});

test("runBatch: a mixed round handles threads and general comments in one pass", () => {
  const deps = fakeDeps({
    threads: [finding({ id: "t1" }), finding({ id: "comment:IC_2", isInline: false })],
  });
  runBatch(
    {
      ...batchArgs,
      results: [
        { threadId: "t1", outcome: "fixed", note: "a" },
        { threadId: "comment:IC_2", outcome: "fixed", note: "b" },
      ],
    },
    deps,
  );
  assert.deepEqual(deps.calls.resolved, ["t1"]);
  assert.equal(deps.calls.comments.length, 1);
  assert.equal(deps.calls.applied.length, 1);
});

// One failed finding routes the whole PR to a human -- the round is the unit,
// and a partially fixed round is not a clean pass.
test("runBatch: a failed finding stays open and returns the PR to draft for a human", () => {
  const deps = fakeDeps({ threads: [finding({ id: "t1" }), finding({ id: "t2" })], labels: ["needs-fix"] });
  const { decision } = runBatch(
    {
      ...batchArgs,
      results: [
        { threadId: "t1", outcome: "fixed", note: "a" },
        { threadId: "t2", outcome: "failed", note: "needs a judgment call" },
      ],
    },
    deps,
  );
  assert.deepEqual(deps.calls.resolved, ["t1"]);
  assert.deepEqual(decision.addLabels, ["ready-for-human"]);
  assert.deepEqual(decision.removeLabels, ["needs-fix"]);
  assert.equal(decision.setDraft, true);
  assert.equal(decision.action, "label");
});

test("runBatch: a failed general-comment finding keeps its marker visible", () => {
  const generalId = "comment:IC_kwDOfinding1";
  const deps = fakeDeps({ threads: [finding({ id: generalId, isInline: false })] });
  const { decision } = runBatch(
    { ...batchArgs, results: [{ threadId: generalId, outcome: "failed", note: "cannot edit" }] },
    deps,
  );
  assert.equal(deps.calls.comments.length, 1);
  assert.deepEqual(deps.calls.spent, []);
  assert.equal(decision.setDraft, true);
  assert.deepEqual(decision.addLabels, ["ready-for-human"]);
});

test("runBatch: an unrecognized outcome is treated as failed, never as fixed", () => {
  const deps = fakeDeps({ threads: [finding({ id: "t1" })] });
  const { decision } = runBatch(
    { ...batchArgs, results: [{ threadId: "t1", outcome: "partially", note: "?" }] },
    deps,
  );
  assert.ok(decision.addLabels.includes("ready-for-human"));
  assert.match(deps.calls.replies[0].body, /\*\*Not fixed\*\*/);
});

test("runBatch: an all-fixed round that clears the PR reaches the merge decision", () => {
  const deps = fakeDeps({ threads: [], labels: ["needs-fix"] });
  const { decision } = runBatch(
    { ...batchArgs, results: [{ threadId: "t1", outcome: "fixed", note: "a" }] },
    deps,
  );
  assert.equal(decision.action, "merge");
  assert.deepEqual(decision.removeLabels, ["needs-fix"]);
});

// The ticket loop's own case: the fix round pushed a new head onto a draft, so
// the head is unreviewed and its only run is a draft run. Clearing every
// finding must leave it a draft for the re-review, not mark it ready.
test("runBatch: clearing a round on a draft whose new head has no verdict never marks it ready", () => {
  const deps = fakeDeps({
    threads: [],
    labels: ["needs-fix"],
    isDraft: true,
    checks: [{ name: "PR CI", conclusion: null }],
  });
  const { decision } = runBatch(
    { ...batchArgs, results: [{ threadId: "t1", outcome: "fixed", note: "a" }] },
    deps,
  );
  assert.notEqual(decision.action, "merge");
  assert.equal(deps.calls.applied[0].decision.setDraft, null);
  assert.deepEqual(decision.removeLabels, ["needs-fix"]);
});

test("runBatch: an empty round posts nothing, applies nothing, and bumps nothing", () => {
  const deps = fakeDeps({ threads: [finding()] });
  assert.equal(runBatch({ ...batchArgs, results: [] }, deps), null);
  assert.deepEqual(deps.calls.replies, []);
  assert.deepEqual(deps.calls.applied, []);
  assert.equal(deps.gatherCount(), 0);
});

test("runBatch: a round-wide file list rides along, and a per-finding one overrides it", () => {
  const deps = fakeDeps({ threads: [finding({ id: "t1" }), finding({ id: "t2" })] });
  runBatch(
    {
      ...batchArgs,
      files: ["round.go"],
      results: [
        { threadId: "t1", outcome: "fixed" },
        { threadId: "t2", outcome: "fixed", files: ["own.go"] },
      ],
    },
    deps,
  );
  assert.match(deps.calls.replies[0].body, /- `round\.go`/);
  assert.match(deps.calls.replies[1].body, /- `own\.go`/);
  assert.doesNotMatch(deps.calls.replies[1].body, /round\.go/);
});
