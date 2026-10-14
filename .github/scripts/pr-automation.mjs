// Pure decision module for the PR review/fix automation (issue #59). Draft
// status is its merge interlock: GitHub refuses to merge a draft PR, so a PR
// mid-fix or awaiting judgment cannot merge whatever a comment or the diff
// claims. This module only ever returns a PR to draft: marking one ready starts
// PR CI, and only derive-phase.mjs's READY phase does that.
//
// Decisions about GitHub state live in two pure modules: this one decides what
// to do with a PR (decideReview, humanHold, selectAllFixes), and
// derive-phase.mjs decides which ticket-afk.sh phase runs next, taking its
// merge verdict from decideReview. No branching on labels, draft status, CI
// conclusions, forks, or the attempt cap belongs anywhere else. Callers gather
// PR state with `gh`, pass it in as a plain object, and execute the returned
// actions; this module never calls `gh` itself and never reads process state
// beyond argv/stdin in main().
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const LABEL_NEEDS_FIX = "needs-fix";
export const LABEL_READY_FOR_HUMAN = "ready-for-human";

export const MARKER_AGENT_FIXABLE = "agent-fixable";
export const MARKER_NEEDS_HUMAN = "needs-human";

// Tier names are documentation only: the marker embeds the model directly
// (`model=gpt-6-luna`), so the allowlist below is the model names, not the
// tiers. Keeping the tier map lets tests iterate every allowlisted model and
// catch a typo in the allowlist rather than silently downgrading a fix.
//
// The allowlist is also a security boundary: the model in a marker lives in a
// comment anyone with write access can edit, and it reaches `codex exec -m` as
// a command argument. An absent, unrecognized or malformed model or effort
// falls back to standard/high silently, never to the raw value and never to an
// error. The review schema restricts the same enums when the reviewer writes
// them, but only this module sees what the thread says by the time a fix runs.
export const MODEL_TIERS = {
  cheap: "gpt-6-luna",
  standard: "gpt-5.6-terra",
  deep: "gpt-6-sol",
};
const MODEL_ALLOWLIST = new Set(Object.values(MODEL_TIERS));
const DEFAULT_MODEL = MODEL_TIERS.standard;

// Tier and effort as ordered scales, shallowest/cheapest first. Only used by
// roundModelEffort, which has to pick one model for a whole batched round;
// selectAllFixes itself needs nothing but the allowlist.
const MODEL_ORDER = [MODEL_TIERS.cheap, MODEL_TIERS.standard, MODEL_TIERS.deep];
const EFFORT_ORDER = ["low", "medium", "high", "xhigh"];

const EFFORT_ALLOWLIST = new Set(EFFORT_ORDER);
const DEFAULT_EFFORT = "high";

// Past this many fixer runs on a PR, the module forces ready-for-human
// regardless of what's still outstanding, so the review-fix cycle always
// terminates.
export const ATTEMPT_CAP = 5;

const CHECK_PASS = new Set(["success", "skipped", "neutral"]);

function checksStatus(checks = []) {
  let pending = false;
  for (const check of checks) {
    const conclusion = check.conclusion;
    if (conclusion == null) {
      pending = true;
      continue;
    }
    if (!CHECK_PASS.has(conclusion)) return "failed";
  }
  return pending ? "pending" : "green";
}

function classifyThreads(threads = []) {
  let agentFixable = 0;
  let humanJudgment = 0;
  for (const thread of threads) {
    if (thread.isResolved) continue;
    // Fail safe: anything other than the exact agent-fixable marker -
    // including the needs-human marker, an unrecognized marker, or a
    // missing one - counts as needing a human.
    if (thread.marker === MARKER_AGENT_FIXABLE) {
      agentFixable += 1;
    } else {
      humanJudgment += 1;
    }
  }
  return { agentFixable, humanJudgment };
}

function normalizeModelEffort(model, effort) {
  if (MODEL_ALLOWLIST.has(model) && EFFORT_ALLOWLIST.has(effort)) {
    return { model, effort };
  }
  return { model: DEFAULT_MODEL, effort: DEFAULT_EFFORT };
}

