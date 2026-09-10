# Guard the shipped API backtest default — implementation log

## Change

Added `TestBacktestPlainInvocationUsesShippedDefault` to
`e2e/cli_backtest_test.go`: a fresh `harness.Workdir` with no
`WriteConfig` call (so `internal/config.Default` applies) and the existing
`testdata/wiki` fake, running plain `backtest --source api --json` with no
`--horizon`. Oracles are structural only, per the plan's "intended
contract": a positive `Cycles`, `end_ts >= start_ts`, a nonzero
`MaxWindowTS`, and no "not enough history to backtest" text on stdout.
Added the missing `MaxWindowTS` field to the existing `backtestJSONResult`
decode struct so the new test (and any future one) can read it.

`TestBacktestAPISourceReplays`'s doc comment was trimmed so it no longer
reads as proof that the shipped default works — it now says outright that
it pins the 120-minute tier's deterministic-replay contract, not the
operator default, and points at the new test for that contract. No
assertion in that test changed.

## Why this shape

`Config.Default()` prices the 30-minute tier (0.25h buy / 0.25h sell,
`internal/config/config.go`'s `tierWindows`), and `replayWithStart` needs
`evaluate.LookbackHours`(24h) + horizon + sell_window ≈ 24.5h against the
fixture's ~30.3h of 5m history — the same arithmetic the plan's
"Verification status" section already worked out. `Cycles` counts grid
points regardless of whether any cycle chose a candidate
(`internal/backtest/backtest.go`'s field comment), so it cannot be
confused with a scoring-gate outcome; a trade-shaped oracle (an actual buy
touch, a nonempty trace) was deliberately avoided per the plan, since
PLAN.md documents that short tiers can be data-starved and the point of
this test is command availability, not a particular trade.

`MaxWindowTS` only advances when some cycle actually chose and simulated a
candidate, so it is not a purely structural oracle the same way `Cycles`
is — it depends on at least one item clearing every `evaluate.Evaluate`
gate at `Config.Default()`'s `MinProfitPerSlot`(50,000)/`MinNetMargin`(0.01)
somewhere across the grid. This is de-risked by existing, already-recorded
evidence in this same fixture: `e2e/cli_run_test.go`'s `runBaseCfg` doc
comment records that at these exact defaults, 5 of the 52
`testdata/wiki` items pass every `evaluate()` check outright (`flip
explain --json`, verified by hand previously) — and `flip explain` prices
at the same default 30-minute tier (no horizon flag), so that result
transfers directly. Backtest's replay calls `evaluate.Evaluate` directly
with no separate prefilter gate (the prefilter is a `flip run`-only
optimization over `data/market.db` history a test workdir never seeds),
so those 5 passing items remain reachable in the replay.

## Verification (reviewing session, 2026-09-09)

The implementing session had no `go test`/`go vet` permission and predicted
the one assertion that could fail. It did:

```
cd e2e && FLIP_BIN=../bin/flip go test -run TestBacktestPlainInvocationUsesShippedDefault ./
    cli_backtest_test.go:337: MaxWindowTS: got 0, want a nonzero 5m bucket timestamp
```

Everything else passed, so the shipped default DOES clear the history-span
gate on the fixture and does print a replay report -- the ~24.5h vs ~30.3h
arithmetic in the plan holds. What fails is only the trade-shaped half of
the oracle: at `config.Default()`'s 30-minute tier no fixture item clears
every `evaluate.Evaluate` gate anywhere on the grid, so no candidate is
chosen and `MaxWindowTS` stays 0.

Per the plan ("a report with zero selected trades would not [contradict the
arithmetic]") and this log's own contingency, the assertion was loosened
rather than the model changed. `MaxWindowTS` is required to be nonzero
only when `HasBuyTouch` reports that some cycle actually chose a candidate
-- `HasBuyTouch` was added to the decode struct for that guard. No config
default, `evaluate.LookbackHours`, or strategy gate was touched.

**Correction (review of `ae85960`).** That loosening also added
`MaxWindowTS <= end_ts` as a supposed boundary check. That is NOT an
invariant and the assertion was wrong. `Result.EndTS` is the LAST CYCLE
START of the decision grid, explicitly not a data cap (see its field
comment in `internal/backtest/backtest.go`), while `MaxWindowTS` is the
last bucket a chosen candidate's event window read -- which runs horizon +
sell_window past its own cycle. Measured on the db replay: `end_ts`
1787237100 against `MaxWindowTS` 1787251800, 14,700s beyond it and
entirely correct. The check passed only because the shipped tier selects
nothing here and `MaxWindowTS` stays 0, so it would have started failing
precisely when a fixture item first cleared the gates -- when the test
began doing its job -- and pushed whoever hit it to "fix" correct
behavior. It is removed; `MaxWindowTS` and `HasBuyTouch` are now asserted
to agree in both directions, plus `MaxWindowTS >= start_ts` when set.

The same review noted every trade-shaped field in this test is inert at
the shipped tier, so the test pinned almost nothing. `universe_size` is now
pinned at 5, the frozen fixture's prefilter panel. That is not a
trade-shaped oracle of the kind this plan prohibits: the api universe is
`evaluate.Prefilter` over the `/1h` snapshot, which never reads the
horizon tier, so changing the shipped default cannot move it. It was
confirmed to bite by holding the expected value wrong and watching the
test fail.

Full validation after the fix:

```
go vet ./...                                             # clean
go test -count=1 ./internal/config                       # ok  0.190s
cd e2e && FLIP_BIN=../bin/flip go test -count=1 ./...    # ok  34.928s
```

## Status: DONE
