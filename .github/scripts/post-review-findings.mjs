// Posts each finding from a schema-validated review-findings.schema.json
// payload as its own PR comment, ending in exactly one invisible
// pr-automation marker. The marker is rendered
// here from the schema-validated fixModel/fixEffort fields rather than
// trusted verbatim from Codex output, so a malformed marker never reaches a
// posted comment. pr-automation.mjs still re-validates model/effort at fix
// time, since a comment is editable after the fact by anyone with write
// access.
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
  process.stdout.write(result.stdout);
  if (!result.ok) {
    process.stderr.write(result.stderr);
    throw new Error(`gh ${args.slice(0, 2).join(" ")} failed`);
  }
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

/**
 * The review round's own durable record: a visible one-liner plus the marker
 * gh-pr-state.mjs's parseReviewedShas reads back. ticket-afk.sh's phase loop
 * keeps no state file, so this comment is the only thing that distinguishes
 * "PR opened, never reviewed" from "reviewed, nothing found" after a relaunch.
 *
 * @param {{sha: string, provider?: string, count?: number}} args
 */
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

function postGeneralComment(prNumber, body) {
  gh(["pr", "comment", String(prNumber), "--body", body]);
}

function postFinding(prNumber, commitSha, finding) {
  const body = `${finding.summary}\n\n${renderMarker(finding)}`;

  if (!(finding.file && finding.line)) {
    postGeneralComment(prNumber, body);
    return;
  }

  const result = ghCapture([
    "api",
    `repos/{owner}/{repo}/pulls/${prNumber}/comments`,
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
    process.stdout.write(result.stdout);
    return;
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
  postGeneralComment(prNumber, `_(${finding.file}:${finding.line}, outside the diff)_\n\n${body}`);
}

function main() {
  const [, , prNumber, commitSha, findingsPath] = process.argv;
  if (!prNumber || !commitSha || !findingsPath) {
    throw new Error(
      "usage: node post-review-findings.mjs <pr-number> <head-sha> <findings.json>",
    );
  }
  const payload = JSON.parse(readFileSync(findingsPath, "utf8"));
  // A review that never saw the code has nothing to record. Its reviewed marker
  // would pass the head as clean, so refuse before posting anything; the head
  // stays unreviewed and the driver retries it.
  if (payload.abortReason) {
    throw new Error(`the review could not be carried out (${payload.abortReason}); nothing to post`);
  }
  for (const finding of payload.findings) {
    postFinding(prNumber, commitSha, finding);
  }

  // Posted last, and only once every finding is on the PR: the marker means
  // "this head's findings are all recorded", so a crash partway through must
  // leave the head looking un-reviewed rather than falsely complete.
  postGeneralComment(
    prNumber,
    buildReviewedComment({
      sha: commitSha,
      provider: process.env.AGENT_PROVIDER,
      count: payload.findings.length,
    }),
  );
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
