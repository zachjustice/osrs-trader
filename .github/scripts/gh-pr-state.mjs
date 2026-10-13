// Gathers the `gh`-shaped state object that is the boundary between GitHub and
// pr-automation.mjs: this script's only job is turning `gh`/GraphQL
// output into the plain object pr-automation.mjs's decideReview and
// selectAllFixes expect. No decision logic lives here - a thread's marker is
// parsed, never interpreted, and the fail-safe (anything but an exact
// `agent-fixable` marker counts as needing a human) lives in
// pr-automation.mjs's classifyThreads, not in this file.
import { execFileSync } from "node:child_process";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const MARKER_RE = /<!--\s*pr-automation:\s*(agent-fixable model=(\S+) effort=(\S+)|needs-human)\s*-->/;

// Shared with finish-fix.mjs, which strips this prefix back off to recover
// the comment's GraphQL id for markGeneralCommentSpent - a single source of
// truth for the id shape keeps producer and consumer from drifting apart.
export const GENERAL_COMMENT_ID_PREFIX = "comment:";
const ATTEMPTS_RE = /<!--\s*pr-automation:\s*fixer-attempts:(\d+)\s*-->/;

// Left by post-review-findings.mjs after each review round, naming the exact
// head it reviewed. This is how ticket-afk.sh's phase loop derives "has this
// head been reviewed?" from GitHub alone, with no state file of its own: kill
// the driver mid-cycle and the next run reads where it was from the PR. It is
// deliberately not matched by MARKER_RE, so a review record never counts as an
// outstanding finding.
const REVIEWED_RE = /<!--\s*pr-automation:\s*reviewed sha=(\S+)\s*-->/g;

// Left by ticket-afk.sh's ci-fix phase. The CI-fix budget is separate from
// ATTEMPT_CAP (a red CI is not a finding), but it still has to survive a
// relaunch: the driver keeps no state file, so a budget held in a shell variable
// would be handed back in full every time the operator restarts, and "2 rounds"
// would bound nothing.
const CI_FIX_RE = /<!--\s*pr-automation:\s*ci-fix round=(\d+)\s*-->/g;

function gh(args) {
  return execFileSync("gh", args, { encoding: "utf8", maxBuffer: 16 * 1024 * 1024 });
}

function ghJson(args) {
  return JSON.parse(gh(args));
}

function parseMarker(body = "") {
  const match = MARKER_RE.exec(body);
  if (!match) return {};
  if (match[1] === "needs-human") return { marker: "needs-human" };
  return { marker: "agent-fixable", model: match[2], effort: match[3] };
}

// pr-ci.yml is the source of truth for what CI means, so only its runs count:
// another workflow's run on the same commit has no say in "is CI green".
const CI_WORKFLOW_NAME = "PR CI";

// pr-ci.yml gates this one job on the PR not being a draft, and every other job
// needs it. A run whose `changes` job was skipped therefore ran while the PR was
// a draft: all of its jobs skipped, which reads as a pass, and it tested
// nothing.
const DRAFT_GATED_JOB = "changes";

/**
 * The run whose verdict counts for a commit: the newest by creation. A re-run
 * keeps its run's createdAt, so re-running an older run (a draft run, say)
 * never displaces the run that superseded it, while a re-run of the newest run
 * reads back as that run's latest attempt.
 *
 * @param {{databaseId: number, createdAt: string}[]} runs
 * @returns {object|null}
 */
export function newestRun(runs = []) {
  const byCreation = [...runs].sort(
    (a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt) || b.databaseId - a.databaseId,
  );
  return byCreation[0] ?? null;
}

/**
 * Turns the head's newest PR CI run (`gh run view --json`, which carries the
 * latest attempt's jobs) into pr-automation.mjs's checks list.
 *
 * A head with no verdict - no run yet, or only a draft run - reads as one
 * pending entry, never as an empty list: decideReview's checksStatus treats an
 * empty list as vacuously green. A real run contributes its jobs plus one entry
 * for the run itself, pending until the run completes: dependent jobs get check
 * runs only once `changes` has finished, so a starting run briefly shows
 * `changes` alone, and that alone would read green.
 *
 * @param {{databaseId: number, status: string, conclusion?: string,
 *   attempt?: number, event?: string,
 *   jobs?: {name: string, status: string, conclusion?: string}[]}|null} run
 * @returns {{checks: {name: string, conclusion: string|null}[],
 *   ciRun: {id: number, status: string, attempt: number, event: string, draft: boolean}|null}}
 */
