# Kickoff: execute the flip-engine rewrite

You are the driver session for the clean-slate rewrite of the
`osrs-trader` flip engine. Your job is to execute `plans/done/2026_08_08-rewrite.md`
phase by phase and to verify each phase before the next one starts.

## Read first, in this order

1. `plans/done/2026_08_08-rewrite.md` — the specification. It is authoritative and
   complete. Do not re-litigate its decisions. If a phase agent reports
   that the plan is wrong or ambiguous, stop and report to the operator;
   do not improvise.
2. `plans/done/2026_08_08-rewrite-log.md` — the baseline numbers and the append-only
   phase log. Each phase agent appends one entry in the format at the
   top of that file.
3. `tuning/CHANGELOG.md` entry 2026-08-08 (d) — the decision record, if
   you need the reasoning behind a design choice.

## How to execute

- Dispatch one sub-agent per phase, with the model given in the plan's
  phase table (0 sonnet, 1 opus, 2 opus, 3 sonnet, 4 sonnet, 5 opus).
- **Strictly sequential. Never run two agents at once.** This is not a
  preference. In the previous project, two concurrent agents shared one
  working tree and one git index; one agent committed the other's
  staged files. One agent at a time, always.
- Between phases: verify the acceptance criteria yourself (run the
  tests, read the log entry, check the commit) before dispatching the
  next phase.
- Each phase agent's prompt must tell it to read `plans/done/2026_08_08-rewrite.md` and
  all prior `plans/done/2026_08_08-rewrite-log.md` entries before it writes anything.

## Environment facts not in git

- Toolchain is `uv`: `uv run pytest`, `uv run flip <verb>`.
- `config.yaml` is gitignored. Live values include `horizon_hours: 4`
  and `sell_window_hours: 36`. It is frozen for the duration; Phase 0
  records its contents in the log (the plan says how).
- A launchd job (`dev.zachjustice.flip-collect`) writes to
  `data/market.db` every 5 minutes. Live-DB churn is normal. The
  Phase 0 snapshot is the authoritative baseline for every
  reconciliation and golden.
- Nothing has ever been pushed. All commits are local. The merge target
  in Phase 5 is local `main`.

## Do not touch

- `manysmolbear.csv` (untracked): unrelated to this work. Leave it.
- `main`, during Phases 0–5. One exception is sanctioned: the
  output-only `--trace` flag added in Phase 0.
- `data/market.db` schema or contents, other than reads and the
  collector's own writes.
