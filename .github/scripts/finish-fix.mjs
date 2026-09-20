// Finishes one pr-fixer.yml run: replies to the finding, resolves its
// thread, bumps the attempt counter, then either re-dispatches the fixer
// (more agent-fixable findings remain) or updates labels/draft and stops.
// The fixer never merges and never touches ready-for-human on its own
// initiative (story 21) - decideReview computes the label/draft outcome the
// same way it would for pr-reviewer, and a failed fix only ever adds
// ready-for-human on top of that, never removes it.
//
// The reply is posted as a reply *in the finding's own review thread*, not as
// a top-level PR comment: "Fixed using <model>" is only meaningful next to
// the finding it answers. The fixer-attempts marker rides along in that same
// reply rather than being posted on its own, because a comment whose whole
// body is an HTML comment renders as an empty box on the PR.
import { execFileSync } from "node:child_process";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

import { applyLabelsAndDraft } from "./apply-pr-decision.mjs";
import { GENERAL_COMMENT_ID_PREFIX, MARKER_RE, gatherState } from "./gh-pr-state.mjs";
import { LABEL_READY_FOR_HUMAN, decideReview, selectNextFix } from "./pr-automation.mjs";

function gh(args) {
  execFileSync("gh", args, { stdio: "inherit" });
}

function ghGraphql(args) {
  execFileSync("gh", ["api", "graphql", ...args], { stdio: "inherit" });
}

function resolveThread(threadId) {
  execFileSync(
    "gh",
    [
      "api",
      "graphql",
      "-f",
      "query=mutation($id: ID!) { resolveReviewThread(input: { threadId: $id }) { thread { id } } }",
      "-f",
      `id=${threadId}`,
    ],
    { stdio: "inherit" },
  );
}

// A general-comment finding (gh-pr-state.mjs's parseGeneralFindings; issue
// #66) has no thread and so nothing resolveReviewThread can resolve. It's
// marked handled by editing its own marker to a spent form instead - which
// keeps parseGeneralFindings/selectNextFix's parseMarker-based scan from
// picking it a second time, without needing a distinct "resolved" concept
// for general comments.
export function spendMarker(body) {
  return body.replace(MARKER_RE, "<!-- pr-automation: fixed -->");
}

function markGeneralCommentSpent(commentGraphqlId, body) {
  ghGraphql([
    "-f",
    "query=mutation($id: ID!, $body: String!) { updateIssueComment(input: { id: $id, body: $body }) { clientMutationId } }",
    "-f",
    `id=${commentGraphqlId}`,
    "-f",
    `body=${spendMarker(body)}`,
  ]);
}

// Replies inside the review thread the finding lives in. Falls back to a
// top-level comment so that a reply failure never silently drops the
// attempts marker with it - losing the marker would reset the attempt cap
// and let the review-fix cycle spin past it.
function replyInThread(prNumber, threadId, body) {
  try {
    execFileSync(
      "gh",
      [
        "api",
        "graphql",
        "-f",
        "query=mutation($id: ID!, $body: String!) { addPullRequestReviewThreadReply(input: { pullRequestReviewThreadId: $id, body: $body }) { comment { id } } }",
        "-f",
        `id=${threadId}`,
        "-f",
        `body=${body}`,
      ],
      { stdio: "inherit" },
    );
  } catch {
    console.warn(`::warning::Could not reply in thread ${threadId}; posting a top-level comment instead.`);
    gh(["pr", "comment", String(prNumber), "--body", body]);
  }
}

/**
 * Renders the fixer's in-thread reply.
 *
 * `note` is the agent's own NOTE line and may be empty; `files` is the list
 * of paths the fix actually touched. When the agent said nothing useful, the
 * file list is what makes the reply reviewable at all - "Verified locally."
 * on its own tells a reader nothing about what changed.
 *
 * @param {object} args
 * @param {string} args.model
 * @param {string} args.effort
 * @param {"fixed"|"failed"} args.outcome
 * @param {string} [args.note]
 * @param {string[]} [args.files]
 * @param {number} args.attempts
 * @returns {string} the comment body, ending in the fixer-attempts marker.
 */
export function buildReplyBody({ model, effort, outcome, note = "", files = [], attempts }) {
  const trimmedNote = note.trim();
  const lines = [];

  if (outcome === "fixed") {
    lines.push(`**Fixed** using \`${model}\` at \`${effort}\` effort.`);
    if (trimmedNote) lines.push("", trimmedNote);
    if (files.length > 0) {
      lines.push("", `Changed ${files.length === 1 ? "file" : "files"}:`);
      for (const file of files) lines.push(`- \`${file}\``);
    } else if (!trimmedNote) {
      lines.push("", "_The agent reported no detail about the change._");
    }
  } else {
    lines.push(`**Not fixed** - attempted using \`${model}\` at \`${effort}\` effort.`);
    lines.push("", trimmedNote || "The agent reported it could not fix this finding.");
    lines.push("", "Routed to a human via the `ready-for-human` label.");
  }

  lines.push("", `<!-- pr-automation: fixer-attempts:${attempts} -->`);
  return lines.join("\n");
}

function changedFiles() {
  return (process.env.FIX_FILES ?? "")
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

function main() {
  const [, , prNumber, ownerRepo, threadId, model, effort, outcome, ...noteParts] = process.argv;
  if (!prNumber || !ownerRepo || !threadId || !model || !effort || !outcome) {
    throw new Error(
      "usage: node finish-fix.mjs <pr-number> <owner>/<repo> <thread-id> <model> <effort> <fixed|failed> [note...]",
    );
  }
  const note = noteParts.join(" ");
  const [owner, repo] = ownerRepo.split("/");

  // Read attempts (and the finding's own state) before replying: the reply
  // carries the bumped marker, so the count has to be settled first.
  const priorState = gatherState(prNumber, { owner, repo });
  const attempts = priorState.attempts + 1;
  const replyBody = buildReplyBody({ model, effort, outcome, note, files: changedFiles(), attempts });

  if (threadId.startsWith(GENERAL_COMMENT_ID_PREFIX)) {
    // No thread to reply into or resolve - post the reply as its own
    // top-level comment and spend the finding's marker directly (see
    // markGeneralCommentSpent). Spent on failure too, for the same reason
    // resolveThread runs on failure below: selectNextFix must not re-pick
    // the same finding every run until the attempt cap.
    gh(["pr", "comment", String(prNumber), "--body", replyBody]);
    const finding = priorState.threads.find((candidate) => candidate.id === threadId);
    if (finding) {
      markGeneralCommentSpent(threadId.slice(GENERAL_COMMENT_ID_PREFIX.length), finding.body);
    }
  } else {
    replyInThread(prNumber, threadId, replyBody);
    // Resolved on failure too: selectNextFix picks the oldest *unresolved*
    // agent-fixable thread, so leaving a failed finding open would make the
    // next run re-pick the same one until the attempt cap. ready-for-human
    // below is what routes it to a person.
    resolveThread(threadId);
  }

  const state = gatherState(prNumber, { owner, repo });
  state.attempts = attempts;

  const decision = decideReview(state);
  if (outcome === "failed") {
    if (!decision.addLabels.includes(LABEL_READY_FOR_HUMAN)) {
      decision.addLabels.push(LABEL_READY_FOR_HUMAN);
    }
    if (decision.action === "merge") {
      decision.action = "label";
      decision.setDraft = state.isDraft ? null : true;
    }
  }
  applyLabelsAndDraft(prNumber, decision);

  if (outcome === "fixed" && selectNextFix(state)) {
    gh(["workflow", "run", "pr-fixer.yml", "-f", `pr=${prNumber}`]);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