export function ciFromRun(run) {
  const noVerdict = [{ name: CI_WORKFLOW_NAME, conclusion: null }];
  if (!run) return { checks: noVerdict, ciRun: null };

  const jobs = run.jobs ?? [];
  // The run's own conclusion as well as the job's: for a few seconds after a
  // run completes, GitHub can list only some of its jobs, `changes` among the
  // missing, and the skipped rest would read as a pass. A run in which
  // `changes` ran never concludes skipped.
  const draft =
    run.conclusion === "skipped" ||
    jobs.some((job) => job.name === DRAFT_GATED_JOB && job.conclusion === "skipped");
  const ciRun = {
    id: run.databaseId,
    status: run.status,
    attempt: run.attempt ?? 1,
    event: run.event,
    draft,
  };
  if (draft) return { checks: noVerdict, ciRun };

  // A completed run or job without a conclusion is malformed. It must never
  // read as a pass, and failing says so sooner than waiting out CI_WAIT_LIMIT.
  const conclusionOf = (entry) => (entry.status === "completed" ? entry.conclusion || "failure" : null);
  return {
    checks: [
      ...jobs.map((job) => ({ name: job.name, conclusion: conclusionOf(job) })),
      { name: CI_WORKFLOW_NAME, conclusion: conclusionOf(run) },
    ],
    ciRun,
  };
}

// Left uncaught, a token that cannot read Actions crashes with Node's generic
// "Command failed" stack trace, and a shell pipeline (gh-pr-state.mjs |
// pr-automation.mjs) still feeds the empty stdout to the next stage, which
// fails again with an unrelated "Unexpected end of JSON input". Surface the
// actionable cause once, here, instead.
function ghActions(args) {
  try {
    return ghJson(args);
  } catch (err) {
    if (/Resource not accessible by (personal access token|integration)/.test(err.stderr ?? "")) {
      throw new Error(
        `gh ${args.slice(0, 2).join(" ")}: the token gh is authenticated with cannot read GitHub Actions ` +
          `runs. It needs Actions read access on this repository: a classic PAT with the repo scope, ` +
          `gh auth login's own token, or a fine-grained PAT granted Actions: Read-only.\n\n` +
          `Original error:\n${err.stderr}`,
      );
    }
    throw err;
  }
}

function fetchCi(headSha, ownerRepo) {
  const runs = ghActions([
    "run",
    "list",
    "--repo",
    ownerRepo,
    "--workflow",
    CI_WORKFLOW_NAME,
    "--commit",
    headSha,
    "--limit",
    "20",
    "--json",
    "databaseId,status,conclusion,createdAt,event,attempt",
  ]);
  const newest = newestRun(runs);
  if (!newest) return ciFromRun(null);
  // Status and jobs come from the same view, so a run that completes between
  // the list and the view is read whole rather than half from each.
  return ciFromRun(
    ghActions([
      "run",
      "view",
      String(newest.databaseId),
      "--repo",
      ownerRepo,
      "--json",
      "databaseId,status,conclusion,attempt,event,jobs",
    ]),
  );
}

function fetchThreads(owner, repo, prNumber) {
  const query = `
    query($owner: String!, $repo: String!, $pr: Int!, $cursor: String) {
      repository(owner: $owner, name: $repo) {
        pullRequest(number: $pr) {
          reviewThreads(first: 100, after: $cursor) {
            pageInfo { hasNextPage endCursor }
            nodes {
              id
              isResolved
              comments(first: 100) {
                nodes { body path line }
              }
            }
          }
        }
      }
    }
  `;

  const threads = [];
  let cursor = null;
  for (;;) {
    const args = [
      "api",
      "graphql",
      "-f",
      `query=${query}`,
      "-f",
      `owner=${owner}`,
      "-f",
      `repo=${repo}`,
      "-F",
      `pr=${prNumber}`,
    ];
    if (cursor) args.push("-f", `cursor=${cursor}`);
    const envelope = ghJson(args);
    const page = envelope.data.repository.pullRequest.reviewThreads;
    for (const node of page.nodes) {
      const comment = node.comments.nodes[0] ?? {};
      const { marker, model, effort } = parseMarker(comment.body);
      threads.push({
        id: node.id,
        isResolved: node.isResolved,
        marker,
        model,
        effort,
        body: comment.body,
        isInline: comment.path != null,
        // Every comment in the thread, not just the finding: the fixer's
        // reply carries the fixer-attempts marker, and it lives in-thread
        // (under the finding it answers) rather than as a standalone
        // top-level comment that renders as an empty box on the PR.
        comments: node.comments.nodes.map((entry) => ({ body: entry.body })),
      });
    }
    if (!page.pageInfo.hasNextPage) break;
    cursor = page.pageInfo.endCursor;
  }
  return threads;
}

