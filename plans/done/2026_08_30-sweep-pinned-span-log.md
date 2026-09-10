# Two horizons are never scored over the same period — implementation log

Evidence record for `plans/done/2026_08_30-sweep-pinned-span.md`. All four phases landed in
one change, 2026-08-30. One section per validation, then the findings —
places the plan's design and the shipped code disagree, and what was done
about each.

---

## What shipped

- **Phase 1.** `internal/backtest`'s ten exported `Run*` wrappers collapsed
  to one `Run(ctx, cfg, Options)` (`internal/backtest/backtest.go:263`).
  `cmd/flip/backtest.go`'s dispatch ladder is now one `backtest.Options{}`
  struct literal.
- **Phase 2.** `--last-decision-ts` / `Options.LastDecisionTS`, honoured
  identically on both sources (both fall through to `replayWithStart`,
  `internal/backtest/replay.go:165`). An over-run — a cap the data cannot
  reach — refuses via `*InsufficientDataError` instead of truncating.
- **Phase 3.** `Result.StepHours`, `Result.LastDecisionTS`,
  `Result.UniverseSize` added; `StartTS`/`EndTS`'s doc comments
  (`backtest.go:107-124`) now say plainly that they are decision-grid edges,
  not the span of data read.
- **Phase 4.** `panel.LoadTicks` takes an explicit `outcomeSpanH float64`
  parameter (`internal/experiment/panel/dataset.go:206`) instead of reading
  `cfg.HorizonHours + cfg.SellWindowHours` off the config being scored.

---

## Validation 1 — Phase 1 is a strict no-op

A 21-cell flag matrix was captured against a binary built at the pre-change
commit, then replayed against a post-Phase-1 binary: `--source db` ×
{plain, ranked, period, relative-touch, relative-touch+period, wide-grid,
wide-grid+period, item-ids, item-ids+period, item-ids+wide-grid, trace,
text-mode}, the four CLI guard rejections, the two API DB-only refusals,
and three live-API arms. `--top-n 15`, `--end-ts 1788110100`, `--start-ts
1787500000`, `--item-ids 561,563,560,565`.

**18 of 21 byte-identical**, including every `--source db` arm, all four
guard messages with their exit codes, and both DB-only refusals.

The three live-API arms differed *only* in `start_ts`/`end_ts`, by exactly
900s — the wall-clock gap between the two matrix runs. `Cycles` was
identical (184). The API path selects its universe through `Prefilter`
against a live `/latest` snapshot, so it is not reproducible across time by
construction, and this was expected going in. Re-running both binaries
**back-to-back** produced byte-identical output, which is the actual
no-op check for this path. `e2e/cli_backtest_test.go` covers the
API-sourced backtest hermetically via the `FLIP_API_BASE` fixture server, so
Phase 1's no-op claim for that path does not rest on the live comparison at
all — the live run was a sanity check on top of it, not the evidence.

`go vet ./...`, `go test ./internal/...` and the full `e2e` suite were
green, with no golden or fixture re-baselining anywhere in the change.

## Validation 2 — Phase 2+3 leave existing reports unchanged

The post-Phase-2+3 binary was compared against the ORIGINAL pre-change
baseline (not the Phase-1 intermediate). The text report is byte-identical.
Five `--json` arms (plain, period, wide-grid, item-ids, trace) are identical
once the three new Phase-3 fields (`step_hours`, `last_decision_ts`,
`universe_size`) are stripped — i.e. the widening is purely additive, and
nothing that already existed on `Result` moved or changed value.

## Validation 3 — the over-run refusal, on real data

    bin/flip backtest --source db --item-ids 561,563,560 --horizon 240 \
      --end-ts 1788110100 --last-decision-ts 1788106500

(cap one hour before the data ends, `H+S = 4h`) exits **0**, prints no
report, and prints:

    --last-decision-ts 1788106500 over-runs the data: a cycle starting then needs data through 1788120900 (horizon 2.0h + sell_window 2.0h), but the data ends at 1788110100; short by 3.0h. Pass --last-decision-ts 1788095700 or earlier, or collect more data.

The same cap with `--horizon 60` (`H+S = 1h`) succeeds and reports normally
— the refusal is per-arm, which is what lets a sweep driver see exactly
which arm could not honour the pinned triple rather than failing the whole
sweep opaquely.

This is the message `replayWithStart` builds at `replay.go:203-207`, one of
two distinct refusal messages the function can now produce for a bad
`--last-decision-ts` — see Finding 2 below for the other.

## Validation 4 — two arms, one pinned triple, on 24 days of collected data

