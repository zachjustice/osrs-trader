// Record the review only after every publication has a GitHub receipt.
// Routing fields always come from the validated payload, never comment text.
import { recordReview } from "./review-records.mjs";
import { GENERAL_COMMENT_ID_PREFIX } from "./gh-pr-state.mjs";
import { validate } from "./validate-review-findings.mjs";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const GH_ATTEMPTS = 4;
const GH_RETRY_DELAY_MS = 5000;

// Transport failures and GitHub 5xx answers, which a retry can outlast. Without
// this, one network blip fails the review phase and hands the ticket back.
export function isTransientGhError(stdout, stderr) {
  return /TLS handshake timeout|i\/o timeout|connection (reset|refused)|no such host|unexpected EOF|\(HTTP 5\d\d\)/i.test(
    `${stdout}\n${stderr}`,
  );
}

function gh(args) {
  const result = ghCapture(args);
  if (!result.ok) {
    process.stderr.write(result.stderr);
    throw new Error(`gh ${args.slice(0, 2).join(" ")} failed`);
  }
  return JSON.parse(result.stdout);
}

// Captures rather than inheriting stdio, so postFinding can tell an
// unresolvable-anchor 422 apart from every other failure.
function ghCapture(args) {
  for (let attempt = 1; ; attempt++) {
    try {
      const stdout = execFileSync("gh", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
      return { ok: true, stdout };
    } catch (err) {
      const result = { ok: false, stdout: err.stdout ?? "", stderr: err.stderr ?? String(err.message) };
      if (attempt >= GH_ATTEMPTS || !isTransientGhError(result.stdout, result.stderr)) return result;
      console.warn(`gh ${args.slice(0, 2).join(" ")} failed (attempt ${attempt}/${GH_ATTEMPTS}), retrying...`);
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, GH_RETRY_DELAY_MS);
    }
  }
}

// GitHub's pull-request review-comment API only accepts an anchor that falls
// within the PR's diff context, and it rejects the two ways a finding can
// miss that context with two DIFFERENT field names in the same 422 shape:
// `pull_request_review_thread.line` when the path is in the diff but the line
// is outside every hunk (e.g. a stale doc comment a few lines from the real
// change), and `pull_request_review_thread.path` when the PR doesn't touch
// that file at all (e.g. a reviewer citing prose in an unmodified package).
// Both are routine reviewer misses, not bugs in this script, so both fall
// back to a general comment rather than aborting every other finding in the
// batch. `gh api` on a non-2xx response writes the diagnostic
// ("gh: Validation Failed (HTTP 422)") to stderr but the actual JSON error
// body - the only place the field name appears - to stdout, so both streams
// have to be checked here.
export function isUnresolvableAnchorError(stdout, stderr) {
  const combined = `${stdout}\n${stderr}`;
  return (
    /pull_request_review_thread\.(line|start_line|path)/.test(combined) &&
    /could not be resolved/i.test(combined)
  );
}

export function buildReviewedComment({ sha, provider = "unknown", count = 0 }) {
  const findings =
    count === 0 ? "no findings" : `${count} finding${count === 1 ? "" : "s"}`;
  return [
    `Reviewed \`${sha.slice(0, 12)}\` via \`${provider}\`: ${findings}.`,
    "",
    `<!-- pr-automation: reviewed sha=${sha} -->`,
  ].join("\n");
}

function renderMarker(finding) {
  if (finding.disposition === "agent-fixable") {
    return `<!-- pr-automation: agent-fixable model=${finding.fixModel} effort=${finding.fixEffort} -->`;
  }
  return "<!-- pr-automation: needs-human -->";
}

function postGeneralComment(identity, body) {
  const response = gh(["api", `repos/${identity.repository}/issues/${identity.pr}/comments`, "-f", `body=${body}`]);
  if (!response.node_id || response.body !== body) throw new Error("Missing or inconsistent comment receipt");
  return { id: response.node_id, body };
}

