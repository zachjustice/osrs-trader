# Log: test-e2e-numeric-tolerances

## 2026-09-09 — implemented

Applied the plan's fix exactly as scoped, in `e2e/cli_backtest_test.go`
`TestBacktestDBSeededAggregatesAndTrace`:

- Tightened the four tolerances (GP/cycle, GP/hour, Total, Max drawdown)
  from 50/50/500/500 to 2, matching the slack
  `TestReplayPortfolioReconcilesToResult` already uses for the same
  float/integer mark-out seam.
- Rewrote the comments above each pair to explain why 2 is the right
  number (truncation boundary + the mark-out seam) instead of the old,
  wrong "a few gp" justification for 50.
- Added a derived-value check: `wantGPHour` must equal
  `wantGPCycle / horizonHours` within 2 gp, where `horizonHours` is derived
  from `harness.SuiteTradeHorizonMinutes / 120.0` (not hardcoded 4). This
  checks the two `want*` constants against each other, not against the
  real output, so it catches a re-baseline that pastes one from an old run
  and the other from a new one, independent of whether each individually
  happens to pass its own tolerance against the live result.
- Updated the function's re-baselining header comment to say
  `wantGPCycle`/`wantGPHour` must be copied from the same run.

Left `plans/done/2026_08_30-test-simulate-causal-inventory.md`-style trace assertions and
line 692's `ApproxEqual(itemPnL, got.Total, 0.01, ...)` untouched, per the
plan's scope note.

## Verification

- `go build -o bin/flip ./cmd/flip` — builds clean.
- `cd e2e && go test ./...` (builds its own `flip` binary) — full e2e
  module green, including the retightened test, 36s.
- `go test ./internal/...` — all packages pass.
- `go vet ./...` — clean.
- Band-bites check (per plan's mandatory validation): temporarily set
  `wantGPCycle` to `168024` (+5 off from the correct `168019`) and reran
  the single test — failed as expected:
  `GP/cycle: got 168019, want 168024 (eps 2, diff 5)`. Reverted.
- Derived-check-bites check: temporarily set `wantGPHour` to `42010`
  (inconsistent with `wantGPCycle=168019` at `horizonHours=4.0`, which
  implies `42004.75`) and reran — both the primary GP/hour check and the
  new derived check failed independently:
  `GP/hour: got 42004, want 42010 (eps 2, diff 6)` and
  `wantGPHour inconsistent with wantGPCycle/horizonHours: got 42010, want 42004.75 (eps 2, diff 5.25)`.
  Reverted.
- Final state confirmed green: `go test ./...` in `e2e/`, `-run
  TestBacktestDBSeededAggregatesAndTrace -v` passes at tolerance 2.

No files under `internal/` or `cmd/` were touched. No fixtures moved.

## Review follow-up (2026-09-09)

Removed the derived-value check added above. It was redundant.

Its own bites-check is the evidence: setting `wantGPHour` inconsistently
made "both the primary GP/hour check and the new derived check fail
independently". That is not two guards catching one bug — it is one guard
and a restatement. Reproduced against the exact historical failure (the
17 gp stale `wantGPHour` that `98610c7` shipped):

    cli_backtest_test.go:264: GP/hour: got 42004, want 42021 (eps 2, diff 17)
    cli_backtest_test.go:275: wantGPHour inconsistent with ...      (diff 16.25)

There is no case where the derived check fires and the direct one does not.
If `ApproxEqual(gpHour, wantGPHour, 2)` passes then `wantGPHour` is within
2 gp of `trunc(mean/H)`, and `wantGPCycle` within 2 gp of `trunc(mean)`, so
`wantGPCycle/H` is necessarily within `2/H` of `wantGPHour` and the derived
check passes too. It compared two constants in the same file to each other
and could only fail on a hand-edit the direct assertions already reject.

The plan asked for this check, and the plan was wrong to. It was written
reasoning about the OLD 50 gp band, where a 17 gp stale value really did
slip through and a cross-check was the only thing that could catch it.
Tightening the band to 2 subsumed it. Both changes landing in one commit
made the redundancy easy to miss.

Also dropped the now-unused `harness.SuiteTradeHorizonMinutes` derivation
and shortened the header comment, which had justified itself by pointing at
the removed check.

Re-verified after the removal:

- Full `e2e` module green, 35.4s. `go vet ./...` and `cd e2e && go vet ./...`
  clean. `gofmt -l e2e/` empty.
- Bands still bite, both the historical case and one the old bands hid:
  `GP/hour: got 42004, want 42021 (eps 2, diff 17)` and
  `Max drawdown: got 7690, want 7695 (eps 2, diff 5)`. A 5 gp drawdown
  drift was inside the old +/-500 band by a factor of 100.
