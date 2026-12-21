import assert from "node:assert/strict";
import test from "node:test";

import { buildReviewedComment, isTransientGhError, isUnresolvableAnchorError } from "./post-review-findings.mjs";

// Shape observed from a real `gh api` 422: the short diagnostic goes to
// stderr, the JSON body carrying the actual field name goes to stdout.
const REAL_STDERR = "gh: Validation Failed (HTTP 422)\n";
const LINE_STDOUT = JSON.stringify({
  message: "Validation Failed",
  errors: [
    {
      resource: "PullRequestReviewComment",
      code: "custom",
      field: "pull_request_review_thread.line",
      message: "could not be resolved",
    },
  ],
  documentation_url: "https://docs.github.com/rest/pulls/comments#create-a-review-comment-for-a-pull-request",
  status: "422",
});

test("isUnresolvableAnchorError: real gh api 422 shape (stdout body + stderr diagnostic) -> true", () => {
  assert.equal(isUnresolvableAnchorError(LINE_STDOUT, REAL_STDERR), true);
});

// The other half of the same failure: PR #114's third finding cited
// internal/journal/revocation.go, a file that PR did not touch at all, and
// GitHub rejected the PATH rather than the line. Recognizing only the `.line`
// field turned that routine reviewer miss into a crashed review phase and a
// ticket handed back to a human.
const PATH_STDOUT = JSON.stringify({
  message: "Validation Failed",
  errors: [
    {
      resource: "PullRequestReviewComment",
      code: "invalid",
      field: "pull_request_review_thread.path",
      message: "could not be resolved",
    },
  ],
  documentation_url: "https://docs.github.com/rest/pulls/comments#create-a-review-comment-for-a-pull-request",
  status: "422",
});

test("isUnresolvableAnchorError: a file outside the diff rejects the path, not the line -> true", () => {
  assert.equal(isUnresolvableAnchorError(PATH_STDOUT, REAL_STDERR), true);
});

test("isUnresolvableAnchorError: stderr diagnostic alone, no body -> false", () => {
  assert.equal(isUnresolvableAnchorError("", REAL_STDERR), false);
});

test("isUnresolvableAnchorError: unrelated gh failure -> false", () => {
  assert.equal(isUnresolvableAnchorError("", "gh: command not found"), false);
});

test("isUnresolvableAnchorError: a different validation field -> false", () => {
  const stdout = JSON.stringify({
    message: "Validation Failed",
    errors: [{ resource: "PullRequestReviewComment", field: "commit_id", message: "invalid" }],
  });
  assert.equal(isUnresolvableAnchorError(stdout, "gh: Validation Failed (HTTP 422)\n"), false);
});

// ---------------------------------------------------------------------------
// buildReviewedComment
//
// The durable "this head was reviewed" record the local phase loop reads back
// (gh-pr-state.mjs's parseReviewedShas). It is a visible comment rather than a
// bare HTML comment because a body that is nothing but a marker renders as an
// empty box on the PR -- the same reason the fixer-attempts marker rides in
// the fixer's reply.
// ---------------------------------------------------------------------------
test("buildReviewedComment: names the sha, the provider, and the finding count", () => {
  const body = buildReviewedComment({ sha: "abc1234def5678", provider: "codex gpt-6-sol", count: 2 });
  assert.match(body, /abc1234/);
  assert.match(body, /codex gpt-6-sol/);
  assert.match(body, /2 findings/);
  assert.match(body, /<!-- pr-automation: reviewed sha=abc1234def5678 -->$/);
});

test("buildReviewedComment: a clean pass says so rather than '0 findings'", () => {
  const body = buildReviewedComment({ sha: "abc", provider: "codex gpt-6-sol", count: 0 });
  assert.match(body, /no findings/);
});

test("buildReviewedComment: one finding is singular", () => {
  assert.match(buildReviewedComment({ sha: "abc", provider: "p", count: 1 }), /1 finding\b/);
});

// The marker is the phase loop's whole memory of the review phase, so exactly
// one must be present and the comment must not also read as a finding.
test("buildReviewedComment: exactly one marker, and never a disposition marker", () => {
  const body = buildReviewedComment({ sha: "abc", provider: "p", count: 3 });
  assert.equal(body.match(/pr-automation: reviewed/g).length, 1);
  assert.doesNotMatch(body, /agent-fixable|needs-human/);
});

test("buildReviewedComment: an unknown provider still produces a usable record", () => {
  const body = buildReviewedComment({ sha: "abc", count: 0 });
  assert.match(body, /<!-- pr-automation: reviewed sha=abc -->$/);
});

// From the PR #389 run that handed #381 back over one network blip.
test("isTransientGhError: a TLS handshake timeout is retried", () => {
  const stderr =
    'Post "https://api.github.com/repos/zachjustice/quality-flipping-algorithm/pulls/389/comments": net/http: TLS handshake timeout\n';
  assert.equal(isTransientGhError("", stderr), true);
});

test("isTransientGhError: a GitHub 5xx is retried", () => {
  assert.equal(isTransientGhError("", "gh: Server Error (HTTP 502)\n"), true);
});

test("isTransientGhError: a 422 answers the same every time, so it is not retried", () => {
  assert.equal(isTransientGhError(LINE_STDOUT, REAL_STDERR), false);
});