// A REST review-comment receipt identifies a comment, whereas replies and
// approvals need its enclosing GraphQL thread. Match only by the root ID.
function inlineThread(identity, commentId) {
  const query = `query FindingThread($id: ID!, $endCursor: String) {
    node(id: $id) { ... on PullRequest {
      reviewThreads(first: 100, after: $endCursor) {
        pageInfo { hasNextPage endCursor }
        nodes { id comments(first: 1) { nodes { id } } }
      }
    } }
  }`;
  const pages = gh(["api", "graphql", "--paginate", "--slurp", "-f", `query=${query}`, "-f", `id=${identity.id}`]);
  const threads = pages.flatMap((page) => page.data.node.reviewThreads.nodes)
    .filter((thread) => thread.comments.nodes[0]?.id === commentId);
  if (threads.length !== 1 || !threads[0].id) throw new Error("Could not confirm published review thread");
  return threads[0].id;
}

function postFinding(identity, commitSha, finding) {
  const prNumber = identity.pr;
  const general = (body) => {
    const receipt = postGeneralComment(identity, body);
    return { id: GENERAL_COMMENT_ID_PREFIX + receipt.id, body, isInline: false };
  };
  const body = `${finding.summary}\n\n${renderMarker(finding)}`;

  if (!(finding.file && finding.line)) {
    return general(body);
  }

  const result = ghCapture([
    "api",
    `repos/${identity.repository}/pulls/${prNumber}/comments`,
    "-f",
    `body=${body}`,
    "-f",
    `commit_id=${commitSha}`,
    "-f",
    `path=${finding.file}`,
    "-F",
    `line=${finding.line}`,
    "-f",
    "side=RIGHT",
  ]);

  if (result.ok) {
    const receipt = JSON.parse(result.stdout);
    if (!receipt.node_id || receipt.body !== body) throw new Error("Missing or inconsistent inline receipt");
    process.stdout.write(result.stdout);
    return { id: inlineThread(identity, receipt.node_id), body, isInline: true };
  }

  if (!isUnresolvableAnchorError(result.stdout, result.stderr)) {
    process.stdout.write(result.stdout);
    process.stderr.write(result.stderr);
    throw new Error(`gh api pulls/comments failed for ${finding.file}:${finding.line}`);
  }

  // Plain stderr rather than a `::warning::` workflow command, for the same
  // reason run-agent.sh dropped its own: the driver runs this in a terminal.
  console.warn(
    `warning: ${finding.file}:${finding.line} isn't part of PR #${prNumber}'s diff; posting as a general comment instead.`,
  );
  return general(`_(${finding.file}:${finding.line}, outside the diff)_\n\n${body}`);
}

function main() {
  const [, , prNumber, commitSha, findingsPath, statePath] = process.argv;
  const state = JSON.parse(readFileSync(statePath, "utf8"));
  if (state.identity.pr !== Number(prNumber) || state.headSha !== commitSha || state.isFork) {
    throw new Error("Review target changed");
  }
  const payload = JSON.parse(readFileSync(findingsPath, "utf8"));
  const schema = JSON.parse(readFileSync(new URL("./review-findings.schema.json", import.meta.url), "utf8"));
  if (validate(schema, payload) || payload.abortReason) throw new Error("Incomplete review");
  // The public marker provides a receipt. Keep worker prose in the signed
  // record so the next fixer gets the finding without publishing diagnostics.
  const revision = process.env.TICKET_REVISION;
  const threads = payload.findings.map((finding, index) => ({
    ...postFinding(state.identity, commitSha, revision ? {
      ...finding, file: null, line: null, summary: `Review finding ${index + 1}. Details are in the private review record.`,
    } : finding),
    ...(revision ? { detail: JSON.stringify(finding) } : {}),
    isResolved: false, marker: finding.disposition, model: finding.fixModel, effort: finding.fixEffort,
  }));
  const receipt = postGeneralComment(state.identity, buildReviewedComment({
    sha: commitSha, provider: process.env.AGENT_PROVIDER, count: threads.length,
  }));
  if (revision) {
    receipt.revision = revision;
    receipt.base = JSON.parse(readFileSync(resolve(process.env.RUNNER_TEMP, "publication.json"))).base;
  }
  recordReview(state, receipt, threads);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
