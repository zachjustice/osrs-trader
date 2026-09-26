// Pure phase derivation for ticket-afk.sh's unattended loop
// (plans/2026_09_26-ticket-afk-phase-loop.md, step 1).
//
// The driver keeps no state file. At every pass it observes git and GitHub, and
// this module turns those observations into the one phase to run next. Same
// split as pr-automation.mjs: the driver gathers and executes, this decides, and
// nothing about branch state, review markers, CI conclusions, the attempt cap or
// the CI-fix budget branches anywhere else.
//
// The merge verdict is delegated to decideReview rather than re-derived, so the
// loop can never merge something the Actions workflows would have held.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

import {
  ATTEMPT_CAP,
  LABEL_READY_FOR_HUMAN,
  decideReview,
  selectAllFixes,
} from "./pr-automation.mjs";

export const PHASES = {
  IMPLEMENT: "implement",
  OPEN_PR: "open-pr",
  PUSH: "push",
  REVIEW: "review",
  FIX: "fix",
  CI_FIX: "ci-fix",
  WAIT_CI: "wait-ci",
  MERGE: "merge",
  SKIP: "skip",
  DONE: "done",
};

const CHECK_PASS = new Set(["success", "skipped", "neutral"]);

// Deliberately NOT decideReview's checksStatus: that function treats an empty
// check list as vacuously green, which is right for a repo that might have no CI
// and wrong here. pr-ci.yml's `changes` job is unconditional, so a PR always
// ends up with at least one "PR CI" check; an empty list means they have not
// registered yet, and calling that green would merge before CI ever ran.
function ciStatus(checks = []) {
  if (checks.length === 0) return "pending";
  if (checks.some((check) => check.conclusion == null)) return "pending";
  if (checks.some((check) => !CHECK_PASS.has(check.conclusion))) return "failed";
  return "green";
}

/**
 * @param {object} observed
 * @param {boolean} observed.hasBranch - a local or origin ticket/N ref exists.
 * @param {boolean} observed.hasWorktree
 * @param {boolean} observed.hasCommits - commits on top of the base branch.
 * @param {string} observed.headSha - the local branch tip.
 * @param {{number: number, state: string, headRefOid: string}|null} observed.pr
 * @param {object|null} observed.state - gh-pr-state.mjs's gatherState output.
 * @param {number} observed.ciFixRounds - fallback ci-fix round count, used only
 *   when the PR itself records none. The authoritative count is
 *   `state.ciFixRounds`, read off the PR's own markers, because the driver keeps
 *   no state file and a count held in its own process is reset by a relaunch.
 * @param {number} observed.ciFixCap
 * @returns {{phase: string, reason: string}}
 */
export function derivePhase({
  hasBranch = false,
  hasWorktree = false,
  hasCommits = false,
  headSha = "",
  pr = null,
  state = null,
  ciFixRounds = 0,
  ciFixCap = 2,
} = {}) {
  const short = headSha.slice(0, 12);

  if (!hasBranch) return { phase: PHASES.IMPLEMENT, reason: "no ticket branch yet" };
  if (!hasWorktree) {
    return { phase: PHASES.IMPLEMENT, reason: "the branch exists but has no worktree" };
  }
  if (!hasCommits) {
    return { phase: PHASES.IMPLEMENT, reason: "the branch carries no commits yet" };
  }
  if (!pr) return { phase: PHASES.OPEN_PR, reason: "commits with no PR" };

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

  // Review first, and deliberately not gated on CI: the implement agent already
  // ran the suite, so red CI here is rare, and reviewing while CI runs is free.
  if (!(state.reviewedShas ?? []).includes(headSha)) {
    return { phase: PHASES.REVIEW, reason: `PR #${pr.number} head ${short} has no review yet` };
  }

  // Findings before CI: a fix round pushes a commit that re-runs CI anyway, so
  // chasing CI first would spend a ci-fix round on a branch about to change.
  const fixes = selectAllFixes(state);
  if (fixes.length > 0) {
    return {
      phase: PHASES.FIX,
      reason: `PR #${pr.number} has ${fixes.length} agent-fixable finding${fixes.length === 1 ? "" : "s"}`,
    };
  }

  const ci = ciStatus(state.checks);
  if (ci === "failed") {
    const spent = state.ciFixRounds ?? ciFixRounds;
    if (spent < ciFixCap) {
      return {
        phase: PHASES.CI_FIX,
        reason: `PR #${pr.number} CI is red (round ${spent + 1}/${ciFixCap})`,
      };
    }
    return {
      phase: PHASES.SKIP,
      reason: `PR #${pr.number} CI is still red after ${ciFixCap} ci-fix round(s)`,
    };
  }
  if (ci === "pending") {
    const detail = (state.checks ?? []).length === 0 ? "has no CI checks registered yet" : "is waiting on CI";
    return { phase: PHASES.WAIT_CI, reason: `PR #${pr.number} ${detail}` };
  }

  const decision = decideReview(state);
  if (decision.action === "merge") {
    return { phase: PHASES.MERGE, reason: `PR #${pr.number} is green with no findings left` };
  }
  return { phase: PHASES.SKIP, reason: `PR #${pr.number}: ${decision.summary}` };
}

// CLI: node derive-phase.mjs < observed.json  ->  "<phase>\t<reason>"
// A tab-separated line rather than JSON, so bash reads it with one `read`.
function main() {
  const { phase, reason } = derivePhase(JSON.parse(readFileSync(0, "utf8")));
  process.stdout.write(`${phase}\t${reason}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