function labelDelta(labels, wantsNeedsFix, wantsReadyForHuman) {
  const hasNeedsFix = labels.includes(LABEL_NEEDS_FIX);
  const hasReadyForHuman = labels.includes(LABEL_READY_FOR_HUMAN);

  const addLabels = [];
  const removeLabels = [];
  if (wantsNeedsFix && !hasNeedsFix) addLabels.push(LABEL_NEEDS_FIX);
  if (!wantsNeedsFix && hasNeedsFix) removeLabels.push(LABEL_NEEDS_FIX);
  if (wantsReadyForHuman && !hasReadyForHuman) addLabels.push(LABEL_READY_FOR_HUMAN);
  if (!wantsReadyForHuman && hasReadyForHuman) removeLabels.push(LABEL_READY_FOR_HUMAN);
  return { addLabels, removeLabels };
}

function routeToHuman(isDraft, labels, summary) {
  const { addLabels, removeLabels } = labelDelta(labels, false, true);
  return {
    action: addLabels.length || removeLabels.length ? "label" : "noop",
    addLabels,
    removeLabels,
    setDraft: isDraft ? null : true,
    summary,
  };
}

// The reasons a PR goes to a human before its threads are even read.
function routingReason({ isFork, canPush, attempts, reviewFailed }) {
  if (isFork) {
    return "PR head is a fork; the automation never runs untrusted branch code on the runner. Routed to a human.";
  }
  if (!canPush) {
    return "The fixer cannot push to this branch (protected or foreign branch). Routed to a human.";
  }
  if (attempts >= ATTEMPT_CAP) {
    return `Fix attempts reached the cap (${ATTEMPT_CAP}); the review-fix cycle stops here. Routed to a human.`;
  }
  if (reviewFailed) {
    return "The review output failed schema validation and is treated as a failed review, not a clean pass.";
  }
  return null;
}

/**
 * Why this PR needs a human whatever CI says, or null. derive-phase.mjs asks
 * before it marks a draft ready: marking ready starts PR CI, and a PR a human
 * has to look at anyway should not spend a run first.
 *
 * @param {object} state - the same shape decideReview takes; checks are ignored.
 * @returns {string|null}
 */
export function humanHold({
  isFork = false,
  canPush = true,
  reviewFailed = false,
  threads = [],
  attempts = 0,
} = {}) {
  const reason = routingReason({ isFork, canPush, attempts, reviewFailed });
  if (reason) return reason;
  const { humanJudgment } = classifyThreads(threads);
  if (humanJudgment === 0) return null;
  return `${humanJudgment} finding${humanJudgment === 1 ? "" : "s"} needing human judgment`;
}

/**
 * Decide what to do with a PR given its current state. Pure function: same
 * input always produces the same output, and the caller is responsible for
 * executing addLabels/removeLabels/setDraft/action. setDraft is only ever true
 * (return to draft) or null: see the module comment.
 *
 * @param {object} state
 * @param {boolean} [state.isDraft]
 * @param {boolean} [state.isFork] - head repo differs from the base repo.
 * @param {boolean} [state.canPush] - false for protected or foreign branches
 *   the fixer cannot push to, distinct from isFork.
 * @param {boolean} [state.reviewFailed] - the Codex review output failed
 *   schema validation; treated as zero findings and a failed review.
 * @param {{name?: string, conclusion: string|null}[]} [state.checks]
 * @param {{id: string, marker: string, isResolved: boolean}[]} [state.threads]
 * @param {string[]} [state.labels]
 * @param {number} [state.attempts] - fixer runs so far on this PR.
 */
