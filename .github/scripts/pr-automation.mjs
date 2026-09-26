// Pure decision module for the PR review/fix automation described in
// docs/agents/pr-workflow.md (issue #59). decideReview and selectNextFix are
// the only seam between GitHub state and the automation's behavior: no
// branching on labels, draft status, CI conclusions, forks, or the attempt
// cap belongs anywhere else. Callers gather PR state with `gh`, pass it in as
// a plain object, and execute the returned actions; this module never calls
// `gh` itself and never reads process state beyond argv/stdin in main().
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const LABEL_NEEDS_FIX = "needs-fix";
export const LABEL_READY_FOR_HUMAN = "ready-for-human";

export const MARKER_AGENT_FIXABLE = "agent-fixable";
export const MARKER_NEEDS_HUMAN = "needs-human";

// Tier names are documentation only: the marker embeds the model directly
// (`model=gpt-5.6-luna`), so the allowlist below is the model names, not the
// tiers. Keeping the tier map lets tests iterate every allowlisted model and
// catch a typo in the allowlist rather than silently downgrading a fix.
export const MODEL_TIERS = {
  cheap: "gpt-5.6-luna",
  standard: "gpt-5.6-terra",
  deep: "gpt-5.6-sol",
};
const MODEL_ALLOWLIST = new Set(Object.values(MODEL_TIERS));
const DEFAULT_MODEL = MODEL_TIERS.standard;

// Tier and effort as ordered scales, shallowest/cheapest first. Only used by
// roundModelEffort, which has to pick one model for a whole batched round;
// selectNextFix still needs nothing but the allowlist.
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

/**
 * Decide what to do with a PR given its current state. Pure function: same
 * input always produces the same output, and the caller is responsible for
 * executing addLabels/removeLabels/setDraft/action.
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
  if (isFork) {
    return routeToHuman(
      isDraft,
      labels,
      "PR head is a fork; the automation never runs untrusted branch code on the runner. Routed to a human.",
    );
  }
  if (!canPush) {
    return routeToHuman(
      isDraft,
      labels,
      "The fixer cannot push to this branch (protected or foreign branch). Routed to a human.",
    );
  }
  if (attempts >= ATTEMPT_CAP) {
    return routeToHuman(
      isDraft,
      labels,
      `Fix attempts reached the cap (${ATTEMPT_CAP}); the review-fix cycle stops here. Routed to a human.`,
    );
  }
  if (reviewFailed) {
    return routeToHuman(
      isDraft,
      labels,
      "The review output failed schema validation and is treated as a failed review, not a clean pass.",
    );
  }

  const ci = checksStatus(checks);
  if (ci === "pending") {
    return {
      action: "noop",
      addLabels: [],
      removeLabels: [],
      setDraft: null,
      summary: "Waiting on PR CI before reviewing.",
    };
  }

  const { agentFixable, humanJudgment } = classifyThreads(threads);
  const ciFailed = ci === "failed";
  const wantsNeedsFix = agentFixable > 0;
  const wantsReadyForHuman = humanJudgment > 0 || ciFailed;
  const { addLabels, removeLabels } = labelDelta(labels, wantsNeedsFix, wantsReadyForHuman);

  if (!wantsNeedsFix && !wantsReadyForHuman) {
    return {
      action: "merge",
      addLabels,
      removeLabels,
      setDraft: isDraft ? false : null,
      summary: "CI is green and no findings remain; merging.",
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
 * Pick the next finding for the fixer to act on, or null if there is nothing
 * it should touch. Always the oldest unresolved agent-fixable thread in
 * thread order; resolved and human-judgment threads are ignored.
 *
 * @param {object} state
 * @param {{id: string, marker: string, isResolved: boolean, model?: string,
 *   effort?: string, body?: string, isInline?: boolean}[]} [state.threads]
 * @param {boolean} [state.isFork]
 * @param {boolean} [state.canPush]
 * @param {number} [state.attempts]
 */
export function selectNextFix({ threads = [], isFork = false, canPush = true, attempts = 0 } = {}) {
  if (isFork || !canPush) return null;
  if (attempts >= ATTEMPT_CAP) return null;

  const thread = threads.find(
    (candidate) => !candidate.isResolved && candidate.marker === MARKER_AGENT_FIXABLE,
  );
  if (!thread) return null;

  const { model, effort } = normalizeModelEffort(thread.model, thread.effort);
  return {
    threadId: thread.id,
    body: thread.body,
    isInline: thread.isInline ?? true,
    model,
    effort,
  };
}

/**
 * Every finding the fixer should act on this round, oldest first, instead of
 * selectNextFix's single oldest one. The local phase loop (ticket-afk.sh)
 * batches a whole review round into one agent run and one re-review, so it
 * needs the set; the Actions workflows still take one finding per run and keep
 * calling selectNextFix. Same fork/canPush/attempt-cap guards, same
 * normalization, so `selectAllFixes(state)[0]` always equals
 * `selectNextFix(state)`.
 *
 * @param {object} state - as selectNextFix.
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
    "select-next-fix": selectNextFix,
    "select-all-fixes": selectAllFixesRound,
  };
  const handler = commands[command];
  if (!handler) {
    throw new Error(
      "usage: node pr-automation.mjs <decide-review|select-next-fix|select-all-fixes> < state.json",
    );
  }
  const state = JSON.parse(readFileSync(0, "utf8"));
  process.stdout.write(`${JSON.stringify(handler(state), null, 2)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