Ten item IDs, `--source db`, tiers 60 (H=0.5, S=0.5) and 240 (H=2, S=2).
Data spans 1785972300..1788110100. Triple: `--start-ts 1786058700 --end-ts
1788110100 --last-decision-ts 1788095700`.

UNPINNED (today's behaviour, the bug the plan exists to fix):

| arm | start_ts | last_decision_ts | end_ts | step_h | cycles | universe |
|---|---|---|---|---|---|---|
| 60 (short) | 1786058700 | 1788106500 | 1788105300 | 0.5 | 1138 | 10 |
| 240 (long) | 1786058700 | 1788095700 | 1788089100 | 2 | 283 | 10 |

The caps differ by 10800s = 3h, exactly the arms' `H+S` difference. The
short arm decides three hours later, on the more recent market — the
artefact the plan predicted, measured directly rather than inferred.

PINNED, same items, same triple applied to both arms:

| arm | start_ts | last_decision_ts | end_ts | step_h | cycles | universe |
|---|---|---|---|---|---|---|
| 60 (short) | 1786058700 | 1788095700 | 1788094500 | 0.5 | 1132 | 10 |
| 240 (long) | 1786058700 | 1788095700 | 1788089100 | 2 | 283 | 10 |

`StartTS`, `LastDecisionTS` and `UniverseSize` agree exactly, as the plan's
Phase 3 assertion set requires. Each arm's `EndTS` sits within its own
`StepHours` of the cap (gaps 1200s of 1800s, and 6600s of 7200s) — the plan
was explicit that `EndTS` cannot be asserted equal, only bounded, and this
is that bound holding in practice. `Cycles` and `EndTS` differ legitimately.
The short arm gave up 6 cycles (1138 → 1132) to the pin — a concrete,
cheap instance of the plan's "requiring the widest span costs the short
arms data" risk.

## Validation 5 — panel

`go test ./internal/experiment/...` passes. Phase 4's single caller
(`panel/build_test.go`) passes `cfg.HorizonHours+cfg.SellWindowHours` as
`outcomeSpanH`, so single-configuration behaviour is unchanged by
construction — there was nothing to measure here beyond confirming the one
call site still compiles and passes the value it always implicitly used.

---

## Findings — where the plan was wrong, and what was done instead

Findings 1, 2, 3 and 7 have since been written back into the plan files
themselves (2026-08-30, after this log was first written), so a reader who
opens only the plan is not led into the same mistakes:

- `plans/done/2026_08_30-sweep-pinned-span.md` now carries a SHIPPED banner pointing here, an
  inline correction beside the `min` instruction that also names the
  cap-before-`firstStart` gap, and a protocol section with the slack margin
  `M >= 1h` plus the reason it is not optional.
- `plans/2026_08_30-test-backtest-ranked-replay.md` now records that `RunDBItems` and
  `RunDBRanked` are already gone, that the unexported `rankByScore` plumbing
  is untouched and its own defect unchanged, and that it must also delete
  `Options.RankByScore` — resolving the contradiction with this plan's Phase
  1 in ITS favour, with the reasoning spelled out.

The findings below are the record as first written.

1. **`lastStart = min(derived, lastDecisionTS)` is dead formulation.** The
   plan's Phase 2 describes the new cap as `min(allTS[last] - H - S,
   lastDecisionTS)`. Taking the min and erroring on over-run are mutually
   exclusive: once the over-run branch (`replay.go:200`) exists and returns
   before assignment, every `*lastDecisionTS` that reaches the assignment
   at `replay.go:208` is already `<= derivedLast`, so it is a plain
   `lastStart = *lastDecisionTS`, never a min. The `min` as literally
   written would silently truncate an over-run cap to the derived value —
   the exact silent-truncation failure mode the same paragraph says to
   eliminate. The error is what was implemented; the `min` phrasing in the
   plan should be read as describing the *no-flag* default path, not the
   Phase-2 cap logic.

2. **The plan never considers a cap EARLIER than `firstStart`.** Nothing
   in `plans/done/2026_08_30-sweep-pinned-span.md` discusses `--last-decision-ts` landing
   before the earliest cycle the data's lookback requirement allows. Before
   this change that case fell into the pre-existing `lastStart < firstStart`
   bail-out (`replay.go:214`), whose only message — "Not enough history to
   backtest: have Xh, need >= Yh" — blames the DATA's span when the data is
   actually ample and the CALLER's cap is simply too early. That message is
   now a `switch` between two causes (`replay.go:216-223`): a caller-set
   `lastDecisionTS` that precedes `firstStart` gets a message naming the cap
   and the lookback shortfall directly; a truly short dataset still gets the
   original message. This matters concretely for a sweep driver: a bug that
   mis-computes `S0` or `L` (see Finding 3) lands here, not in the
   over-run branch validated above, and the two need to read as different
   failures or the driver's own bugs get misdiagnosed as data problems.

3. **The sweep protocol's `L = last - W` has ZERO slack.** With `W = max(H_i
   + S_i)` over the arms, the widest arm's derived cap is `last - W` exactly
   — so `L` as the plan defines it lands the widest arm precisely on its own
   `derivedLast`, with nothing to spare. Any disagreement about what `last`
   actually is — a coverage-summary query that rounds differently than the
   replay's own `allTS[len(allTS)-1]`, an `--end-ts` left unpinned so it
   floats to "now", a 5m bucket arriving mid-sweep — makes the widest arm
   refuse. The protocol section (plan, "The sweep protocol this enables")
   does pin `--end-ts` for a different reason (a common item universe) but
   never states that `--end-ts` and the `last` used to derive `L` must be
   the SAME query result. Validation 4 above deliberately used this
   zero-slack triple and it passed, but only because `--end-ts` and `L` were
   derived from one `flip collect --status` call in the same breath.
   Recommend the protocol either subtract a small slack margin from `L`, or
   state the `--end-ts`/`L` coupling as a hard requirement, before either
   dependent sweep plan writes a driver against it.

4. **The plan's own Validation item 3 numbers don't reproduce on the e2e
   fixture.** "`--last-decision-ts` one hour before the data ends, `H+S =
   4h`" over-runs every tier configured in the e2e fixture's small dataset,
   so it can't be used there to demonstrate a *per-arm* refusal (every arm
   refuses). The e2e test uses `data-end − 3h` instead, which leaves the
   short tier passing and the long tier refusing. The plan's numbers DO
   reproduce against the real collected DB, exactly as shown in Validation 3
   above — the discrepancy is fixture size, not a defect in the mechanism.

5. **`runDB` was not dead**, contrary to the plan's Phase-1 aside guessing
   at which functions had no caller. `internal/backtest/db_test.go` calls
   `runDB` directly for two boundary tests, so it stayed as an unexported
   helper. `RunDBItems` and `RunDBRanked` were confirmed genuinely
   zero-caller, as the plan claimed, and were deleted along with the other
   eight wrappers.

6. **One intentional behaviour change, not a no-op — flagged here so it
   isn't mistaken for a Phase-1 regression.** Before this change,
   `--source api --relative-touch --ranked` (and its `--wide-grid` twin, and
   both again with `--source` omitted since `api` is the default) fell into
   the old dispatch ladder's `ranked || startTS != nil` branch, landed on
   `RunPeriod`, and **silently discarded** the experiment flag — it ran a
   plain API replay and said nothing about it. The same combination
   *without* `--ranked` already refused outright ("requires --source db").
   Under the new single-entry-point `Run`, all four of these combinations
   refuse uniformly, matching the non-ranked case. Silently ignoring an
   experiment flag is precisely the failure mode this plan exists to
   eliminate elsewhere in the codebase, so the inconsistency was not carried
   forward even though it falls slightly outside the plan's stated scope.
   Confirmed via the flag matrix in Validation 1: combinations that also
   pass `--start-ts` are unaffected either way, since the CLI-edge guard
   (`cmd/flip/backtest.go:61`) already rejected those before and after.

7. **`plans/2026_08_30-test-backtest-ranked-replay.md` is now stale in a load-bearing
   way.** It proposes further test coverage against `RunDBItems` and
   `RunDBRanked`, both deleted in Phase 1. That plan needs reconciling
   against the `Options` seam before anyone picks it up — noted here as a
   follow-up, not fixed as part of this change.

---

## What this unblocks

`Options` is now the shared seam `plans/done/2026_08_30-sweep-slot-accounting.md`,
`plans/done/2026_08_30-sweep-recency-half-life.md` and `plans/done/2026_08_30-sweep-admission.md` were all
promised: adding a sweep axis to any of them is a new field on `Options`
(and, if it affects the grid, a new `Result` field alongside `StepHours` /
`LastDecisionTS` / `UniverseSize`), not a new exported function. Any of
those three plans that assumed `RunDBItems`/`RunDBRanked` still exist, or
that a new experiment needs its own `Run*` wrapper, should be read against
`backtest.Options` and `backtest.Run` as they actually shipped, not against
the pre-collapse API.
