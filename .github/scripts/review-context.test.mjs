import assert from "node:assert/strict";
import test from "node:test";

import { renderPreviousReview } from "./review-context.mjs";

const SHA = "b10a7cba5d82b1aca2c72dd35da006a0f4842cb9";

test("renderPreviousReview: names the previous head and the delta", () => {
  const out = renderPreviousReview({ threads: [] }, SHA);
  assert.match(out, /The previous review saw `b10a7cba5d82b1aca2c72dd35da006a0f4842cb9`/);
  assert.match(out, /`git diff b10a7cba5d82b1aca2c72dd35da006a0f4842cb9\.\.HEAD`/);
  assert.match(out, /It raised no findings\./);
});

test("renderPreviousReview: lists each finding with its status and reply, markers stripped", () => {
  const state = {
    threads: [
      {
        isResolved: true,
        marker: "agent-fixable",
        body: "Quote ignores holdings.\n\n<!-- pr-automation: agent-fixable model=gpt-6-sol effort=high -->",
        comments: [
          { body: "Quote ignores holdings." },
          {
            body: "**Fixed** using `gpt-6-sol` at `high` effort.\n\nApplied holdings in handleQuote.\n\nChanged files:\n- `a.go`\n- `b.go`\n\n<!-- pr-automation: fixer-attempts:1 -->",
          },
        ],
      },
      {
        isResolved: false,
        marker: "needs-human",
        body: "Pick a budget.\n\n<!-- pr-automation: needs-human -->",
        comments: [{ body: "Pick a budget." }],
      },
    ],
  };
  const out = renderPreviousReview(state, SHA);
  assert.match(out, /### Finding 1 \(agent-fixable, resolved by a fix round\)\n\nQuote ignores holdings\.\n/);
  assert.match(out, /Reply: \*\*Fixed\*\* using `gpt-6-sol` at `high` effort\.\n\nApplied holdings in handleQuote\./);
  assert.match(out, /### Finding 2 \(needs-human, open\)\n\nPick a budget\./);
  assert.doesNotMatch(out, /<!--/);
  assert.doesNotMatch(out, /Changed files/);
});

test("renderPreviousReview: skips threads that carry no finding marker", () => {
  const state = {
    threads: [{ isResolved: false, body: "A human's aside.", comments: [{ body: "A human's aside." }] }],
  };
  assert.match(renderPreviousReview(state, SHA), /It raised no findings\./);
});