export function decideReview({
  isDraft = true,
  isFork = false,
  canPush = true,
  reviewFailed = false,
  checks = [],
  threads = [],
  labels = [],
  attempts = 0,
} = {}) {
  const reason = routingReason({ isFork, canPush, attempts, reviewFailed });
  if (reason) return routeToHuman(isDraft, labels, reason);

  // Threads before CI: a draft has no CI verdict for the whole review/fix
  // loop, and its findings still have to reach their labels during it.
  const { agentFixable, humanJudgment } = classifyThreads(threads);
  const ci = checksStatus(checks);
  const ciFailed = ci === "failed";
  const wantsNeedsFix = agentFixable > 0;
  const wantsReadyForHuman = humanJudgment > 0 || ciFailed;
  const { addLabels, removeLabels } = labelDelta(labels, wantsNeedsFix, wantsReadyForHuman);

  if (!wantsNeedsFix && !wantsReadyForHuman) {
    if (ci === "green" && !isDraft) {
      return {
        action: "merge",
        addLabels,
        removeLabels,
        setDraft: null,
        summary: "CI is green and no findings remain; merging.",
      };
    }
    // Even a green check list on a draft is not a merge: it can only be a run
    // from before the PR last went back to draft.
    return {
      action: addLabels.length || removeLabels.length ? "label" : "noop",
      addLabels,
      removeLabels,
      setDraft: null,
      summary: isDraft
        ? "No findings remain; waiting for the PR to be marked ready, which starts PR CI."
        : "No findings remain; waiting on PR CI.",
    };
  }

  const parts = [];
  if (ciFailed) parts.push("PR CI is red");
  if (agentFixable > 0) {
    parts.push(`${agentFixable} agent-fixable finding${agentFixable === 1 ? "" : "s"}`);
  }
  if (humanJudgment > 0) {
    parts.push(
      `${humanJudgment} finding${humanJudgment === 1 ? "" : "s"} needing human judgment`,
    );
  }

  return {
    action: addLabels.length || removeLabels.length ? "label" : "noop",
    addLabels,
    removeLabels,
    setDraft: isDraft ? null : true,
    summary: `${parts.join("; ")}; holding in draft.`,
  };
}

/**
 * Every finding the fixer should act on this round, oldest first. The local
 * phase loop (ticket-afk.sh) batches a whole review round into one agent run and
 * one re-review. Resolved and human-judgment threads are ignored, and a fork, an
 * unpushable branch, or a spent attempt cap yields nothing.
 *
 * @param {object} state
 * @param {{id: string, marker: string, isResolved: boolean, model?: string,
 *   effort?: string, body?: string, isInline?: boolean}[]} [state.threads]
 * @param {boolean} [state.isFork]
 * @param {boolean} [state.canPush]
 * @param {number} [state.attempts]
 * @returns {{threadId: string, body: string|undefined, isInline: boolean,
 *   model: string, effort: string}[]} empty (never null) when nothing is fixable.
 */
export function selectAllFixes({ threads = [], isFork = false, canPush = true, attempts = 0 } = {}) {
  if (isFork || !canPush) return [];
  if (attempts >= ATTEMPT_CAP) return [];

  return threads
    .filter((thread) => !thread.isResolved && thread.marker === MARKER_AGENT_FIXABLE)
    .map((thread) => {
      const { model, effort } = normalizeModelEffort(thread.model, thread.effort);
      return {
        threadId: thread.id,
        body: thread.body,
        isInline: thread.isInline ?? true,
        model,
        effort,
      };
    });
}

/**
 * The one model and effort a batched fix round runs at: the deepest tier and
 * the highest effort any finding in the round names, taken independently. A
 * round is answered by a single agent run, so anything less than the maximum
 * would silently downgrade whichever finding asked for more. Entries are
 * expected to have come through selectAllFixes (already normalized); an
 * unrecognized value is ignored rather than winning the maximum.
 *
 * @param {{model?: string, effort?: string}[]} fixes
 * @returns {{model: string, effort: string}}
 */
export function roundModelEffort(fixes = []) {
  let modelRank = -1;
  let effortRank = -1;
  for (const fix of fixes) {
    modelRank = Math.max(modelRank, MODEL_ORDER.indexOf(fix.model));
    effortRank = Math.max(effortRank, EFFORT_ORDER.indexOf(fix.effort));
  }
  return {
    model: MODEL_ORDER[modelRank] ?? DEFAULT_MODEL,
    effort: EFFORT_ORDER[effortRank] ?? DEFAULT_EFFORT,
  };
}

// The batched form the local driver reads with one `jq`: the round's findings
// plus the single model/effort the whole round runs at.
function selectAllFixesRound(state) {
  const fixes = selectAllFixes(state);
  return { fixes, count: fixes.length, ...roundModelEffort(fixes) };
}

function main() {
  const [, , command] = process.argv;
  const commands = {
    "decide-review": decideReview,
    "select-all-fixes": selectAllFixesRound,
  };
  const handler = commands[command];
  if (!handler) {
    throw new Error(
      "usage: node pr-automation.mjs <decide-review|select-all-fixes> < state.json",
    );
  }
  const state = JSON.parse(readFileSync(0, "utf8"));
  process.stdout.write(`${JSON.stringify(handler(state), null, 2)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
