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

Left `plans/test-simulate-causal-inventory.md`-style trace assertions and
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
