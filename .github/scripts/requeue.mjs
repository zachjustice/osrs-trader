// Requeues a ticket ticket-afk.sh handed back, once the operator has dealt with
// whatever stopped it (`./ticket-afk.sh --requeue <issue>`).
//
// Same split as the rest of the loop: the driver gathers the observations
// derive_phase already gathers, planRequeue decides purely, and applyRequeue
// executes. The plan's phase is derive-phase.mjs's own verdict on the state as
// it will read after the requeue, so "ready" means exactly "the next run does
// not hand this back", never a second opinion about what a hold is.
//
// Requeuing clears only the holds a human resolves: needs-human findings, spent
// the way a fix round spends a finding (a review thread is resolved, a general
// comment's marker is edited to its spent form), and the ready-for-human labels.
// Everything a requeue cannot honestly clear -- the fix attempt cap, a red CI
// whose ci-fix budget is spent, a thread a person left without a marker -- is
// named instead, and then nothing is changed at all: a
// label flipped while such a hold remains would only hand the ticket back again
// on the next run. Agent-fixable findings and the attempts marker are never
// touched; they are the loop's own work and its own budget. Neither is a
// conflict with the base a hold: the next run's conflict phase merges the base
// itself, so the plan's phase reports it.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

import { releaseHolds } from "./review-records.mjs";
import { PHASES, ciVerdict, derivePhase } from "./derive-phase.mjs";
import { markGeneralCommentSpent, resolveThread } from "./finish-fix.mjs";
import { GENERAL_COMMENT_ID_PREFIX } from "./gh-pr-state.mjs";
import {
  ATTEMPT_CAP,
  LABEL_READY_FOR_HUMAN,
  MARKER_AGENT_FIXABLE,
  MARKER_NEEDS_HUMAN,
  humanHold,
} from "./pr-automation.mjs";

export const LABEL_READY_FOR_AGENT = "ready-for-agent";