// postFinding (post-review-findings.mjs) falls back to a plain top-level PR
// comment when a finding has no file/line, or when GitHub rejects its
// file/line as outside the diff. Those findings carry a marker but live
// outside reviewThreads entirely, so fetchThreads never sees them; without
// this, they're invisible to selectAllFixes and to decideReview's merge gate
// (issue #66). Each markered top-level comment becomes a synthetic thread
// alongside the real ones. It is never "resolved" the way a review thread
// is - finish-fix.mjs marks it handled by editing its marker to a spent
// form instead, which is why isResolved is always false here.
export function parseGeneralFindings(comments) {
  const findings = [];
  for (const comment of comments) {
    const { marker, model, effort } = parseMarker(comment.body);
    if (!marker) continue;
    findings.push({
      id: `${GENERAL_COMMENT_ID_PREFIX}${comment.id}`,
      isResolved: false,
      marker,
      model,
      effort,
      body: comment.body,
      isInline: false,
      comments: [{ body: comment.body }],
    });
  }
  return findings;
}

// The fixer-attempts marker is written into the fixer's in-thread reply, so
// review-thread comments are scanned alongside the PR's top-level comments.
// Top-level comments are still read because runs before that change wrote the
// marker as its own (visually empty) PR comment; counting both keeps the cap
// correct on a PR that straddles the change.
/**
 * Every head sha a review round has recorded on this PR, in comment order.
 *
 * @param {{body?: string}[]} comments - the PR's top-level comments.
 * @returns {string[]}
 */
export function parseReviewedShas(comments) {
  const shas = [];
  for (const comment of comments) {
    for (const match of (comment.body ?? "").matchAll(REVIEWED_RE)) {
      shas.push(match[1]);
    }
  }
  return shas;
}

/**
 * How many ci-fix rounds this PR has already spent: the highest round recorded,
 * not the marker count, so a re-posted comment cannot lower it.
 *
 * @param {{body?: string}[]} comments - the PR's top-level comments.
 * @returns {number}
 */
export function parseCiFixRounds(comments) {
  let rounds = 0;
  for (const comment of comments) {
    for (const match of (comment.body ?? "").matchAll(CI_FIX_RE)) {
      rounds = Math.max(rounds, Number(match[1]));
    }
  }
  return rounds;
}

export function fetchAttempts(comments) {
  let attempts = 0;
  for (const comment of comments) {
    const match = ATTEMPTS_RE.exec(comment.body ?? "");
    if (match) attempts = Math.max(attempts, Number(match[1]));
  }
  return attempts;
}

export function gatherState(prNumber, { owner, repo }) {
  const pr = ghJson([
    "pr",
    "view",
    String(prNumber),
    "--json",
    "isDraft,isCrossRepository,labels,comments,headRefOid,mergeable",
  ]);

  const threads = [...fetchThreads(owner, repo, prNumber), ...parseGeneralFindings(pr.comments)];
  const threadComments = threads.flatMap((thread) => thread.comments ?? []);
  const { checks, ciRun } = fetchCi(pr.headRefOid, `${owner}/${repo}`);

  return {
    isDraft: pr.isDraft,
    isFork: pr.isCrossRepository,
    // Forks are the only push-ineligibility this script detects up front.
    // A protected or foreign branch within the same repo is caught at
    // runtime when the fix round's push is rejected.
    canPush: true,
    // The head `checks` was read for.
    headSha: pr.headRefOid,
    // GitHub runs no pull_request workflow for a PR that conflicts with its
    // base, so a CONFLICTING PR has no verdict coming.
    mergeable: pr.mergeable,
    checks,
    // Read by derive-phase.mjs to tell "no run that can carry a verdict" from
    // "a run in progress", and by ticket-afk.sh's ci-fix phase for the failed
    // run's log.
    ciRun,
    threads,
    labels: pr.labels.map((label) => label.name),
    attempts: Math.max(fetchAttempts(pr.comments), fetchAttempts(threadComments)),
    // Read by ticket-afk.sh's phase derivation, ignored by decideReview and
    // selectAllFixes - the pure decision module has no notion of a review
    // round, and gains none from this.
    reviewedShas: parseReviewedShas(pr.comments),
    ciFixRounds: parseCiFixRounds(pr.comments),
  };
}

function main() {
  const [, , prNumber, ownerRepo] = process.argv;
  if (!prNumber || !ownerRepo) {
    throw new Error("usage: node gh-pr-state.mjs <pr-number> <owner>/<repo>");
  }
  const [owner, repo] = ownerRepo.split("/");
  const state = gatherState(prNumber, { owner, repo });
  process.stdout.write(`${JSON.stringify(state, null, 2)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
