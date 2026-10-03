# Plan: wait on the earliest engine reset, not a blind 600s

## Problem

When both engines report a usage limit, `ticket-afk.sh` logs
"no reset time given, retrying in 600s" even though both engines printed one.
Observed on #123 (2026-10-01): claude said `resets 6:40pm (America/New_York)`,
codex said `try again at Oct 3rd, 2026 9:22 PM`. The driver relaunched both
engines every 10 minutes for hours.

Two causes:

1. `run-agent.sh`'s `run_one` does `rm -f "$LIMIT_FILE"` on entry, so after the
   swap `agent-limit.txt` holds only the *second* engine's output. Claude's
   parseable reset time is thrown away.
2. `parse-limit-reset.mjs` has no pattern for codex's `Oct 3rd, 2026 9:22 PM`
   (epoch, ISO, `resets 9:30pm`, and `in N hours` only), so it returns null.

Either engine recovering is enough to proceed, so the right wait is the
**earliest** reset across the two.

## Changes

### 1. Parser: month-name dates (`.github/scripts/parse-limit-reset.mjs`)

- Add `MONTH_DATE_RE` for `Mon[th] D[st|nd|rd|th], YYYY H:MM AM|PM`
  (comma optional, optional zone in parentheses like `WALLCLOCK_RE`).
- Resolve in the system zone when none is named (same assumption as the
  existing wall-clock path), via the existing `tzOffsetMs` trick, but for a
  fixed date rather than "next occurrence".
- Slot it into `absoluteMs` after ISO and before `WALLCLOCK_RE`; last match
  still wins. An unparseable date returns null, never throws.
- Leave `MAX_WAIT_SECONDS` at 6h. A far-future reset (Oct 3rd) clamps to 6h and
  the driver re-checks, which is the intended behaviour. No change.

### 2. Parser CLI: several files, earliest wins

- `delay` accepts one or more files. Compute `parseResetDelaySeconds` per file
  and print the **minimum of the non-null** results; print nothing if all are
  null. Single-file usage is unchanged.
- Decision: an engine with an unknown reset is ignored rather than forcing the
  600s fallback. A known 4h reset is a better wait than polling blind; the 6h
  clamp bounds the downside if it was wrong.

### 3. `run-agent.sh`: keep each engine's text

- `run_one` writes `$RUNNER_TEMP/agent-limit-$engine.txt` and no longer deletes
  a prior engine's file. Delete both once at script start.
- When both engines are limited, also write `agent-limit.txt` as the two
  concatenated with `== codex ==` / `== claude ==` headers, so the tail
  `wait_for_limit` prints and any external reader keep working.
- Single-engine paths (second engine not installed) leave just the first file.

### 4. `ticket-afk.sh`: `wait_for_limit`

- Call `parse-limit-reset.mjs delay` with whichever of
  `agent-limit-claude.txt` / `agent-limit-codex.txt` exist and are non-empty.
- Fall back to `LIMIT_RETRY_INTERVAL` only when it prints nothing.
- Banner names the source, e.g. "earliest reset in 4h02m (claude)", and notes
  when it was capped to 6h.

## Tests

- `parse-limit-reset.test.mjs`:
  - the exact codex string from the log parses to the right instant, with
    `now` pinned and a fixed `TZ`;
  - ordinal suffixes (`1st`, `2nd`, `3rd`, `4th`), AM/PM edge cases (12 AM,
    12 PM), optional comma;
  - far-future date clamps to `MAX_WAIT_SECONDS`;
  - multi-file: min of two parseable; one parseable + one null returns the
    parseable; both null returns nothing.
- `run-agent.test.sh` (stubbed CLIs): both-limited run leaves both per-engine
  files with their own text, `agent-limit.txt` contains both, and exit is 75;
  a stale file from a previous run is not carried over.
- Dry check of `wait_for_limit` by pointing `RUNNER_TEMP` at fixture files with
  claude's `resets 6:40pm (America/New_York)` and codex's Oct 3rd line; expect
  the claude-derived delay.

## Out of scope

- Resetting engines mid-wait (a wake-up exactly at the reset). The 6h-capped
  re-check is good enough.
- Any change to detection signatures or the swap logic; both worked in the log.

## Verify

`node --test .github/scripts/`, `bash .github/scripts/run-agent.test.sh`, then
`./ticket-afk.sh 1 --dry-run` to confirm nothing else regressed.
