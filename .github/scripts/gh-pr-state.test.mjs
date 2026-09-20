import assert from "node:assert/strict";
import test from "node:test";

import { parseGeneralFindings } from "./gh-pr-state.mjs";
import { spendMarker } from "./finish-fix.mjs";

// post-review-findings.mjs's two fallback paths (issue #66): a finding with
// no file/line, and the 422-outside-the-diff fallback. Both land as plain
// top-level PR comments ending in exactly the marker postFinding renders.
function comment(overrides = {}) {
  return { id: "IC_kwDOfinding1", body: "Some finding text\n\n<!-- pr-automation: needs-human -->", ...overrides };
}

test("parseGeneralFindings: a needs-human general comment becomes a synthetic unresolved thread", () => {
  const [finding] = parseGeneralFindings([comment()]);
  assert.equal(finding.id, "comment:IC_kwDOfinding1");
  assert.equal(finding.isResolved, false);
  assert.equal(finding.marker, "needs-human");
  assert.equal(finding.isInline, false);
});

test("parseGeneralFindings: an agent-fixable general comment carries model/effort", () => {
  const [finding] = parseGeneralFindings([
    comment({ body: "Fix this\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->" }),
  ]);
  assert.equal(finding.marker, "agent-fixable");
  assert.equal(finding.model, "gpt-5.6-terra");
  assert.equal(finding.effort, "high");
});

test("parseGeneralFindings: the outside-the-diff fallback prefix doesn't stop marker parsing", () => {
  const [finding] = parseGeneralFindings([
    comment({
      body: "_(internal/tradelog/web/policy.go:54, outside the diff)_\n\nSome finding text\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-luna effort=medium -->",
    }),
  ]);
  assert.equal(finding.marker, "agent-fixable");
  assert.equal(finding.model, "gpt-5.6-luna");
});

test("parseGeneralFindings: comments without a marker are ignored", () => {
  const findings = parseGeneralFindings([comment({ body: "Just a comment, no marker." })]);
  assert.deepEqual(findings, []);
});

test("parseGeneralFindings: the fixer's own attempts-marker reply is not mistaken for a finding", () => {
  const findings = parseGeneralFindings([comment({ body: "<!-- pr-automation: fixer-attempts:1 -->" })]);
  assert.deepEqual(findings, []);
});

test("parseGeneralFindings: a spent finding (marker already replaced) is not re-ingested", () => {
  const findings = parseGeneralFindings([
    comment({ body: "Fix this\n\n<!-- pr-automation: fixed -->" }),
  ]);
  assert.deepEqual(findings, []);
});

// The actual mechanism finish-fix.mjs uses to keep selectNextFix from
// re-picking a fixed general-comment finding (issue #66's acceptance
// bullet: "not re-selected afterwards"): spend the marker with
// finish-fix.mjs's spendMarker, then re-run parseGeneralFindings on the
// mutated comment the way gh-pr-state.mjs would on the next run.
test("parseGeneralFindings: a finding disappears once finish-fix.mjs's spendMarker has run on it", () => {
  const original = comment({
    body: "Fix this\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->",
  });
  assert.equal(parseGeneralFindings([original]).length, 1);

  const spent = { ...original, body: spendMarker(original.body) };
  assert.deepEqual(parseGeneralFindings([spent]), []);
});

test("parseGeneralFindings: the reviewer's summary comment is not mistaken for a finding", () => {
  const findings = parseGeneralFindings([
    comment({ body: "CI is green and no findings remain; merging.\n\n<!-- pr-automation: summary -->" }),
  ]);
  assert.deepEqual(findings, []);
});
