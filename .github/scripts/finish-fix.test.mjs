import assert from "node:assert/strict";
import test from "node:test";

import { buildReplyBody, spendMarker } from "./finish-fix.mjs";

const base = { model: "gpt-5.6-terra", effort: "high", attempts: 2 };

test("buildReplyBody: a fixed reply carries the agent's note", () => {
  const body = buildReplyBody({
    ...base,
    outcome: "fixed",
    note: "Added the 403 response to handleLogout's Swagger block.",
    files: ["internal/tradelog/web/auth.go"],
  });
  assert.match(body, /\*\*Fixed\*\* using `gpt-5\.6-terra` at `high` effort\./);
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
