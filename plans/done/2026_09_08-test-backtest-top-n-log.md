# Backtest top-n validation — log

The guard itself (`validateBacktestTopN` in `cmd/flip/backtest.go`, wired
into `newBacktestCmd`'s `RunE` before config load / DB open / network
access) already existed, landed incidentally in commit `ac6da89` ("Add
causal historical prefilter replay"). Two things the plan called for were
still missing: the regression test, and the plan's chosen contract for the
`--item-ids` case.

## Changes

1. `e2e/cli_backtest_test.go`: added `TestBacktestNegativeTopNRejected`,
   mirroring the existing `TestBacktestBogusSource` pattern (no
   `WriteConfig`, no fake Wiki URL, no seeded DB — deliberate evidence that
   validation runs before any I/O). It runs `flip backtest --top-n=-1` and
   asserts a nonzero exit, a flag-name + positive-value message, and no
   `panic:`/`goroutine ` in the output.

2. `cmd/flip/backtest.go`: made the guard unconditional. It previously read
   `!hasExplicitItems && topN <= 0`, exempting `--item-ids` runs. The plan
   is explicit that the contract should "reject an explicitly invalid
   `--top-n` even when `--item-ids` is present, rather than make validity
   depend on another flag." The exemption was not a considered contract of
   its own — it arrived in `ac6da89` alongside the guard — so it was
   removed rather than preserved. `validateBacktestTopN` now takes one
   argument and carries a doc comment explaining why both backends must
   never see a non-positive value (`universe[:topN]` panics; SQLite reads
   `LIMIT -1` as no limit).

3. `cmd/flip/backtest_universe_test.go` and `e2e/cli_backtest_test.go`:
   updated the two tests that pinned the old exemption.
   `TestBacktestExplicitItemsIgnoreTopN` became
   `TestBacktestExplicitItemsStillValidateTopN` and now asserts both halves
   of the contract: `--item-ids --top-n 0` is refused, and `--item-ids`
   with the valid default `--top-n` still reaches the normal empty-DB path.

The default of 75 is unchanged and no config key was added.

## Verification (reviewing session, 2026-09-08)

The implementing session had no `go test`/`go vet` permission. The
reviewing session ran the plan's full validation:

```
go test -count=1 ./cmd/flip                              # ok  0.346s
go test -count=1 ./internal/backtest                     # ok  0.741s
go vet ./...                                             # clean
cd e2e && FLIP_BIN=../bin/flip go test -count=1 ./...    # ok  34.506s
```

## Status: DONE
