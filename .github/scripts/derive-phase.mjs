// Pure phase derivation for ticket-afk.sh's unattended loop.
//
// The driver observes git, GitHub and authenticated review records, and
// this module turns those observations into the one phase to run next. Same
// split as pr-automation.mjs: the driver gathers and executes, this decides, and
// nothing about branch state, review markers, CI conclusions, the attempt cap or
// the CI-fix budget branches anywhere else.
//
// READY is the only phase that marks a PR ready (ticket-afk.sh's header says
// why drafts are the review/fix loop).
//
// The merge verdict is delegated to decideReview rather than re-derived, so the
// loop never merges something decideReview would have held.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

import {
  ATTEMPT_CAP,
  LABEL_READY_FOR_HUMAN,
  decideReview,
  humanHold,
  selectAllFixes,
} from "./pr-automation.mjs";

export const PHASES = {
  IMPLEMENT: "implement",
  OPEN_PR: "open-pr",
  PUSH: "push",
  REVIEW: "review",
  FIX: "fix",
  READY: "ready",
  CI_FIX: "ci-fix",
  WAIT_CI: "wait-ci",
  CONFLICT: "conflict",
  MERGE: "merge",
  SKIP: "skip",
  DONE: "done",
};

const CHECK_PASS = new Set(["success", "skipped", "neutral"]);

/**
 * The head's CI verdict, as both this module and ticket-afk.sh's wait-ci phase
 * read it.
 *
 * "absent" means no run that can carry a verdict exists for the head: none yet,
 * or only a run from while the PR was a draft. A missing ciRun reads the same
 * way, so state from anything but gh-pr-state.mjs never passes for a verdict.
 *
 * Deliberately not decideReview's checksStatus, which treats an empty check
 * list as vacuously green.
 *
 * @param {{checks?: {conclusion: string|null}[],
 *   ciRun?: {id: number, status: string, draft: boolean}|null}} state
 * @returns {{status: "absent"|"pending"|"failed"|"green", reason: string}}
 */
export function ciVerdict({ checks = [], ciRun = null } = {}) {
  if (!ciRun) return { status: "absent", reason: "no PR CI run exists for this head yet" };
  if (ciRun.draft) {
    return {
      status: "absent",
      reason: `the newest PR CI run (${ciRun.id}) ran while the PR was a draft and carries no verdict`,
    };
  }
  if (checks.length === 0 || checks.some((check) => check.conclusion == null)) {
    return { status: "pending", reason: `PR CI run ${ciRun.id} is ${ciRun.status}` };
  }
  const failed = checks.filter((check) => !CHECK_PASS.has(check.conclusion));
  if (failed.length > 0) {
    const names = failed.map((check) => `${check.name ?? "?"}: ${check.conclusion}`).join(", ");
    return { status: "failed", reason: `PR CI run ${ciRun.id} failed (${names})` };
  }
  return { status: "green", reason: `PR CI run ${ciRun.id} passed` };
}

/**
 * @param {object} observed
 * @param {boolean} observed.hasBranch - a local or origin ticket/N ref exists.
 * @param {boolean} observed.hasWorktree
 * @param {boolean} observed.hasCommits - commits on top of the base branch.
 * @param {boolean} observed.mergeInProgress - a local merge needs resolution.
 * @param {string} observed.headSha - the local branch tip.
 * @param {{number: number, state: string, headRefOid: string, baseRefName?: string}|null} observed.pr
 * @param {object|null} observed.state - gh-pr-state.mjs's gatherState output.
 * @param {number} observed.ciFixCap
 * @param {string} observed.trialBase - the required target for an optimizer trial.
 * @returns {{phase: string, reason: string}}
 */
