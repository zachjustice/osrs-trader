import assert from "node:assert/strict";
import test from "node:test";

import { parseRoundOutcomes } from "./parse-round-outcomes.mjs";

const IDS = ["thread-a", "thread-b"];

function report(entries) {
  return `Did the work.\n\nOUTCOMES:\n${JSON.stringify(entries, null, 2)}\n`;
}

test("parseRoundOutcomes: reads one entry per finding, in selection order", () => {
  const outcomes = parseRoundOutcomes(
    report([
      { threadId: "thread-b", outcome: "fixed", note: "second" },
      { threadId: "thread-a", outcome: "fixed", note: "first" },
    ]),
    IDS,
  );
  assert.deepEqual(
    outcomes.map((entry) => [entry.threadId, entry.outcome, entry.note]),
    [
      ["thread-a", "fixed", "first"],
      ["thread-b", "fixed", "second"],
    ],
  );
});

test("parseRoundOutcomes: a fenced OUTCOMES block is read too", () => {
  const transcript =
    'Summary.\n\nOUTCOMES:\n```json\n[{"threadId":"thread-a","outcome":"fixed","note":"a"},' +
    '{"threadId":"thread-b","outcome":"fixed","note":"b"}]\n```\n';
  const outcomes = parseRoundOutcomes(transcript, IDS);
  assert.deepEqual(outcomes.map((entry) => entry.outcome), ["fixed", "fixed"]);
});

// PR #218: a note naming `panels[name].path` ended the old lazy match at the
// first `]`, the block failed to parse, and a finished fix was routed to a human.
test("parseRoundOutcomes: brackets inside a note do not end the block", () => {
  const outcomes = parseRoundOutcomes(
    report([
      { threadId: "thread-a", outcome: "fixed", note: "keep data when panels[name].path === round[name].path" },
      { threadId: "thread-b", outcome: "fixed", note: "see [the doc] and [x]" },
    ]) + "\nTrailing prose with [brackets] of its own.\n",
    IDS,
  );
  assert.deepEqual(outcomes.map((entry) => entry.outcome), ["fixed", "fixed"]);
  assert.equal(outcomes[0].note, "keep data when panels[name].path === round[name].path");
});

// The whole point of defaulting rather than erroring: a finding the agent
// silently dropped must land on a human, not be quietly resolved as fixed and
// not crash the driver mid-round.
test("parseRoundOutcomes: a finding the report never mentions defaults to failed", () => {
  const outcomes = parseRoundOutcomes(report([{ threadId: "thread-a", outcome: "fixed", note: "a" }]), IDS);
  assert.equal(outcomes.length, 2);
  assert.equal(outcomes[1].threadId, "thread-b");
  assert.equal(outcomes[1].outcome, "failed");
  assert.match(outcomes[1].note, /did not cover/i);
});

test("parseRoundOutcomes: no OUTCOMES block at all -> every finding failed", () => {
  for (const transcript of ["", "I could not run the tests.", "OUTCOMES: not json"]) {
    const outcomes = parseRoundOutcomes(transcript, IDS);
    assert.deepEqual(outcomes.map((entry) => entry.outcome), ["failed", "failed"]);
  }
});

// Fail safe, exactly as gh-pr-state.mjs's marker parsing and finish-fix.mjs's
// isFixed do: only the literal "fixed" is fixed.
test("parseRoundOutcomes: anything but the literal 'fixed' is failed", () => {
  for (const outcome of ["Fixed", "FIXED", "fixed (mostly)", "partial", "", undefined, true]) {
    const [entry] = parseRoundOutcomes(report([{ threadId: "thread-a", outcome, note: "n" }]), ["thread-a"]);
    assert.equal(entry.outcome, "failed", `outcome ${JSON.stringify(outcome)} must not count as fixed`);
  }
});

test("parseRoundOutcomes: an entry for a thread that was not in the round is dropped", () => {
  const outcomes = parseRoundOutcomes(
    report([
      { threadId: "thread-a", outcome: "fixed", note: "a" },
      { threadId: "thread-b", outcome: "fixed", note: "b" },
      { threadId: "some-other-thread", outcome: "fixed", note: "not ours" },
    ]),
    IDS,
  );
  assert.deepEqual(outcomes.map((entry) => entry.threadId), IDS);
});

// An agent that reports, retries, and reports again leaves two blocks; the last
// one is the one that describes the state it actually left behind.
test("parseRoundOutcomes: the last OUTCOMES block wins", () => {
  const transcript = [
    report([{ threadId: "thread-a", outcome: "failed", note: "first try" }]),
    "Retrying.",
    report([{ threadId: "thread-a", outcome: "fixed", note: "second try" }]),
  ].join("\n");
  const [entry] = parseRoundOutcomes(transcript, ["thread-a"]);
  assert.equal(entry.outcome, "fixed");
  assert.equal(entry.note, "second try");
});

test("parseRoundOutcomes: a missing note is tolerated, never undefined in the output", () => {
  const [entry] = parseRoundOutcomes(report([{ threadId: "thread-a", outcome: "fixed" }]), ["thread-a"]);
  assert.equal(typeof entry.note, "string");
});

test("parseRoundOutcomes: a note is collapsed to one line, as the reply expects", () => {
  const [entry] = parseRoundOutcomes(
    report([{ threadId: "thread-a", outcome: "fixed", note: "line one\nline two" }]),
    ["thread-a"],
  );
  assert.equal(entry.note, "line one line two");
});

test("parseRoundOutcomes: an empty round yields an empty array", () => {
  assert.deepEqual(parseRoundOutcomes(report([]), []), []);
});
