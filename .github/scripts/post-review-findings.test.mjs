import assert from "node:assert/strict";
import test from "node:test";

import { isUnresolvableLineError } from "./post-review-findings.mjs";

// Shape observed from a real `gh api` 422: the short diagnostic goes to
// stderr, the JSON body carrying the actual field name goes to stdout.
const REAL_STDERR = "gh: Validation Failed (HTTP 422)\n";
const REAL_STDOUT = JSON.stringify({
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

test("isUnresolvableLineError: real gh api 422 shape (stdout body + stderr diagnostic) -> true", () => {
  assert.equal(isUnresolvableLineError(REAL_STDOUT, REAL_STDERR), true);
});

test("isUnresolvableLineError: stderr diagnostic alone, no body -> false", () => {
  assert.equal(isUnresolvableLineError("", REAL_STDERR), false);
});

test("isUnresolvableLineError: unrelated gh failure -> false", () => {
  assert.equal(isUnresolvableLineError("", "gh: command not found"), false);
});

test("isUnresolvableLineError: a different validation field -> false", () => {
  const stdout = JSON.stringify({
    message: "Validation Failed",
    errors: [{ resource: "PullRequestReviewComment", field: "commit_id", message: "invalid" }],
  });
  assert.equal(isUnresolvableLineError(stdout, "gh: Validation Failed (HTTP 422)\n"), false);
});
