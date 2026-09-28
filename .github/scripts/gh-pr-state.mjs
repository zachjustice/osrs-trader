// Gathers the `gh`-shaped state object that is the boundary described in
// docs/agents/pr-workflow.md: this script's only job is turning `gh`/GraphQL
// output into the plain object pr-automation.mjs's decideReview and
// selectNextFix expect. No decision logic lives here - a thread's marker is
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

// `gh pr checks --json` reports a `bucket` (pass|fail|pending|cancel|skipping),
// which maps far more directly onto pr-automation.mjs's conclusion vocabulary
// than the raw check-run `state` string does.
const BUCKET_TO_CONCLUSION = {
  pass: "success",
  skipping: "skipped",
  pending: null,
  fail: "failure",
  cancel: "failure",
};

export function checkBucketConclusion(bucket) {
  return Object.hasOwn(BUCKET_TO_CONCLUSION, bucket)
    ? BUCKET_TO_CONCLUSION[bucket]
    : "failure";
}

// Only pr-ci.yml's own checks count as "CI" - pr-ci.yml is the source of
// truth for what CI means (see docs/agents/pr-workflow.md). `gh pr checks`
// otherwise returns every check-run on the PR, including PR Reviewer's and
// PR Fixer's own jobs (they register as check-runs too), which would let
// this workflow's own in-progress or failed run poison its read of "is CI
// green" with itself.
const CI_WORKFLOW_NAME = "PR CI";

function fetchChecks(prNumber) {
  let checks;
  try {
    checks = ghJson(["pr", "checks", String(prNumber), "--json", "name,bucket,workflow"]);
  } catch (err) {
    // `gh pr checks` exits non-zero when checks are failing/pending, but
    // still prints the JSON we asked for on stdout. A PR with no checks
    // configured at all is a third case: stdout is empty and a plain-text
    // message goes to stderr instead - treat that as zero checks (green,
    // per checksStatus's vacuous case in pr-automation.mjs) rather than
    // crashing the decide job.
    if (err.stdout) {
      checks = JSON.parse(err.stdout);
    } else if (/no checks reported/.test(err.stderr ?? "")) {
      checks = [];
    } else if (/Resource not accessible by (personal access token|integration)/.test(err.stderr ?? "")) {
      // `gh pr checks` resolves via GraphQL's statusCheckRollup, which is
      // gated by `checks:read` - a permission GitHub does not let a
      // user-created fine-grained PAT hold at all (only classic PATs or a
      // GitHub App's own token can have it; see
      // https://github.com/cli/cli/pull/12653#issuecomment-4032229048).
      // PR_AUTOMATION_TOKEN must be a classic PAT with `repo` scope for this
      // reason. Left uncaught, this crashes with Node's generic
      // "Command failed" stack trace, and the decide job's shell pipeline
      // (gh-pr-state.mjs | jq | pr-automation.mjs) still feeds the empty
      // stdout to the next stage, which fails again with an unrelated
      // "Unexpected end of JSON input". Surface the actionable cause once,
      // here, instead.
      throw new Error(
        `gh pr checks: PR_AUTOMATION_TOKEN cannot read check status (GraphQL statusCheckRollup ` +
          `permission denied). It must be a classic PAT with the repo scope - fine-grained PATs ` +
          `cannot be granted checks:read at all.\n\nOriginal error:\n${err.stderr}`,
      );
    } else {
      throw err;
    }
  }
  return checks
    .filter((check) => check.workflow === CI_WORKFLOW_NAME)
    .map((check) => ({
      name: check.name,
      conclusion: checkBucketConclusion(check.bucket),
    }));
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
// this, they're invisible to selectNextFix and to decideReview's merge gate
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
    "isDraft,isCrossRepository,labels,comments",
  ]);

  const threads = [...fetchThreads(owner, repo, prNumber), ...parseGeneralFindings(pr.comments)];
  const threadComments = threads.flatMap((thread) => thread.comments ?? []);

  return {
    isDraft: pr.isDraft,
    isFork: pr.isCrossRepository,
    // Forks are the only push-ineligibility this script detects up front.
    // A protected or foreign branch within the same repo is caught at
    // runtime when the fixer's push is rejected, per docs/agents/pr-workflow.md.
    canPush: true,
    checks: fetchChecks(prNumber),
    threads,
    labels: pr.labels.map((label) => label.name),
    attempts: Math.max(fetchAttempts(pr.comments), fetchAttempts(threadComments)),
    // Read by ticket-afk.sh's phase derivation, ignored by decideReview and
    // selectNextFix - the pure decision module has no notion of a review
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
