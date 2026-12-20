import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { decideImplement } from "./implement-outcome.mjs";

const completed = { exitStatus: 0, hasCommits: true, clean: true };

test("a completed commit advances despite the unexplained #93 STOP tag", () => {
  const result = decideImplement({
    ...completed,
    transcript: "Committed cleanly.\n\nImplemented issue #93 end to end.\n\n<promise>STOP</promise>\n",
  });
  assert.equal(result.action, "advance");
  assert.match(result.reason, /ignored an unexplained STOP/);
});

test("an explicit blocker wins over a partial commit", () => {
  const result = decideImplement({
    ...completed,
    transcript: "Partial implementation committed.\n\nOUTCOME: blocked\nBLOCKER: Requires a product decision.\n",
  });
  assert.deepEqual(result, { action: "hand-back", reason: "Requires a product decision." });
});

test("a blocker without a reason still stops", () => {
  const result = decideImplement({ ...completed, transcript: "OUTCOME: blocked\n" });
  assert.equal(result.action, "hand-back");
  assert.match(result.reason, /without a reason/);
});

test("failed, empty, and dirty runs cannot advance", () => {
  for (const input of [
    { ...completed, exitStatus: 1 },
    { ...completed, hasCommits: false },
    { ...completed, clean: false },
  ]) {
    assert.equal(decideImplement({ ...input, transcript: "OUTCOME: complete\n" }).action, "hand-back");
  }
});

test("a clean completed run advances without relying on a report marker", () => {
  assert.equal(decideImplement({ ...completed, transcript: "Done.\n" }).action, "advance");
});

test("the final complete report supersedes an earlier blocker", () => {
  const transcript = "OUTCOME: blocked\nBLOCKER: A test was failing.\nFixed the test.\nOUTCOME: complete\n";
  assert.equal(decideImplement({ ...completed, transcript }).action, "advance");
});

test("a failed run that published no transcript is classified by its exit status", () => {
  const script = fileURLToPath(new URL("./implement-outcome.mjs", import.meta.url));
  const output = execFileSync(process.execPath, [script, "/nonexistent/implement-out.txt", "1", "false", "true"],
    { encoding: "utf8" });
  assert.deepEqual(JSON.parse(output), { action: "hand-back", reason: "implement agent exited non-zero (1)" });
});
