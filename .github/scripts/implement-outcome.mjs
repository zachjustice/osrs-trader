// Decide whether an implement run produced a change that can enter PR review.
// The agent's prose is diagnostic; the process result and git state are facts.
// A reported blocker is authoritative even when partial work was committed.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

function finalReport(transcript) {
  const lines = transcript.trimEnd().split(/\r?\n/).slice(-20).map((line) => line.trim());
  const outcomeIndex = lines.findLastIndex((line) => /^OUTCOME: (complete|blocked)$/.test(line));
  const outcome = outcomeIndex < 0 ? null : lines[outcomeIndex];
  // A later complete report supersedes an earlier blocker in the transcript.
  const blockerLines = outcomeIndex < 0 ? lines : lines.slice(outcomeIndex + 1);
  const blocker = blockerLines.findLast((line) => /^BLOCKER: \S/.test(line));
  return {
    outcome: outcome?.slice("OUTCOME: ".length) ?? null,
    blocker: blocker?.slice("BLOCKER: ".length) ?? null,
    legacyStop: lines.at(-1) === "<promise>STOP</promise>",
  };
}

/** Return the implement phase's action from the agent report and observed state. */
export function decideImplement({ transcript = "", exitStatus, hasCommits, clean }) {
  const report = finalReport(transcript);
  if (report.outcome === "blocked" || report.blocker) {
    return {
      action: "hand-back",
      reason: report.blocker || "implement agent reported a blocker without a reason",
    };
  }
  if (exitStatus !== 0) {
    return { action: "hand-back", reason: `implement agent exited non-zero (${exitStatus})` };
  }
  if (!hasCommits) {
    return { action: "hand-back", reason: "implement agent made no commits" };
  }
  if (!clean) {
    return { action: "hand-back", reason: "implement worktree has uncommitted changes" };
  }
  return {
    action: "advance",
    reason: report.legacyStop
      ? "ignored an unexplained STOP tag; committed change will enter PR review"
      : "committed change will enter PR review",
  };
}

// CLI: node implement-outcome.mjs <transcript> <exit-status> <has-commits> <clean>
function main() {
  const [, , transcriptPath, status, commits, clean] = process.argv;
  if (!transcriptPath || !/^\d+$/.test(status ?? "") || !["true", "false"].includes(commits)
      || !["true", "false"].includes(clean)) {
    throw new Error("usage: node implement-outcome.mjs <transcript> <exit-status> <has-commits> <clean>");
  }
  let transcript = "";
  try {
    transcript = readFileSync(transcriptPath, "utf8");
  } catch (error) {
    // A failed agent run publishes no transcript; its exit status still decides.
    if (error.code !== "ENOENT") throw error;
  }
  const decision = decideImplement({
    transcript,
    exitStatus: Number(status),
    hasCommits: commits === "true",
    clean: clean === "true",
  });
  process.stdout.write(`${JSON.stringify(decision)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
