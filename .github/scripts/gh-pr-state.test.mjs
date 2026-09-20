import assert from "node:assert/strict";
import test from "node:test";

import { fetchAttempts } from "./gh-pr-state.mjs";

test("fetchAttempts: no marker present -> 0", () => {
  assert.equal(fetchAttempts([{ body: "just a regular comment" }]), 0);
});

test("fetchAttempts: a single marker -> that value", () => {
  const comments = [
    { body: "some other comment" },
    { body: "<!-- pr-automation: fixer-attempts:2 -->" },
  ];
  assert.equal(fetchAttempts(comments), 2);
});

test("fetchAttempts: several markers -> the highest wins", () => {
  const comments = [
    { body: "<!-- pr-automation: fixer-attempts:1 -->" },
    { body: "<!-- pr-automation: fixer-attempts:3 -->" },
    { body: "<!-- pr-automation: fixer-attempts:2 -->" },
  ];
  assert.equal(fetchAttempts(comments), 3);
});

test("fetchAttempts: missing or malformed bodies are skipped, not thrown on", () => {
  const comments = [
    {},
    { body: undefined },
    { body: null },
    { body: "<!-- pr-automation: fixer-attempts:not-a-number -->" },
    { body: "<!-- pr-automation: fixer-attempts:4 -->" },
  ];
  assert.equal(fetchAttempts(comments), 4);
});

test("fetchAttempts: empty list -> 0", () => {
  assert.equal(fetchAttempts([]), 0);
});
