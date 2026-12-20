// GitHub supplies current PR and CI metadata. Only the operator's private
// record supplies decisions, finding dispositions and retry budgets.
import { readRecord } from "./review-records.mjs";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const MARKER_RE = /<!--\s*pr-automation:\s*(agent-fixable model=(\S+) effort=(\S+)|needs-human)\s*-->/;

// Shared with finish-fix.mjs, which strips this prefix back off to recover
// the comment's GraphQL id for markGeneralCommentSpent - a single source of
// truth for the id shape keeps producer and consumer from drifting apart.
export const GENERAL_COMMENT_ID_PREFIX = "comment:";

function gh(args) {
  return execFileSync("gh", args, { encoding: "utf8", maxBuffer: 16 * 1024 * 1024 });
}

function ghJson(args) {
  return JSON.parse(gh(args));
}

// pr-ci.yml is the source of truth for what CI means, so only its runs count:
// another workflow's run on the same commit has no say in "is CI green".
const CI_WORKFLOW_NAME = "PR CI";

// pr-ci.yml gates this job on the PR not being a draft. A draft skips the
// test jobs and deliberately fails the aggregate check. It has no test verdict.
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
 *   jobs?: {name: string, status: string, conclusion?: string}[]}|null} run
 * @returns {{checks: {name: string, conclusion: string|null}[],
 *   ciRun: {id: number, status: string, draft: boolean}|null}}
 */
export function ciFromRun(run) {
  const noVerdict = [{ name: CI_WORKFLOW_NAME, conclusion: null }];
  if (!run) return { checks: noVerdict, ciRun: null };

  const jobs = run.jobs ?? [];
  // The run's own conclusion as well as the job's: for a few seconds after a
  // run completes, GitHub can list only some of its jobs, `changes` among the
  // missing, and the skipped rest would read as a pass. A run in which
  // `changes` ran never concludes skipped.
  const changes = jobs.find(job => job.name === DRAFT_GATED_JOB);
  const draft = run.conclusion === "skipped" || changes?.conclusion === "skipped";
  const ciRun = { id: run.databaseId, status: run.status, draft };
  // A draft may list only its failed aggregate or skipped test jobs before
  // its skipped changes job appears. Wait to distinguish a real test failure.
  const possiblyDraft = !changes && jobs.length > 0 &&
    jobs.every(job => job.name === "PR checks" || job.conclusion === "skipped");
  if (possiblyDraft ||
      run.conclusion === "neutral" ||
      (run.conclusion === "success" && changes?.conclusion !== "success")) {
    return { checks: noVerdict, ciRun };
  }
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

// The same commit can have unrelated PRs, manual runs or push runs. The
// workflow endpoint fixes the file, and the PR association fixes the target.
export function prRun(runs, identity, head) {
  return newestRun(runs.filter((run) =>
    run.event === "pull_request" && run.head_sha === head &&
    run.head_repository?.full_name === identity.repository &&
    run.pull_requests?.some((pr) => pr.number === identity.pr &&
      pr.base?.ref === identity.base && pr.head?.ref === identity.branch && pr.head.sha === head)
  ).map((run) => ({ databaseId: run.id, createdAt: run.created_at })));
}

function fetchCi(head, identity) {
  const { repository } = identity;
  const data = ghActions(["api",
    `repos/${repository}/actions/workflows/pr-ci.yml/runs?event=pull_request&head_sha=${head}&per_page=100`]);
  const newest = prRun(data.workflow_runs, identity, head);
  if (!newest) return ciFromRun(null);
  if (!Number.isSafeInteger(newest.databaseId) || newest.databaseId < 1 || !Number.isFinite(Date.parse(newest.createdAt))) {
    throw new Error("Missing PR CI run identity");
  }
  const run = ghActions(["run", "view", String(newest.databaseId), "--repo", repository, "--json",
    "databaseId,status,conclusion,jobs,headSha,event"]);
  if (run.databaseId !== newest.databaseId || run.headSha !== head || run.event !== "pull_request") {
    throw new Error("PR CI run changed during observation");
  }
  return ciFromRun(run);
}

export function gatherState(prNumber, { owner, repo }) {
  const repository = `${owner}/${repo}`;
  const pr = ghJson(["pr", "view", String(prNumber), "--repo", repository, "--json",
    "isDraft,isCrossRepository,labels,headRefOid,mergeable,id,number,state,headRefName,baseRefName" +
    (process.env.TICKET_REVISION ? ",title,body" : "")]);

  if (pr.number !== Number(prNumber) || pr.state !== "OPEN" ||
      typeof pr.isDraft !== "boolean" || typeof pr.isCrossRepository !== "boolean" ||
      !/^[a-f0-9]{40}$/.test(pr.headRefOid)) {
    throw new Error("Missing or inconsistent PR metadata");
  }
  const identity = { repository, pr: pr.number, id: pr.id, branch: pr.headRefName, base: pr.baseRefName };
  const record = readRecord(identity);
  const { checks, ciRun } = fetchCi(pr.headRefOid, identity);
  const publication = process.env.TICKET_REVISION && JSON.parse(readFileSync(resolve(process.env.RUNNER_TEMP, "publication.json")));
  return {
    ...record,
    ...(process.env.TICKET_REVISION ? { title: pr.title, body: pr.body } : {}),
    headSha: pr.headRefOid,
    isDraft: pr.isDraft,
    isFork: pr.isCrossRepository,
    canPush: !pr.isCrossRepository,
    mergeable: pr.mergeable,
    checks,
    ciRun,
    labels: pr.labels.map((label) => label.name),
    reviewedShas: record.review && !record.review.spent &&
      (!process.env.TICKET_REVISION || (record.review.revision === process.env.TICKET_REVISION && record.review.base === publication.base)) ? [record.review.sha] : [],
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