export function derivePhase({
  hasBranch = false,
  hasWorktree = false,
  hasCommits = false,
  mergeInProgress = false,
  headSha = "",
  pr = null,
  state = null,
  ciFixCap = 2,
  trialBase = "",
} = {}) {
  const short = headSha.slice(0, 12);

  if (!hasBranch) return { phase: PHASES.IMPLEMENT, reason: "no ticket branch yet" };
  if (!hasWorktree) {
    return { phase: PHASES.IMPLEMENT, reason: "the branch exists but has no worktree" };
  }
  if (mergeInProgress) {
    return { phase: PHASES.CONFLICT, reason: "a local merge is awaiting conflict resolution" };
  }
  if (!hasCommits) {
    return { phase: PHASES.IMPLEMENT, reason: "the branch carries no commits yet" };
  }
  if (!pr) return { phase: PHASES.OPEN_PR, reason: "commits with no PR" };

  if (trialBase && pr.baseRefName !== trialBase) {
    return { phase: PHASES.SKIP, reason: `Trial PR #${pr.number} must target ${trialBase}` };
  }
  if (pr.state === "MERGED") return { phase: PHASES.DONE, reason: `PR #${pr.number} is merged` };
  if (pr.state === "CLOSED") {
    return { phase: PHASES.SKIP, reason: `PR #${pr.number} was closed without merging` };
  }

  // Before anything is decided from PR state: a decision computed against a
  // head GitHub has not seen yet is a decision about the wrong diff.
  if (pr.headRefOid !== headSha) {
    return { phase: PHASES.PUSH, reason: `local branch is ahead of PR #${pr.number}'s head` };
  }
  if (!state) {
    return { phase: PHASES.SKIP, reason: `PR #${pr.number}'s state could not be read` };
  }

  if (state.headSha !== headSha || state.identity?.pr !== pr.number) {
    return { phase: PHASES.SKIP, reason: `PR #${pr.number} changed during observation` };
  }
  if (state.isFork || !state.canPush) {
    return { phase: PHASES.SKIP, reason: `PR #${pr.number} is not a writable same-repository PR` };
  }
  if ((state.labels ?? []).includes(LABEL_READY_FOR_HUMAN)) {
    return { phase: PHASES.SKIP, reason: `PR #${pr.number} is labelled ${LABEL_READY_FOR_HUMAN}` };
  }
  // Checked here as well as inside decideReview: past the cap there is nothing
  // left to try, and a review round would only post findings nobody will act on.
  if ((state.attempts ?? 0) >= ATTEMPT_CAP) {
    return {
      phase: PHASES.SKIP,
      reason: `PR #${pr.number} is at the fix attempt cap (${state.attempts})`,
    };
  }
  if (state.mergeable === "CONFLICTING") {
    const hold = humanHold(state);
    if (hold) return { phase: PHASES.SKIP, reason: `PR #${pr.number}: ${hold}` };
    return {
      phase: PHASES.CONFLICT,
      reason: `PR #${pr.number} conflicts with its base`,
    };
  }

  // Review before CI is consulted at all: on a draft no CI runs, and a head that
  // review sends back to the fixer is replaced before any run could matter.
  if (state.reviewedShas?.at(-1) !== headSha) {
    const hold = humanHold(state);
    if (hold) return { phase: PHASES.SKIP, reason: `PR #${pr.number}: ${hold}` };
    return { phase: PHASES.REVIEW, reason: `PR #${pr.number} head ${short} has no review yet` };
  }

  // Findings before CI: a fix round pushes a new head, so chasing CI first
  // would spend a ci-fix round on a branch about to change.
  const fixes = selectAllFixes(state);
  if (fixes.length > 0) {
    return {
      phase: PHASES.FIX,
      reason: `PR #${pr.number} has ${fixes.length} agent-fixable finding${fixes.length === 1 ? "" : "s"}`,
    };
  }

  // Before marking ready and before waiting on CI: a PR a human has to look at
  // anyway should not spend a run, or the wait for one, first.
  const hold = humanHold(state);
  if (hold) return { phase: PHASES.SKIP, reason: `PR #${pr.number}: ${hold}` };

  if (state.isDraft) {
    return {
      phase: PHASES.READY,
      reason: `PR #${pr.number} head ${short} is reviewed with nothing outstanding; marking it ready starts PR CI`,
    };
  }

  const ci = ciVerdict(state);
  if (ci.status === "failed") {
    const spent = state.ciFixRounds ?? 0;
    if (spent < ciFixCap) {
      return {
        phase: PHASES.CI_FIX,
        reason: `PR #${pr.number}: ${ci.reason} (ci-fix round ${spent + 1}/${ciFixCap})`,
      };
    }
    return {
      phase: PHASES.SKIP,
      reason: `PR #${pr.number}: ${ci.reason}, still red after ${ciFixCap} ci-fix round(s)`,
    };
  }
  // A ready PR with no verdict yet is normal for the seconds between marking it
  // ready and GitHub creating that run; the wait-ci phase is what notices one
  // that never comes.
  if (ci.status !== "green") {
    return { phase: PHASES.WAIT_CI, reason: `PR #${pr.number}: ${ci.reason}` };
  }

  const decision = decideReview(state);
  if (decision.action === "merge") {
    return { phase: PHASES.MERGE, reason: `PR #${pr.number}: ${ci.reason} with no findings left` };
  }
  return { phase: PHASES.SKIP, reason: `PR #${pr.number}: ${decision.summary}` };
}

// CLI, two entry points, each printing one tab-separated line so bash reads it
// with one parameter expansion:
//   node derive-phase.mjs < observed.json            ->  "<phase>\t<reason>"
//   node derive-phase.mjs ci-status < state.json     ->  "<status>\t<reason>"
// ci-status takes gh-pr-state.mjs's output directly, so the wait-ci phase polls
// with exactly the rule the next pass will decide by.
function main() {
  const input = JSON.parse(readFileSync(0, "utf8"));
  if (process.argv[2] === "ci-status") {
    const { status, reason } = ciVerdict(input);
    process.stdout.write(`${status}\t${reason}\n`);
    return;
  }
  const { phase, reason } = derivePhase(input);
  process.stdout.write(`${phase}\t${reason}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
