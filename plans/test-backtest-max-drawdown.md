# Include starting equity in backtest maximum drawdown

## Verification status

CONFIRMED under the conventional and PLAN-intended definition of maximum drawdown. `replayWithStart` initializes the running peak from the cumulative P&L after the first cycle. If the first cycle loses gold, that negative cumulative value becomes the peak and the fall from starting equity to that value is omitted. A replay containing only an initial losing cycle reports zero drawdown.

The code comment says this exclusion intentionally matched the prior NumPy expression, but that expression omitted the initial equity point. Adding any constant starting capital to the equity curve does not change drawdown; the correct P&L representation is simply the cumulative series prefixed by zero.

## Intended contract

`Result.MaxDrawdown` is the largest peak-to-subsequent-trough decline in cumulative realized P&L, with the replay's starting equity included as the initial peak candidate. It is always nonnegative. A first-cycle loss counts immediately. Later gains establish new peaks in the usual way.

## Implementation plan

Extract the loop into an unexported `maxDrawdown(cyclePnls []float64) float64` helper in `internal/backtest/replay.go`. Initialize cumulative P&L and peak to zero, walk every cycle, raise the peak only when cumulative P&L exceeds it, and retain the largest `peak-cum` decline. Use the helper when constructing `Result` and update the misleading NumPy-parity comment.

Keep profitable-cycle counting in the existing aggregation loop or extract it separately; do not combine unrelated summary changes. Keep `MaxDrawdown` as a `float64` and preserve its CLI and JSON names. This reporting correction does not require a strategy semantics bump because journaled suggestion meaning does not change.

## Test

Add one direct unit test in `internal/backtest/replay_test.go` with literal cycle P&L `[-100, 50]` and require a maximum drawdown of exactly 100. The first loss is the edge current code misses; the following gain proves it is not taking the absolute value of the final total. Existing replay fixtures already exercise later peak-to-trough behavior, so a table of ordinary positive-then-negative cases is unnecessary.

Regenerate only fixture expectations whose first drawdown from zero exceeds their later peak-to-trough drawdown. Review the cumulative trace by hand or with a one-off independent calculation; do not call `maxDrawdown` from fixture generation to justify the same helper's expected unit value.

## Sequence, scope, and validation

This plan can land independently, but if persistent-resource accounting is active it should land afterward because that work changes P&L timing and the equity path. It does not change trade selection, fill outcomes, tax, total P&L, GP per cycle, or probabilities.

Run `go test ./internal/backtest`, the full internal suite, and the e2e backtest tests. Confirm on a pinned JSON replay that only `MaxDrawdown` changes. The recommended implementer is `gpt-5.6-luna` at medium effort. The correction is small and has a crisp literal oracle; the main work is disciplined fixture review.
