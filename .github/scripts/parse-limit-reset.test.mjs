import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
    // `claude -p`'s actual wording, captured off ticket #87's real run: this
    // slipped past every earlier signature (no "usage limit", no "reached"),
    // which is what let a session limit reach hand_back instead of a wait.
    "You've hit your session limit · resets 9:30pm (America/New_York)",
    // Codex's wording off ticket #98's review run.
    "ERROR: Selected model is at capacity. Please try a different model.",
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
    // "session" is real domain vocabulary here (durable Browser sessions,
    // internal/tradelog/web/auth.go's session cap) and must not trip the new
    // signature on its own.
    "Added a test for the Account session cap in auth_test.go.",
    "Started a new session for the operator.",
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

// The session-limit form: "resets 9:30pm (America/New_York)". Ticket #87's
// real transcript. Each case picks a `now` close enough to the reset that
// MAX_WAIT_SECONDS's clamp can't mask a wrong answer.
test("parseResetDelaySeconds: the session-limit wall-clock form, with a named zone", () => {
  // 2026-09-26T23:00:00Z is 19:00 EDT; 21:30 EDT is 2.5h later, same evening.
  const now = Date.parse("2026-09-26T23:00:00Z");
  const text = "You've hit your session limit · resets 9:30pm (America/New_York)";
  assert.equal(parseResetDelaySeconds(text, { now }), 9000);
});

test("parseResetDelaySeconds: the wall-clock form rolls over to tomorrow once today's time has passed", () => {
  // 2026-09-27T03:00:00Z is 23:00 EDT on the 26th; "1am" already passed today,
  // so the next 1am EDT is tomorrow, 2 hours out -- not 22 hours short of it.
  const now = Date.parse("2026-09-27T03:00:00Z");
  assert.equal(parseResetDelaySeconds("resets 1am (America/New_York)", { now }), 7200);
});

test("parseResetDelaySeconds: the wall-clock form with no zone named uses the operator's own", (t) => {
  const originalTz = process.env.TZ;
  process.env.TZ = "America/Los_Angeles";
  t.after(() => {
    if (originalTz === undefined) delete process.env.TZ;
    else process.env.TZ = originalTz;
  });
  // 2026-09-27T03:00:00Z is 20:00 PDT on the 26th; "9pm" is 1 hour later.
  const now = Date.parse("2026-09-27T03:00:00Z");
  assert.equal(parseResetDelaySeconds("5-hour limit reached ∙ resets 9pm", { now }), 3600);
});

test("parseResetDelaySeconds: an unresolvable zone name falls back to null, not a throw", () => {
  const now = Date.parse("2026-09-26T23:00:00Z");
  assert.equal(
    parseResetDelaySeconds("resets 9:30pm (Nowhere/Imaginary)", { now }),
    null,
  );
});

// Codex's month-name form, observed on #123: "try again at Oct 3rd, 2026 9:22 PM".
test("parseResetDelaySeconds: codex's month-name date resolves in the named zone", () => {
  // 2026-10-03T21:22 EDT is 2026-10-04T01:22Z; 5 minutes before that.
  const now = Date.parse("2026-10-04T01:17:00Z");
  assert.equal(
    parseResetDelaySeconds("try again at Oct 3rd, 2026 9:22 PM (America/New_York)", { now }),
    300,
  );
});

test("parseResetDelaySeconds: the month-name date with no zone uses the operator's own", (t) => {
  const originalTz = process.env.TZ;
  process.env.TZ = "America/Los_Angeles";
  t.after(() => {
    if (originalTz === undefined) delete process.env.TZ;
    else process.env.TZ = originalTz;
  });
  // 21:22 PDT on Oct 3rd is 2026-10-04T04:22Z.
  const now = Date.parse("2026-10-04T04:12:00Z");
  assert.equal(parseResetDelaySeconds("try again at Oct 3rd, 2026 9:22 PM", { now }), 600);
});

test("parseResetDelaySeconds: month-name ordinals, optional comma, 12 AM and 12 PM", () => {
  const zone = " (UTC)";
  const at = (text, iso) =>
    parseResetDelaySeconds(text + zone, { now: Date.parse(iso) - 120_000 });
  assert.equal(at("at Nov 1st, 2026 3:00 PM", "2026-11-01T15:00:00Z"), 120);
  assert.equal(at("at Nov 2nd, 2026 3:00 PM", "2026-11-02T15:00:00Z"), 120);
  assert.equal(at("at Nov 4th 2026 3:00 PM", "2026-11-04T15:00:00Z"), 120);
  assert.equal(at("at November 4, 2026 12:00 AM", "2026-11-04T00:00:00Z"), 120);
  assert.equal(at("at Nov 4th, 2026 12:30 PM", "2026-11-04T12:30:00Z"), 120);
});

test("parseResetDelaySeconds: a far-future month-name date clamps", () => {
  assert.equal(
    parseResetDelaySeconds("try again at Oct 3rd, 2026 9:22 PM (UTC)", { now: NOW }),
    MAX_WAIT_SECONDS,
  );
});

test("parseResetDelaySeconds: an unparseable month-name date is null, not a throw", () => {
  assert.equal(parseResetDelaySeconds("at Oct 3rd, 2026 9:22 PM (Nowhere/Imaginary)", { now: NOW }), null);
  assert.equal(parseResetDelaySeconds("at Feb 31st, 2026 9:22 PM (UTC)", { now: NOW }), null);
});

// The CLI takes several files and prints the earliest known reset.
function cliDelay(...texts) {
  const dir = mkdtempSync(join(tmpdir(), "plr-"));
  const files = texts.map((text, i) => {
    const file = join(dir, `f${i}.txt`);
    writeFileSync(file, text);
    return file;
  });
  return execFileSync(
    process.execPath,
    [new URL("./parse-limit-reset.mjs", import.meta.url).pathname, "delay", ...files],
    { encoding: "utf8" },
  ).trim();
}

test("CLI delay: several files print the minimum of the parseable ones", () => {
  assert.equal(cliDelay("try again in 90 minutes", "try again in 30 minutes"), "1800");
});

test("CLI delay: an unparseable file is ignored, all unparseable prints nothing", () => {
  assert.equal(cliDelay("try again in 30 minutes", "no time here"), "1800");
  assert.equal(cliDelay("nothing", "nothing either"), "");
});
