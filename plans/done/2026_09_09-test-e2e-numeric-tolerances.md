# Tighten the e2e backtest tolerances to what the printer actually needs

## Status

DONE, 2026-09-09. See `plans/done/2026_09_09-test-e2e-numeric-tolerances-log.md` for
verification evidence. Found by code review of `98610c7` on 2026-09-09.

## The problem, in short

Read this part first. The rest of the file assumes you already have it.

`e2e/cli_backtest_test.go` pins the seeded DB replay's summary numbers. It
compares them with a tolerance:

    e2e/cli_backtest_test.go:254  ApproxEqual(gpCycle,  wantGPCycle,  50)
    e2e/cli_backtest_test.go:255  ApproxEqual(gpHour,   wantGPHour,   50)
    e2e/cli_backtest_test.go:273  ApproxEqual(total,    wantTotal,    500)
    e2e/cli_backtest_test.go:274  ApproxEqual(drawdown, wantDrawdown, 500)

The comment above them says the band exists because "GP/cycle and GP/hour
are rounded and comma-grouped by the CLI's own printer already, so an
integer tolerance of a few gp covers any last-bit float divergence".

50 is not a few. The band is the same order as the real behavior changes
these tests exist to detect.

Commit `98610c7` moved GP/cycle by 69 gp. That is barely over the 50 gp
band. A slightly smaller model change would have passed unnoticed.

It also proved the band hides real drift. `GPPerHour` is
`mean / cfg.HorizonHours` (`replay.go:566`), so with a 4h horizon it must
move whenever GP/cycle moves. GP/cycle went 166595 -> 166526, which puts
GP/hour near 41631. The commit left `wantGPHour` at 41648. The stale
baseline sat there and passed, absorbed by the band. Commit `9bc560b`
happened to re-derive both together, so HEAD is correct — but nothing
caught the gap, and nothing would catch the next one.

The band is also far wider than the arithmetic needs. The CLI prints these
through `commaInt(int64(res.GPPerCycle))` (`cmd/flip/backtest.go:235`) — a
truncation to a whole gold amount. A last-bit float difference can move a
truncated integer by at most 1.

## The fix, in short

Tighten all four bands to 2, and correct the comment that justified 50.

2 gp, not 0: the truncation boundary can legitimately flip by 1, and
`replay_events.go`'s terminal mark-out credits gold as a rounded integer
while it books P&L as a float, which is the one genuinely lossy seam in the
walk. `TestReplayPortfolioReconcilesToResult` already uses a 2 gp slack for
that same reason, so this matches an established number rather than
inventing one.

## Intended contract

An e2e numeric tolerance covers floating-point evaluation order and integer
truncation. Nothing else. It must never be wide enough to absorb a change in
what the model does.

Where a tolerance must be wide for a real reason, that reason belongs in the
comment next to it, with the arithmetic that produces the number.

Two of these four values are derived from the others.
`GPPerHour == GPPerCycle / HorizonHours`. A re-baseline that moves one and
not the other is a mistake, and the test should be able to say so.

## Implementation plan

In `e2e/cli_backtest_test.go`:

- Change the four tolerances at lines 254, 255, 273 and 274 from 50/50/500/500
  to 2.
- Rewrite the comment above them. It should say: the CLI truncates to whole
  gold, so the only legitimate divergence is the truncation boundary plus the
  mark-out's float/integer seam; 2 gp covers both; a wider band would hide a
  model change.
- Add a derived-value check next to the assertions: require `gpHour` to
  equal `gpCycle / horizonHours` within 2 gp. This catches a stale half of a
  re-baseline directly, which is the failure that actually happened.

  Do not hardcode 4. The summary line the test parses
  (`cyclesRe`, line 116) does not carry `step_hours` — only the `--json`
  output does, and this test reads text. Derive it instead from
  `harness.SuiteTradeHorizonMinutes / 120.0`, which is the suite-wide tier
  pin (480 minutes, so 4.0h). A tier covers both legs and splits 50/50, so
  that expression is the horizon by definition and will track the pin if it
  ever moves.
- Update the re-baselining instructions in the function's header comment to
  say both values must be copied from the same run.

Leave line 692's `ApproxEqual(itemPnL, got.Total, 0.01, ...)` alone. That one
compares two floats that should be equal and is already tight.

## Tests

There is nothing new to test — this IS the test. What must be verified is
that the tightened bands still pass on an unchanged binary, and that they
would have caught the failure they were loosened past.

- Run the suite against a current `bin/flip` and confirm green at tolerance 2.
- Confirm the band bites: set one `want*` constant off by 5 and watch the
  assertion fail. Do not skip this. The whole point of the change is that the
  previous band did not bite, and an untested tighter band is the same
  mistake with a smaller number.
- Confirm the derived-value check bites: set `wantGPHour` to a value
  inconsistent with `wantGPCycle` and watch it fail even though both are
  individually within tolerance of nothing.

## Sequence, scope, and validation

This is a test-only change. No package under `internal/` and no command
under `cmd/` is touched. No fixture moves. No shipped behavior changes.

Do this one FIRST, before the other two open plans. Both of those will
re-run the e2e suite as their validation, and both are more trustworthy with
a band that can actually detect a 5 gp drift.

Run the full `e2e` module. `go test ./internal/...` and `go vet ./...` are
unaffected but cheap enough to run anyway.
