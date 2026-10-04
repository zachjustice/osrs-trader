import assert from "node:assert/strict";
import test from "node:test";

import { checkBucketConclusion, parseCiFixRounds, parseGeneralFindings, parseReviewedShas } from "./gh-pr-state.mjs";
import { spendMarker } from "./finish-fix.mjs";

test("check buckets keep pending distinct from unknown failures", () => {
  assert.equal(checkBucketConclusion("pending"), null);
  assert.equal(checkBucketConclusion("pass"), "success");
  assert.equal(checkBucketConclusion("skipping"), "skipped");
  assert.equal(checkBucketConclusion("fail"), "failure");
  assert.equal(checkBucketConclusion("unknown"), "failure");
});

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
      body: "_(internal/tradelog/web/policy.go:54, outside the diff)_\n\nSome finding text\n\n<!-- pr-automation: agent-fixable model=gpt-6-luna effort=medium -->",
    }),
  ]);
  assert.equal(finding.marker, "agent-fixable");
  assert.equal(finding.model, "gpt-6-luna");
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

// The actual mechanism finish-fix.mjs uses to keep selectAllFixes from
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

// ---------------------------------------------------------------------------
// parseReviewedShas
//
// The local phase loop derives "has this head been reviewed yet?" from GitHub
// alone -- no state file -- so post-review-findings.mjs leaves a reviewed
// marker naming the exact sha it reviewed, and this reads them back. Without
// it a relaunch cannot tell "PR opened, never reviewed" from "reviewed, no
// findings", and would re-review on every pass.
// ---------------------------------------------------------------------------
test("parseReviewedShas: collects the sha from each reviewed marker", () => {
  const shas = parseReviewedShas([
    { body: "Reviewed `abc1234` via codex: no findings.\n\n<!-- pr-automation: reviewed sha=abc1234def -->" },
    { body: "Reviewed `999` via claude: 2 findings.\n\n<!-- pr-automation: reviewed sha=999888777 -->" },
  ]);
  assert.deepEqual(shas, ["abc1234def", "999888777"]);
});

test("parseReviewedShas: comments without the marker are ignored", () => {
  const shas = parseReviewedShas([
    { body: "A finding.\n\n<!-- pr-automation: agent-fixable model=gpt-5.6-terra effort=high -->" },
    { body: "<!-- pr-automation: fixer-attempts:2 -->" },
    { body: "Plain human comment mentioning sha=deadbeef" },
    {},
  ]);
  assert.deepEqual(shas, []);
});

// The reviewed marker must not look like a finding to the marker parser, or a
// review pass would count as an outstanding finding and block its own merge.
test("parseReviewedShas: a reviewed marker is not a finding", () => {
  const body = "Reviewed `abc` via codex: no findings.\n\n<!-- pr-automation: reviewed sha=abc -->";
  assert.deepEqual(parseGeneralFindings([{ id: "IC_1", body }]), []);
});

// ---------------------------------------------------------------------------
// parseCiFixRounds
//
// The CI-fix budget has to be durable for the same reason the reviewed marker
// does: ticket-afk.sh keeps no state file, so a budget held in a shell variable
// is reset by every relaunch and the "2 rounds" bound stops bounding anything.
// ---------------------------------------------------------------------------
test("parseCiFixRounds: no markers -> zero rounds spent", () => {
  assert.equal(parseCiFixRounds([{ body: "A normal comment" }, {}]), 0);
});

test("parseCiFixRounds: takes the highest round recorded", () => {
  const comments = [
    { body: "Chased red CI.\n\n<!-- pr-automation: ci-fix round=1 -->" },
    { body: "Chased red CI again.\n\n<!-- pr-automation: ci-fix round=2 -->" },
  ];
  assert.equal(parseCiFixRounds(comments), 2);
});

// Comment order is not guaranteed, and a re-post must not lower the count.
test("parseCiFixRounds: out-of-order and duplicate markers still give the maximum", () => {
  const comments = [
    { body: "<!-- pr-automation: ci-fix round=2 -->" },
    { body: "<!-- pr-automation: ci-fix round=1 -->" },
    { body: "<!-- pr-automation: ci-fix round=2 -->" },
  ];
  assert.equal(parseCiFixRounds(comments), 2);
});

test("parseCiFixRounds: a ci-fix marker is neither a finding nor a review record", () => {
  const comments = [{ id: "IC_1", body: "<!-- pr-automation: ci-fix round=1 -->" }];
  assert.deepEqual(parseGeneralFindings(comments), []);
  assert.deepEqual(parseReviewedShas(comments), []);
});