function findingTitle(body = "") {
  const line =
    body
      .replace(/<!--[\s\S]*?-->/g, "")
      .split("\n")
      .map((entry) => entry.replace(/^[#>*\s-]+/, "").trim())
      .find(Boolean) ?? "";
  return line.length > 100 ? `${line.slice(0, 99)}…` : line;
}

function plural(count, noun) {
  return `${count} ${noun}${count === 1 ? "" : "s"}`;
}

/**
 * @param {object} input
 * @param {string[]} input.issueLabels
 * @param {object} input.observed - derive_phase's observations, except that
 *   state is gathered for any open PR, not only one at the local head.
 * @returns {{
 *   handedBack: boolean,
 *   ready: boolean,
 *   report: object,
 *   holds: string[],
 *   actions: {spend: {id: string, body?: string}[], removeIssueLabels: string[],
 *     addIssueLabels: string[], removePrLabels: string[]},
 *   phase: {phase: string, reason: string},
 * }}
 */
export function planRequeue({ issueLabels = [], observed = {}, publicationHold = "", publicationStatus = "" } = {}) {
  const pr = observed.pr ?? null;
  const open = pr?.state === "OPEN";
  const state = open ? (observed.state ?? null) : null;
  const prLabels = state?.labels ?? [];
  const threads = (state?.threads ?? []).filter((thread) => !thread.isResolved);
  const needsHuman = threads.filter((thread) => thread.marker === MARKER_NEEDS_HUMAN);
  const agentFixable = threads.filter((thread) => thread.marker === MARKER_AGENT_FIXABLE);
  // pr-automation.mjs's fail-safe counts these as needing a human too, but they
  // carry no finding marker to spend: a person left them, and only a person can
  // say they are answered.
  const unmarked = threads.filter(
    (thread) => thread.marker !== MARKER_NEEDS_HUMAN && thread.marker !== MARKER_AGENT_FIXABLE,
  );
  const ci = state ? ciVerdict(state) : null;
  const ciFixCap = observed.ciFixCap ?? 2;

  const report = {
    issueLabels,
    pr: pr ? { number: pr.number, state: pr.state } : null,
    prLabels,
    needsHuman: needsHuman.map((thread) => ({ id: thread.id, title: findingTitle(thread.body) })),
    agentFixable: agentFixable.length,
    unmarked: unmarked.length,
    prHead: state ? (pr.headRefOid ?? "") : "",
    localHead: observed.headSha ?? "",
    lastReviewedSha: state?.reviewedShas?.at(-1) ?? "",
    attempts: state?.attempts ?? 0,
    attemptCap: ATTEMPT_CAP,
    ci,
    ciFixRounds: state?.ciFixRounds ?? 0,
    ciFixCap,
    mergeable: state?.mergeable ?? null,
  };

  const handedBack =
    issueLabels.includes(LABEL_READY_FOR_HUMAN) || prLabels.includes(LABEL_READY_FOR_HUMAN);

  // The PR as the next run will read it once this requeue has landed.
  const after = state && {
    ...state,
    labels: prLabels.filter((label) => label !== LABEL_READY_FOR_HUMAN),
    threads: (state.threads ?? []).map((thread) =>
      thread.marker === MARKER_NEEDS_HUMAN && !thread.isResolved
        ? { ...thread, isResolved: true, marker: undefined }
        : thread,
    ),
  };
  const phase = derivePhase({ ...observed, state: open ? after : observed.state });

  const holds = publicationHold ? [publicationHold] : [];
  if (pr && !open) {
    holds.push(
      pr.state === "CLOSED"
        ? `PR #${pr.number} was closed without merging`
        : `PR #${pr.number} is ${pr.state.toLowerCase()}`,
    );
  }
  if (state) {
    const routingHold = humanHold({ isFork: state.isFork, canPush: state.canPush });
    if (routingHold) holds.push(`PR #${pr.number}: ${routingHold}`);
    if (report.attempts >= ATTEMPT_CAP) {
      holds.push(`fix attempts are at the cap (${report.attempts}/${ATTEMPT_CAP})`);
    }
    if (ci?.status === "failed" && report.ciFixRounds >= ciFixCap) {
      holds.push(`${ci.reason}, with all ${ciFixCap} ci-fix round(s) spent`);
    }
    if (unmarked.length > 0) {
      holds.push(`${plural(unmarked.length, "unresolved review thread")} without a finding marker; resolve them on the PR`);
    }
  }
  if (holds.length === 0 && phase.phase === PHASES.SKIP) holds.push(phase.reason);

  const ready = handedBack && holds.length === 0;
  const actions = ready
    ? {
      spend: needsHuman.map((thread) => ({ id: thread.id, body: thread.body })),
      removeIssueLabels: issueLabels.includes(LABEL_READY_FOR_HUMAN) ? [LABEL_READY_FOR_HUMAN] : [],
      addIssueLabels: issueLabels.includes(LABEL_READY_FOR_AGENT) ? [] : [LABEL_READY_FOR_AGENT],
      removePrLabels: open && prLabels.includes(LABEL_READY_FOR_HUMAN) ? [LABEL_READY_FOR_HUMAN] : [],
    }
    : { spend: [], removeIssueLabels: [], addIssueLabels: [], removePrLabels: [] };

  return { handedBack, ready, report, holds, actions, phase, publicationStatus };
}

/**
 * The operator-facing report: everything holding the ticket, then what the
 * requeue changes (or would, under --dry-run) and the phase it leads to.
 *
 * @param {number|string} issue
 * @param {ReturnType<typeof planRequeue>} plan
 * @param {{dryRun?: boolean}} [options]
 * @returns {string}
 */
export function renderRequeue(issue, plan, { dryRun = false } = {}) {
  const { report, actions, holds } = plan;
  const short = (sha) => (sha ? sha.slice(0, 12) : "none");
  const list = (labels) => (labels.length ? labels.join(", ") : "(none)");
  const lines = [`Requeue #${issue}`, `  issue labels:   ${list(report.issueLabels)}`];

  if (!report.pr) {
    lines.push("  PR:             none");
  } else if (report.pr.state !== "OPEN") {
    lines.push(`  PR:             #${report.pr.number} (${report.pr.state.toLowerCase()})`);
  } else {
    lines.push(`  PR:             #${report.pr.number}`);
    lines.push(`  PR labels:      ${list(report.prLabels)}`);
    lines.push(`  needs-human:    ${report.needsHuman.length} unresolved`);
    for (const finding of report.needsHuman) {
      lines.push(`    - ${finding.id}: ${finding.title || "(no text)"}`);
    }
    lines.push(`  agent-fixable:  ${report.agentFixable} unresolved (left for the fix phase)`);
    if (report.unmarked > 0) lines.push(`  unmarked:       ${report.unmarked} unresolved review thread(s)`);
    const reviewed = report.lastReviewedSha
      ? report.lastReviewedSha === report.prHead
        ? `${short(report.lastReviewedSha)} (the PR's head)`
        : `${short(report.lastReviewedSha)} (PR head is now ${short(report.prHead)})`
      : "none yet";
    lines.push(`  last reviewed:  ${reviewed}`);
    if (report.localHead && report.localHead !== report.prHead) {
      lines.push(`  local head:     ${short(report.localHead)} (not pushed yet)`);
    }
    lines.push(`  fix attempts:   ${report.attempts}/${report.attemptCap}`);
    lines.push(`  CI:             ${report.ci.status} -- ${report.ci.reason}`);
    lines.push(`  ci-fix rounds:  ${report.ciFixRounds}/${report.ciFixCap}`);
    if (report.mergeable) lines.push(`  mergeable:      ${report.mergeable}`);
  }
  lines.push("");

  if (!plan.handedBack && holds.length === 0) {
    lines.push(`#${issue} is not handed back (no ${LABEL_READY_FOR_HUMAN} on the issue or its PR); nothing to requeue, nothing changed.`);
    lines.push(`  next phase:     ${plan.phase.phase} (${plan.phase.reason})`);
    return `${lines.join("\n")}\n`;
  }
  if (holds.length > 0) {
    lines.push(`Not ready: requeuing would not clear ${holds.length === 1 ? "this hold" : "these holds"}:`);
    for (const hold of holds) lines.push(`  - ${hold}`);
    lines.push("Nothing changed.");
    return `${lines.join("\n")}\n`;
  }

  lines.push(dryRun ? "Would change (dry run; nothing written):" : "Changing:");
  for (const finding of actions.spend) {
    const how = finding.id.startsWith(GENERAL_COMMENT_ID_PREFIX)
      ? "spend the needs-human marker on comment"
      : "resolve needs-human thread";
    lines.push(`  - ${how} ${finding.id}`);
  }
  for (const label of actions.addIssueLabels) lines.push(`  - add ${label} to #${issue}`);
  if (actions.removePrLabels.length) {
    lines.push(`  - remove ${actions.removePrLabels.join(", ")} from PR #${report.pr.number}`);
  }
  for (const label of actions.removeIssueLabels) lines.push(`  - remove ${label} from #${issue}`);
  if (Object.values(actions).every((entries) => entries.length === 0)) lines.push("  (nothing)");
  // A real requeue re-derives the phase from GitHub once its writes land.
  if (dryRun) {
    lines.push("", plan.publicationStatus || `Next run would start in: ${plan.phase.phase} (${plan.phase.reason})`);
  }
  return `${lines.join("\n")}\n`;
}

function gh(args) {
  execFileSync("gh", args, { stdio: ["ignore", "ignore", "inherit"] });
}

/**
 * Executes a ready plan. Add ready-for-agent before removing either human
 * label. The frontier excludes tickets with both labels, and a failed add
 * must leave a hand-back for a retry to find.
 *
 * Labels go through the REST issues endpoints, as apply-pr-decision.mjs's do,
 * for the same fine-grained-PAT reason.
 *
 * @param {{issue: number|string, prNumber?: number|string, ownerRepo: string,
 *   plan: ReturnType<typeof planRequeue>}} args
 * @param {object} [deps] - injected for testing; defaults are the real gh calls.
 */
export function applyRequeue({ issue, prNumber, ownerRepo, plan }, deps = {}) {
  const {
    resolveThread: resolve_ = resolveThread,
    markGeneralCommentSpent: markSpent = markGeneralCommentSpent,
    addLabels = (number, labels) =>
      gh(["api", `repos/${ownerRepo}/issues/${number}/labels`, ...labels.flatMap((label) => ["-f", `labels[]=${label}`])]),
    removeLabel = (number, label) =>
      gh(["api", "-X", "DELETE", `repos/${ownerRepo}/issues/${number}/labels/${encodeURIComponent(label)}`]),
  } = deps;
  if (!plan.ready) return;
  const { actions } = plan;

  for (const finding of actions.spend) {
    if (finding.id.startsWith(GENERAL_COMMENT_ID_PREFIX)) {
      markSpent(finding.id.slice(GENERAL_COMMENT_ID_PREFIX.length), finding.body ?? "");
    } else {
      resolve_(finding.id);
    }
  }
  if (actions.spend.length) deps.releaseHolds?.(actions.spend);
  if (actions.addIssueLabels.length) addLabels(issue, actions.addIssueLabels);
  for (const label of actions.removePrLabels) removeLabel(prNumber, label);
  for (const label of actions.removeIssueLabels) removeLabel(issue, label);
}

// node requeue.mjs plan <issue> [--dry-run] < input.json
//   prints the plan as JSON on stdout and the report on stderr
// node requeue.mjs apply <issue> <owner>/<repo> < plan.json
function main() {
  const [, , command, issue, ...rest] = process.argv;
  const input = JSON.parse(readFileSync(0, "utf8"));
  if (command === "plan" && issue) {
    const plan = planRequeue(input);
    process.stderr.write(renderRequeue(issue, plan, { dryRun: rest.includes("--dry-run") }));
    process.stdout.write(`${JSON.stringify(plan)}\n`);
    return;
  }
  if (command === "apply" && issue && rest[0]) {
    applyRequeue({ issue, prNumber: input.report.pr?.number, ownerRepo: rest[0], plan: input }, {
      releaseHolds: (findings) => releaseHolds(JSON.parse(readFileSync(rest[1], "utf8")), findings),
    });
    return;
  }
  throw new Error(
    "usage: node requeue.mjs plan <issue> [--dry-run] < input.json | apply <issue> <owner>/<repo> < plan.json",
  );
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
