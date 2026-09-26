// Usage-limit detection and reset-time parsing for ticket-afk.sh's phase loop
// (plans/2026_09_26-ticket-afk-phase-loop.md, step 5).
//
// Two invariants live here, and they are why this is a tested module rather
// than a grep in bash:
//
//   1. Detection reads the agent's OUTPUT, never its exit status. Both CLIs
//      exit non-zero for a dozen unrelated reasons that genuinely deserve a
//      human, and `claude -p` can print its limit message and still exit 0.
//   2. A usage limit must never reach the driver's hand_back. Over-matching
//      costs a needless 10-minute wait; under-matching burns a ticket by
//      stripping ready-for-agent over a transient quota. The signature is
//      therefore a set of phrases an engine only ever emits about ITSELF -
//      "rate limit exceeded", not the substring "rate limit", which this
//      repo's own tickets (#94's replay detection, #6's request budgets)
//      discuss constantly.
//
// The caller passes the TAIL of the transcript, not all of it: a CLI's fatal
// limit message is the last thing it prints, while an agent discussing limits
// does so in the body of its work.
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { readFileSync } from "node:fs";

// Never spin: a reset time already past (stale log, clock skew) still waits a
// minute before retrying.
export const MIN_WAIT_SECONDS = 60;
// Never park: a garbage far-future timestamp must not sleep for a week. Past
// this the driver just retries and re-reads the engine's answer.
export const MAX_WAIT_SECONDS = 6 * 60 * 60;

const LIMIT_SIGNATURES = [
  /usage limit/i,
  /\blimit reached\b/i,
  /purchase more credits/i,
  /upgrade to (pro|plan|max)\b/i,
  /rate limit exceeded/i,
  /quota exceeded/i,
];

/**
 * Whether this output is an engine reporting its own subscription limit.
 *
 * @param {string} text - the tail of the agent's combined output.
 */
export function isUsageLimit(text = "") {
  return LIMIT_SIGNATURES.some((signature) => signature.test(text));
}

// `claude -p`'s own form: "Claude AI usage limit reached|1759000000". Seconds
// or milliseconds, both seen.
const EPOCH_RE = /\|\s*(\d{10}|\d{13})\b/g;
// Codex's form: "Try again at 2026-09-26T17:00:00Z".
const ISO_RE = /\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2})?(?:Z|[+-]\d{2}:?\d{2})?/g;
// "Try again in 2 hours 15 minutes", "retry in 90m".
const RELATIVE_RE = /\bin\s+((?:\d+\s*(?:hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)\b[\s,and]*)+)/gi;
const COMPONENT_RE = /(\d+)\s*(hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)\b/gi;

const UNIT_SECONDS = { h: 3600, m: 60, s: 1 };

function lastMatch(text, re) {
  let last = null;
  for (const match of text.matchAll(re)) last = match;
  return last;
}

function clamp(seconds) {
  if (!Number.isFinite(seconds)) return null;
  return Math.min(MAX_WAIT_SECONDS, Math.max(MIN_WAIT_SECONDS, Math.round(seconds)));
}

function absoluteMs(text) {
  const epoch = lastMatch(text, EPOCH_RE);
  if (epoch) {
    const digits = epoch[1];
    return digits.length === 13 ? Number(digits) : Number(digits) * 1000;
  }
  const iso = lastMatch(text, ISO_RE);
  if (iso) {
    const parsed = Date.parse(iso[0]);
    if (!Number.isNaN(parsed)) return parsed;
  }
  return null;
}

function relativeSeconds(text) {
  const phrase = lastMatch(text, RELATIVE_RE);
  if (!phrase) return null;
  let seconds = 0;
  for (const [, amount, unit] of phrase[1].matchAll(COMPONENT_RE)) {
    seconds += Number(amount) * UNIT_SECONDS[unit[0].toLowerCase()];
  }
  return seconds > 0 ? seconds : null;
}

/**
 * Seconds to wait before retrying, or null when the message names no reset
 * time and the caller should fall back to its own retry interval.
 *
 * An absolute reset time wins over a relative duration: engines print the
 * vaguer "try again in a few minutes" alongside a precise reset stamp, and the
 * stamp is the one that is actually true. Within a kind, the LAST occurrence
 * wins, because a transcript can carry a stale earlier limit message.
 *
 * @param {string} text - the tail of the agent's combined output.
 * @param {{now?: number}} [options]
 */
export function parseResetDelaySeconds(text = "", { now = Date.now() } = {}) {
  const resetAt = absoluteMs(text);
  if (resetAt != null) return clamp((resetAt - now) / 1000);

  const relative = relativeSeconds(text);
  if (relative != null) return clamp(relative);

  return null;
}

// CLI: prints the delay in seconds, or nothing when none could be parsed, so
// bash can do `delay="$(node parse-limit-reset.mjs delay log)"` and test -n.
function main() {
  const [, , command, path] = process.argv;
  if (!command || !path) {
    throw new Error("usage: node parse-limit-reset.mjs <delay|is-limit> <file>");
  }
  const text = readFileSync(path, "utf8");
  if (command === "is-limit") {
    process.exit(isUsageLimit(text) ? 0 : 1);
  }
  if (command !== "delay") {
    throw new Error("usage: node parse-limit-reset.mjs <delay|is-limit> <file>");
  }
  const delay = parseResetDelaySeconds(text);
  if (delay != null) process.stdout.write(`${delay}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
