// Finishes one pr-fixer.yml run: replies to the finding, resolves its
// thread, bumps the attempt counter, then either re-dispatches the fixer
// (more agent-fixable findings remain) or updates labels/draft and stops.
//
// It has a second entry point, runBatch, for ticket-afk.sh's local phase loop
// (plans/2026_09_26-ticket-afk-phase-loop.md): there the ROUND is the unit, so
// one call finishes every finding a single agent run answered, bumps the
// attempt counter once, and never dispatches pr-fixer.yml -- the driver runs
// the next phase itself. The per-thread argv path below is untouched by it.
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
import { readFileSync } from "node:fs";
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

function postComment(prNumber, body) {
  gh(["pr", "comment", String(prNumber), "--body", body]);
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
    // Plain stderr, not a `::warning::` workflow command: ticket-afk.sh runs
    // this locally now, where the operator reads it in a `tail -f`, and Actions
    // renders an un-prefixed stderr line perfectly well either way.
    console.warn(`warning: could not reply in thread ${threadId}; posting a top-level comment instead.`);
    postComment(prNumber, body);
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
 * A failed fix never clears ready-for-human and never merges, whatever
 * decideReview computed from the PR's remaining threads: the finding was
 * answered (its thread is resolved, so the cycle terminates) but not actually
 * fixed, and only a person can tell what to do next. Shared by the per-thread
 * and batch paths so the two can never disagree about it.
 *
 * @param {object} decision - decideReview's return value; mutated in place.
 * @param {object} state - the state that decision was computed from.
 */
export function applyFailureOverride(decision, state) {
  if (!decision.addLabels.includes(LABEL_READY_FOR_HUMAN)) {
    decision.addLabels.push(LABEL_READY_FOR_HUMAN);
  }
  if (decision.action === "merge") {
    decision.action = "label";
    decision.setDraft = state.isDraft ? null : true;
  }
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
  { prNumber, ownerRepo, model, effort, results = [], files = [] },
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

  // Read attempts before replying: each reply carries the bumped marker, and
  // all of them carry the SAME one, so fetchAttempts' max() reads the round
  // back as a single attempt rather than one per finding.
  const priorState = gather(prNumber, { owner, repo });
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
      comment(prNumber, body);
      const finding = priorState.threads.find((candidate) => candidate.id === result.threadId);
      if (finding) {
        markSpent(result.threadId.slice(GENERAL_COMMENT_ID_PREFIX.length), finding.body);
      }
    } else {
      reply(prNumber, result.threadId, body);
      // Resolved even on failure, for the same reason the per-thread path
      // does it: selectAllFixes picks unresolved threads, so a failed finding
      // left open would be re-picked every round until the attempt cap.
      resolve_(result.threadId);
    }
  }

  const state = gather(prNumber, { owner, repo });
  state.attempts = attempts;

  const decision = decideReview(state);
  if (!results.every((result) => isFixed(result.outcome))) {
    applyFailureOverride(decision, state);
  }
  applyLabels(prNumber, decision);

  // Deliberately no `gh workflow run pr-fixer.yml`: the driver derives the
  // next phase from the PR itself and runs it in process.
  return { attempts, decision };
}

function changedFiles() {
  return (process.env.FIX_FILES ?? "")
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

// node finish-fix.mjs <pr> <owner>/<repo> --batch <model> <effort> <results.json>
//
// A sentinel in the threadId position, which a real GraphQL node id can never
// collide with, so the per-thread argv path keeps parsing exactly as before.
const BATCH_FLAG = "--batch";

function mainBatch() {
  const [, , prNumber, ownerRepo, , model, effort, resultsPath] = process.argv;
  if (!prNumber || !ownerRepo || !model || !effort || !resultsPath) {
    throw new Error(
      "usage: node finish-fix.mjs <pr-number> <owner>/<repo> --batch <model> <effort> <results.json>",
    );
  }
  const results = JSON.parse(readFileSync(resultsPath, "utf8"));
  if (!Array.isArray(results)) {
    throw new Error(`${resultsPath} must contain a JSON array of {threadId, outcome, note}`);
  }
  const finished = runBatch({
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

function main() {
  if (process.argv[4] === BATCH_FLAG) {
    mainBatch();
    return;
  }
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
    applyFailureOverride(decision, state);
  }
  applyLabelsAndDraft(prNumber, decision);

  if (outcome === "fixed" && selectNextFix(state)) {
    gh(["workflow", "run", "pr-fixer.yml", "-f", `pr=${prNumber}`]);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
