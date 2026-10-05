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
  // `claude -p`'s actual current wording for its 5-hour/weekly cap (observed on
  // ticket #87: "You've hit your session limit · resets 9:30pm
  // (America/New_York)"). Distinct from "usage limit" above, and "hit ...
  // limit" is kept general because the cap this names (session, weekly, 5-hour)
  // is a Claude-side detail this repo should not have to track.
  /\bsession limit\b/i,
  /\bhit (?:your|its) [\w-]+ limit\b/i,
  // Codex's transient capacity error (ticket #98's review): not a quota, but
  // the other engine can still run, so it swaps rather than hands back.
  /\bselected model is at capacity\b/i,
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
// The session-limit form: "resets 9:30pm (America/New_York)", or with no zone
// ("resets 3pm") when the CLI omits one -- observed both ways. The zone, when
// given, is an IANA name Intl can resolve, not an abbreviation.
const WALLCLOCK_RE = /\bresets?\s+(\d{1,2})(?::(\d{2}))?\s*([ap]m)\b(?:\s*\(([^)]+)\))?/gi;
// Codex's other form: "try again at Oct 3rd, 2026 9:22 PM", optionally with a
// "(Zone)" like WALLCLOCK_RE.
const MONTH_DATE_RE =
  /\b(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4}),?\s+(\d{1,2}):(\d{2})\s*([ap]m)\b(?:\s*\(([^)]+)\))?/gi;
const MONTHS = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];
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

// The offset (ms) `timeZone`'s wall clock carries relative to UTC at `instantMs`
// -- negative west of Greenwich. Read off Intl rather than a table, so DST is
// whatever the runtime's tzdata says it is at that instant.
function tzOffsetMs(instantMs, timeZone) {
  const dtf = new Intl.DateTimeFormat("en-US", {
    timeZone,
    hourCycle: "h23",
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
  const parts = {};
  for (const { type, value } of dtf.formatToParts(new Date(instantMs))) {
    if (type !== "literal") parts[type] = value;
  }
  const hour = parts.hour === "24" ? 0 : Number(parts.hour);
  const asIfUtc = Date.UTC(
    Number(parts.year),
    Number(parts.month) - 1,
    Number(parts.day),
    hour,
    Number(parts.minute),
    Number(parts.second),
  );
  return asIfUtc - instantMs;
}

// The next UTC instant at or after `nowMs` at which `timeZone`'s wall clock
// reads `hour`:`minute`. `null` on an unresolvable zone name (a garbage
// timestamp is what MAX_WAIT_SECONDS exists to bound, not a reason to throw).
function nextWallClockMs(hour, minute, timeZone, nowMs) {
  let y, m, d;
  try {
    const parts = {};
    for (const { type, value } of new Intl.DateTimeFormat("en-US", {
      timeZone,
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
    }).formatToParts(new Date(nowMs))) {
      if (type !== "literal") parts[type] = value;
    }
    y = Number(parts.year);
    m = Number(parts.month);
    d = Number(parts.day);
  } catch {
    return null;
  }

  // Standard zoned-time-to-UTC trick: treat the target wall clock as if it
  // were already UTC, read the zone's offset at that rough instant, then
  // subtract it to land on the real UTC instant. today() in the zone is close
  // enough to the true instant that the offset -- DST included -- is correct
  // except within the transition's own hour, which MIN_WAIT_SECONDS covers.
  const guess = Date.UTC(y, m - 1, d, hour, minute, 0);
  const candidate = guess - tzOffsetMs(guess, timeZone);
  return candidate > nowMs ? candidate : candidate + 24 * 60 * 60 * 1000;
}

// The UTC instant at which `timeZone`'s wall clock reads this fixed date, or
// null for an unresolvable zone or an impossible date (Feb 31st).
function fixedWallClockMs(year, month, day, hour, minute, timeZone) {
  const guess = Date.UTC(year, month, day, hour, minute, 0);
  if (new Date(guess).getUTCDate() !== day) return null;
  try {
    return guess - tzOffsetMs(guess, timeZone);
  } catch {
    return null;
  }
}

function absoluteMs(text, now) {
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
  const dated = lastMatch(text, MONTH_DATE_RE);
  if (dated) {
    const hour12 = Number(dated[4]);
    if (hour12 >= 1 && hour12 <= 12) {
      const hour = (hour12 % 12) + (dated[6].toLowerCase() === "pm" ? 12 : 0);
      const timeZone = dated[7] ? dated[7].trim() : Intl.DateTimeFormat().resolvedOptions().timeZone;
      const resolved = fixedWallClockMs(
        Number(dated[3]),
        MONTHS.indexOf(dated[1].toLowerCase()),
        Number(dated[2]),
        hour,
        Number(dated[5]),
        timeZone,
      );
      if (resolved != null) return resolved;
    }
  }
  const wall = lastMatch(text, WALLCLOCK_RE);
  if (wall) {
    let hour = Number(wall[1]) % 12;
    if (wall[3].toLowerCase() === "pm") hour += 12;
    const minute = wall[2] ? Number(wall[2]) : 0;
    // No zone named: the driver runs on the operator's own machine, so its
    // system zone is the CLI's own frame of reference too.
    const timeZone = wall[4] ? wall[4].trim() : Intl.DateTimeFormat().resolvedOptions().timeZone;
    const resolved = nextWallClockMs(hour, minute, timeZone, now);
    if (resolved != null) return resolved;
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
  const resetAt = absoluteMs(text, now);
  if (resetAt != null) return clamp((resetAt - now) / 1000);

  const relative = relativeSeconds(text);
  if (relative != null) return clamp(relative);

  return null;
}

// CLI: prints the delay in seconds, or nothing when none could be parsed, so
// bash can do `delay="$(node parse-limit-reset.mjs delay log...)"` and test -n.
// Given several files (one per engine), it prints the EARLIEST known reset:
// either engine recovering is enough to proceed, and an engine whose reset is
// unknown is ignored rather than forcing the caller's blind fallback.
const USAGE = "usage: node parse-limit-reset.mjs <delay|is-limit> <file>...";

function main() {
  const [, , command, ...paths] = process.argv;
  if (!command || paths.length === 0) throw new Error(USAGE);
  if (command === "is-limit") {
    process.exit(isUsageLimit(readFileSync(paths[0], "utf8")) ? 0 : 1);
  }
  if (command !== "delay") throw new Error(USAGE);
  const delays = paths
    .map((path) => parseResetDelaySeconds(readFileSync(path, "utf8")))
    .filter((delay) => delay != null);
  if (delays.length > 0) process.stdout.write(`${Math.min(...delays)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
