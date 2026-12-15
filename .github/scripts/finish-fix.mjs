// Finishes one batched fix round for ticket-afk.sh's local phase loop: the
// ROUND is the unit, so one call
// replies to every finding a single agent run answered, resolves fixed ones,
// bumps the attempt counter once, and updates labels/draft from decideReview.
// It never merges and never removes ready-for-human -- the driver runs the next
// phase itself.
//
// The reply is posted as a reply *in the finding's own review thread*, not as
// a top-level PR comment: "Fixed using <model>" is only meaningful next to
// the finding it answers. The fixer-attempts marker rides along in that same
// reply rather than being posted on its own, because a comment whose whole
// body is an HTML comment renders as an empty box on the PR.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

import { applyLabelsAndDraft } from "./apply-pr-decision.mjs";
import { GENERAL_COMMENT_ID_PREFIX, MARKER_RE, gatherState } from "./gh-pr-state.mjs";
import { LABEL_NEEDS_FIX, LABEL_READY_FOR_HUMAN, decideReview } from "./pr-automation.mjs";

function gh(args) {
  execFileSync("gh", args, { stdio: "inherit" });
}

function ghGraphql(args) {
  execFileSync("gh", ["api", "graphql", ...args], { stdio: "inherit" });
}

export function resolveThread(threadId) {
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
// keeps parseGeneralFindings/selectAllFixes's parseMarker-based scan from
// picking it a second time, without needing a distinct "resolved" concept
// for general comments.
export function spendMarker(body) {
  return body.replace(MARKER_RE, "<!-- pr-automation: fixed -->");
}

export function markGeneralCommentSpent(commentGraphqlId, body) {
  ghGraphql([
    "-f",
    "query=mutation($id: ID!, $body: String!) { updateIssueComment(input: { id: $id, body: $body }) { clientMutationId } }",
    "-f",
    `id=${commentGraphqlId}`,
    "-f",
    `body=${spendMarker(body)}`,
  ]);
}

function postComment(prNumber, body, repository) {
  gh(["pr", "comment", String(prNumber), "--repo", repository, "--body", body]);
}

// Replies inside the review thread the finding lives in. Falls back to a
// top-level comment so that a reply failure never silently drops the
// attempts marker with it - losing the marker would reset the attempt cap
// and let the review-fix cycle spin past it.
function replyInThread(prNumber, threadId, body, repository) {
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
    // Plain stderr, not a `::warning::` workflow command: ticket-afk.sh runs
    // this locally now, where the operator reads it in a `tail -f`, and Actions
    // renders an un-prefixed stderr line perfectly well either way.
    console.warn(`warning: could not reply in thread ${threadId}; posting a top-level comment instead.`);
    postComment(prNumber, body, repository);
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

/**
 * A failed fix leaves the finding open and the PR in draft. The driver stops at
 * ready-for-human before selecting another fix round, so an open finding stays
 * visible without causing an unattended retry loop.
 *
 * @param {object} decision - decideReview's return value; mutated in place.
 * @param {object} state - the state that decision was computed from.
 */
export function applyFailureOverride(decision, state) {
  decision.addLabels = decision.addLabels.filter((label) => label !== LABEL_NEEDS_FIX);
  decision.removeLabels = decision.removeLabels.filter((label) => label !== LABEL_READY_FOR_HUMAN);
  if (state.labels?.includes(LABEL_NEEDS_FIX) && !decision.removeLabels.includes(LABEL_NEEDS_FIX)) {
    decision.removeLabels.push(LABEL_NEEDS_FIX);
  }
  if (!state.labels?.includes(LABEL_READY_FOR_HUMAN) && !decision.addLabels.includes(LABEL_READY_FOR_HUMAN)) {
    decision.addLabels.push(LABEL_READY_FOR_HUMAN);
  }
  decision.action = "label";
  decision.setDraft = state.isDraft ? null : true;
  decision.summary = "A fix attempt failed; the finding remains open for human attention. Holding in draft.";
  return decision;
}

// Fail safe, exactly as gh-pr-state.mjs's marker parsing does: only the literal
// "fixed" counts as fixed. A truncated or unexpected outcome word from an agent
// must route to a human, never merge.
function isFixed(outcome) {
  return outcome === "fixed";
}

/**
 * Finish every finding one batched fix round answered.
 *
 * @param {object} args
 * @param {string|number} args.prNumber
 * @param {string} args.ownerRepo - "owner/repo".
 * @param {string} args.model - the round's model (roundModelEffort's choice).
 * @param {string} args.effort
 * @param {{threadId: string, outcome: string, note?: string, files?: string[]}[]} args.results
 * @param {string[]} [args.files] - files the round touched, used for any entry
 *   that names none of its own.
 * @param {object} deps - injected for testing; defaults are the real gh calls.
 * @returns {{attempts: number, decision: object}|null} null for an empty round.
 */
export function runBatch(
  { prNumber, ownerRepo, model, effort, results = [], files = [], selected },
  deps = {},
) {
  const {
    gatherState: gather = gatherState,
    replyInThread: reply = replyInThread,
    resolveThread: resolve_ = resolveThread,
    postComment: comment = postComment,
    markGeneralCommentSpent: markSpent = markGeneralCommentSpent,
    applyLabelsAndDraft: applyLabels = applyLabelsAndDraft,
  } = deps;

  // Nothing to report is not a round: bumping the counter or re-deciding
  // labels here would charge the PR an attempt for a no-op.
  if (results.length === 0) return null;

  const [owner, repo] = ownerRepo.split("/");

  // Use the selection snapshot. The driver already charged this round
  // locally before the push, so even a publication failure spends one attempt.
  const priorState = selected ?? gather(prNumber, { owner, repo });
  const attempts = priorState.attempts + 1;

  for (const result of results) {
    const body = buildReplyBody({
      model,
      effort,
      outcome: isFixed(result.outcome) ? "fixed" : "failed",
      note: result.note ?? "",
      files: result.files ?? files,
      attempts,
    });

    if (result.threadId.startsWith(GENERAL_COMMENT_ID_PREFIX)) {
      comment(prNumber, body, ownerRepo);
      const finding = priorState.threads.find((candidate) => candidate.id === result.threadId);
      if (finding && isFixed(result.outcome)) {
        markSpent(result.threadId.slice(GENERAL_COMMENT_ID_PREFIX.length), finding.body);
      }
    } else {
      reply(prNumber, result.threadId, body, ownerRepo);
      if (isFixed(result.outcome)) resolve_(result.threadId);
    }
  }

  const state = gather(prNumber, { owner, repo });
  state.attempts = attempts;

  const decision = decideReview(state);
  if (!results.every((result) => isFixed(result.outcome))) {
    applyFailureOverride(decision, state);
  }
  applyLabels(prNumber, decision, ownerRepo);

  // The driver derives the next phase from the PR itself and runs it in process.
  return { attempts, decision };
}

function changedFiles() {
  return (process.env.FIX_FILES ?? "")
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

// node finish-fix.mjs <pr> <owner>/<repo> --batch <model> <effort> <results.json>
function main() {
  const [, , prNumber, ownerRepo, flag, model, effort, resultsPath, statePath] = process.argv;
  if (!prNumber || !ownerRepo || flag !== "--batch" || !model || !effort || !resultsPath) {
    throw new Error(
      "usage: node finish-fix.mjs <pr-number> <owner>/<repo> --batch <model> <effort> <results.json>",
    );
  }
  const results = JSON.parse(readFileSync(resultsPath, "utf8"));
  if (!Array.isArray(results)) {
    throw new Error(`${resultsPath} must contain a JSON array of {threadId, outcome, note}`);
  }
  const finished = runBatch({
    selected: JSON.parse(readFileSync(statePath, "utf8")),
    prNumber,
    ownerRepo,
    model,
    effort,
    results,
    files: changedFiles(),
  });
  if (!finished) {
    console.warn("finish-fix: empty batch; nothing to reply to and no attempt charged.");
    return;
  }
  console.log(
    `finish-fix: finished ${results.length} finding(s) as attempt ${finished.attempts}; ` +
      `decision=${finished.decision.action}`,
  );
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
