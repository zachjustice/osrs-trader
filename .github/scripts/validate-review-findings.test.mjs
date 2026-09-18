import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import { validate } from "./validate-review-findings.mjs";

const schema = JSON.parse(readFileSync(new URL("./review-findings.schema.json", import.meta.url)));

test("validate: zero findings, ciAssessment present -> passes", () => {
  const error = validate(schema, { ciAssessment: "green", findings: [] });
  assert.equal(error, null);
});

test("validate: needs-human finding without fixModel/fixEffort -> passes", () => {
  const error = validate(schema, {
    ciAssessment: "green",
    findings: [{ summary: "x", disposition: "needs-human" }],
  });
  assert.equal(error, null);
});

test("validate: agent-fixable finding with fixModel/fixEffort -> passes", () => {
  const error = validate(schema, {
    ciAssessment: "green",
    findings: [{ summary: "x", disposition: "agent-fixable", fixModel: "gpt-5.6-luna", fixEffort: "high" }],
  });
  assert.equal(error, null);
});

test("validate: agent-fixable finding missing fixModel -> fails", () => {
  const error = validate(schema, {
    ciAssessment: "green",
    findings: [{ summary: "x", disposition: "agent-fixable", fixEffort: "high" }],
  });
  assert.match(error, /fixModel/);
});

test("validate: missing top-level findings -> fails", () => {
  const error = validate(schema, { ciAssessment: "green" });
  assert.match(error, /findings/);
});

test("validate: unrecognized disposition -> fails", () => {
  const error = validate(schema, {
    ciAssessment: "green",
    findings: [{ summary: "x", disposition: "bogus" }],
  });
  assert.match(error, /disposition/);
});

test("validate: non-object payload -> fails", () => {
  const error = validate(schema, "not an object");
  assert.match(error, /object/);
});

test("validate: finding missing summary -> fails", () => {
  const error = validate(schema, {
    ciAssessment: "green",
    findings: [{ disposition: "needs-human" }],
  });
  assert.match(error, /summary/);
});
