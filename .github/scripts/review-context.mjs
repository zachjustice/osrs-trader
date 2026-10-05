// Renders the "Previous review" section ticket-afk.sh appends to a follow-up
// review's prompt (pr-review.md's "Scope"): the head the previous review saw,
// and every finding raised on the PR so far with the fix round's reply to it.
// Reads gh-pr-state.mjs's output; the driver checks that the previous head is
// an ancestor of HEAD before calling this, so the delta it names is a real one.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const MARKER_RE = /<!--[\s\S]*?-->/g;
// finish-fix.mjs lists the whole PR's files under every reply, not the round's;
// the delta is the accurate record of what changed.
const CHANGED_FILES_RE = /\n+Changed files:[\s\S]*$/;

function clean(body = "") {
  return body.replace(MARKER_RE, "").replace(CHANGED_FILES_RE, "").trim();
}

/**
 * @param {{threads?: {isResolved: boolean, marker?: string, body?: string,
 *   comments?: {body?: string}[]}[]}} state - gh-pr-state.mjs's output.
 * @param {string} previousSha - the head the previous review saw.
 * @returns {string} markdown
 */
export function renderPreviousReview(state, previousSha) {
  const findings = (state.threads ?? []).filter((thread) => thread.marker);
  const lines = [
    "## Previous review",
    "",
    `The previous review saw \`${previousSha}\`. The change set since is`,
    `\`git diff ${previousSha}..HEAD\`.`,
    "",
  ];
  if (findings.length === 0) {
    lines.push("It raised no findings.");
    return `${lines.join("\n")}\n`;
  }
  lines.push("Findings raised on this PR so far:");
  findings.forEach((thread, index) => {
    const status = thread.isResolved ? "resolved by a fix round" : "open";
    lines.push("", `### Finding ${index + 1} (${thread.marker}, ${status})`, "", clean(thread.body));
    const replies = (thread.comments ?? []).slice(1).map((c) => clean(c.body)).filter(Boolean);
    if (replies.length > 0) lines.push("", `Reply: ${replies.join("\n\n")}`);
  });
  return `${lines.join("\n")}\n`;
}

function main() {
  const [, , statePath, previousSha] = process.argv;
  if (!statePath || !previousSha) {
    throw new Error("usage: node review-context.mjs <state-file> <previous-sha>");
  }
  const state = JSON.parse(readFileSync(statePath, "utf8"));
  process.stdout.write(renderPreviousReview(state, previousSha));
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
