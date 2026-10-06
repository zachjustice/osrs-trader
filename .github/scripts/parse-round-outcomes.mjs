// Turns one batched fix round's agent transcript into the per-finding results
// finish-fix.mjs's runBatch needs.
//
// ticket-afk.sh's fix phase answers a whole review round in one agent run
// (plans/2026_09_26-ticket-afk-phase-loop.md, step 4), so the run has to report
// an outcome per finding. The prompt that asks for it is
// .github/prompts/pr-fix-round.md.
//
// Every guarantee here is fail-safe in the same direction: the output always
// has exactly one entry per finding the round selected, and any finding the
// agent dropped, mangled, or reported with an unrecognized outcome comes back
// `failed` -- which routes the PR to a human rather than resolving a finding
// nobody fixed.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

// Lax on purpose: the block may be fenced, and the agent's prose may continue
// after it. Only the bracketed array is parsed.
const OUTCOMES_RE = /OUTCOMES:\s*(?:```(?:json)?\s*)?\[/g;

const MISSING_NOTE = "The agent's report did not cover this finding.";

// A note can itself hold a `]` (`panels[name].path`), so the array's end is not
// the first `]` after it: try each one in turn until the slice parses. Prose
// after the block can never complete the array, because the shortest slice that
// parses wins.
function arrayAt(transcript, start) {
  for (let end = transcript.indexOf("]", start); end !== -1; end = transcript.indexOf("]", end + 1)) {
    try {
      const candidate = JSON.parse(transcript.slice(start, end + 1));
      if (Array.isArray(candidate)) return candidate;
    } catch {
      // Not the end yet, or not JSON at all; keep extending.
    }
  }
  return null;
}

function lastReportedArray(transcript) {
  let parsed = [];
  for (const match of transcript.matchAll(OUTCOMES_RE)) {
    // A malformed block is not a report. Keep whatever earlier block parsed,
    // and let any finding it fails to cover default to failed below.
    const candidate = arrayAt(transcript, match.index + match[0].length - 1);
    if (candidate) parsed = candidate;
  }
  return parsed;
}

// The reply body renders the note inline under the finding, which is why the
// round prompt asks for a one-line note; a multi-line one is flattened rather
// than rejected.
function oneLine(note) {
  return String(note ?? "").replace(/\s+/g, " ").trim();
}

/**
 * @param {string} transcript - the agent's combined output for the round.
 * @param {string[]} threadIds - the findings the round selected, in order.
 * @returns {{threadId: string, outcome: "fixed"|"failed", note: string}[]}
 *   exactly one entry per threadId, in threadIds order.
 */
export function parseRoundOutcomes(transcript = "", threadIds = []) {
  const reported = new Map();
  for (const entry of lastReportedArray(transcript)) {
    if (entry && typeof entry.threadId === "string") reported.set(entry.threadId, entry);
  }

  return threadIds.map((threadId) => {
    const entry = reported.get(threadId);
    if (!entry) return { threadId, outcome: "failed", note: MISSING_NOTE };
    const fixed = entry.outcome === "fixed";
    return {
      threadId,
      outcome: fixed ? "fixed" : "failed",
      note: oneLine(entry.note) || (fixed ? "" : MISSING_NOTE),
    };
  });
}

// CLI: node parse-round-outcomes.mjs <transcript> <threadIds.json> > results.json
function main() {
  const [, , transcriptPath, threadIdsPath] = process.argv;
  if (!transcriptPath || !threadIdsPath) {
    throw new Error("usage: node parse-round-outcomes.mjs <transcript> <thread-ids.json>");
  }
  const threadIds = JSON.parse(readFileSync(threadIdsPath, "utf8"));
  const transcript = readFileSync(transcriptPath, "utf8");
  process.stdout.write(`${JSON.stringify(parseRoundOutcomes(transcript, threadIds), null, 2)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
