import assert from "node:assert/strict";
import test from "node:test";

import { stripCodeFence } from "./strip-code-fence.mjs";

test("stripCodeFence: plain JSON passes through unchanged", () => {
  const input = '{"findings":[]}';
  assert.equal(stripCodeFence(input), input);
});

test("stripCodeFence: ```json fence is unwrapped", () => {
  const input = '```json\n{"findings":[]}\n```';
  assert.equal(stripCodeFence(input), '{"findings":[]}');
});

test("stripCodeFence: bare ``` fence is unwrapped", () => {
  const input = '```\n{"findings":[]}\n```';
  assert.equal(stripCodeFence(input), '{"findings":[]}');
});

test("stripCodeFence: surrounding whitespace is tolerated", () => {
  const input = '\n\n```json\n{"findings":[]}\n```\n\n';
  assert.equal(stripCodeFence(input), '{"findings":[]}');
});

test("stripCodeFence: multi-line payload inside fence is preserved", () => {
  const input = '```json\n{\n  "findings": []\n}\n```';
  assert.equal(stripCodeFence(input), '{\n  "findings": []\n}');
});

test("stripCodeFence: prose before a fence is left untouched", () => {
  const input = 'Here is the JSON:\n```json\n{"findings":[]}\n```';
  assert.equal(stripCodeFence(input), input);
});

test("stripCodeFence: unfenced non-JSON text is left untouched", () => {
  const input = "I could not complete the review.";
  assert.equal(stripCodeFence(input), input);
});
