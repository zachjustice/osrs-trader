import assert from "node:assert/strict";
import test from "node:test";

import {
  MAX_WAIT_SECONDS,
  MIN_WAIT_SECONDS,
  isUsageLimit,
  parseResetDelaySeconds,
} from "./parse-limit-reset.mjs";

// A fixed "now" so every expectation is an exact number of seconds.
const NOW = Date.parse("2026-09-26T12:00:00Z");

function delay(text) {
  return parseResetDelaySeconds(text, { now: NOW });
}

// ---------------------------------------------------------------------------
// isUsageLimit
//
// This is the predicate the driver must never get wrong in the "yes" direction
// on an ordinary failure (it would wait instead of handing back) and must
// never get wrong in the "no" direction on a real limit (it would burn the
// ticket by handing it to a human over a transient quota).
// ---------------------------------------------------------------------------

test("isUsageLimit: recognizes each engine's own limit message", () => {
  const messages = [
    "You've hit your usage limit. Try again at 2026-09-26T17:00:00Z",
    "Claude AI usage limit reached|1790000000",
    "5-hour limit reached ∙ resets 3pm",
    "Weekly limit reached",
    "Please purchase more credits to continue",
    "Upgrade to Pro to keep going",
    "stream error: rate limit exceeded",
    "Error: quota exceeded for this organization",
  ];
  for (const message of messages) {
    assert.equal(isUsageLimit(message), true, `not recognized: ${message}`);
  }
});

test("isUsageLimit: an ordinary agent failure is not a usage limit", () => {
  const messages = [
    "go vet ./...: exit status 2",
    "Error: ENOENT: no such file or directory",
    "panic: runtime error: invalid memory address",
    "The prompt file could not be read",
    "",
  ];
  for (const message of messages) {
    assert.equal(isUsageLimit(message), false, `falsely recognized: ${message}`);
  }
});

// The false positive that actually matters here: #94 is "Rotate refresh
// credentials and detect replay" and #6's tickets talk about request limits
// and quotas constantly. A transcript that discusses a limit must not read as
// a transcript that hit one.
test("isUsageLimit: prose about limits and quotas is not a limit event", () => {
  const messages = [
    "Added a test that the buy-limit quota is respected per Account.",
    "The handler returns 429 when the caller exceeds its rate limit budget.",
    "TODO: document the usage-limit fallback in docs/agents/pr-workflow.md",
  ];
  for (const message of messages) {
    assert.equal(isUsageLimit(message), false, `falsely recognized: ${message}`);
  }
});

// ---------------------------------------------------------------------------
// parseResetDelaySeconds
// ---------------------------------------------------------------------------

test("parseResetDelaySeconds: Claude's pipe-epoch form", () => {
  const resetAt = Math.floor(NOW / 1000) + 3600;
  assert.equal(delay(`Claude AI usage limit reached|${resetAt}`), 3600);
});

test("parseResetDelaySeconds: an epoch in milliseconds is understood too", () => {
  assert.equal(delay(`Claude AI usage limit reached|${NOW + 1800_000}`), 1800);
});

test("parseResetDelaySeconds: Codex's ISO-8601 reset timestamp", () => {
  assert.equal(delay("You've hit your usage limit. Try again at 2026-09-26T14:30:00Z"), 9000);
});

test("parseResetDelaySeconds: an ISO timestamp with an offset, not Z", () => {
  assert.equal(delay("resets at 2026-09-26T15:00:00+01:00"), 7200);
});

test("parseResetDelaySeconds: a relative duration in hours and minutes", () => {
  assert.equal(delay("Try again in 2 hours 15 minutes."), 8100);
  assert.equal(delay("try again in 45 minutes"), 2700);
  assert.equal(delay("retry in 3h"), 10800);
  assert.equal(delay("retry in 90m"), 5400);
  assert.equal(delay("try again in 1 hour"), 3600);
});

test("parseResetDelaySeconds: nothing parseable -> null, so the caller uses its own interval", () => {
  assert.equal(delay("You've hit your usage limit."), null);
  assert.equal(delay(""), null);
  assert.equal(delay("resets at some point"), null);
});

// A reset time already in the past (a stale transcript, a clock skew) must not
// produce a negative or zero sleep that spins the retry loop.
test("parseResetDelaySeconds: a past reset time is floored, never negative", () => {
  const past = Math.floor(NOW / 1000) - 7200;
  assert.equal(delay(`Claude AI usage limit reached|${past}`), MIN_WAIT_SECONDS);
  assert.equal(delay("Try again at 2026-09-26T11:00:00Z"), MIN_WAIT_SECONDS);
});

// A garbage far-future timestamp must not park the driver for a week.
test("parseResetDelaySeconds: an absurd reset time is capped", () => {
  assert.equal(delay("Try again at 2031-01-01T00:00:00Z"), MAX_WAIT_SECONDS);
  assert.equal(delay("try again in 400 hours"), MAX_WAIT_SECONDS);
});

// Both CLIs print progress while they work; the limit message is the last
// thing in the transcript, and an earlier stale one must not win.
test("parseResetDelaySeconds: the last reset time in the text wins", () => {
  const text = [
    "Claude AI usage limit reached|" + (Math.floor(NOW / 1000) + 600),
    "...retrying...",
    "Claude AI usage limit reached|" + (Math.floor(NOW / 1000) + 2400),
  ].join("\n");
  assert.equal(delay(text), 2400);
});

test("parseResetDelaySeconds: an absolute timestamp is preferred over a vaguer relative one", () => {
  const text = "try again in 5 minutes\nYour limit resets at 2026-09-26T13:00:00Z";
  assert.equal(delay(text), 3600);
});
