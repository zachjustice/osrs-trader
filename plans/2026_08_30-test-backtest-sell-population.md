# Condition predicted sell calibration on realized buys

## Verification status

CONFIRMED. In `replayWithStart`, `predPS` receives `c.quote.RT.Est.P` for every selected candidate. `realS` receives an outcome only inside `if buyTouched`. The final report sets `PredSellTouch = meanF(predPS)` and `RealSellTouch = meanBool(realS)` while labeling both as sell touch “given buy.” The two sides of the displayed calibration comparison therefore use different populations whenever a selected buy does not touch.

This is summary arithmetic, not a defect in `RoundTrip`, `SimulateFlip`, or the quote. `PredSellTouch` is already a conditional probability. The replay must average it over the same selected observations for which the conditional event became observable.

## Intended contract

Buy calibration includes every selected order. Sell calibration includes only selected orders whose simulated buy side touched. For each such order, the predicted value is the quote's sell-touch probability and the realized value is whether its sell side touched. `HasSellTouch` is false when no selected buy touched. Predicted and realized sell arrays must always have equal length.

Quantity-fill fractions retain their current conditioning unless separately reviewed: buy fraction is defined over nonzero ordered quantities, and sell fraction is defined over nonzero bought quantities. Do not mix that denominator question into this fix.

## Implementation plan

Move the append to `predPS` into the existing `buyTouched` branch beside the append to `realS`. Prefer extracting the calibration accumulation and summary into a small unexported type in `internal/backtest/replay.go`, with one `observe` method that receives the two predictions, quantity, and `estimators.Outcome`. The replay should not be able to append one side of a conditional pair without the other. Add an invariant check or construction rule that keeps paired sell observations equal in length.

Keep `Result.PredSellTouch`, `RealSellTouch`, and JSON field names unchanged. This correction changes their numeric meaning to match their existing comments and CLI label, so no new field or configuration knob is needed. Update frozen backtest expectations and logs only where a no-buy selection previously influenced the predicted mean.

## Test

Add one focused unit test in `internal/backtest/replay_test.go` against the accumulator or summary helper used by production replay. Observe a no-buy row with predicted sell probability 0.90 and a bought row with predicted sell probability 0.20 whose sell does not touch. Require one sell observation, predicted mean exactly 0.20, and realized mean exactly 0.0. Also require buy calibration to retain both observations. These are literal inputs and outputs; do not calculate the expected sell mean by filtering with the helper under test.

One test is sufficient. A full synthetic `Evaluate` replay for this arithmetic would be large and fragile, while testing a helper disconnected from replay would be tautological. The helper must be the only path used to populate the result. Existing replay fixtures then provide integration coverage.

## Sequence, scope, and validation

Implement the paired accumulator, add the test, switch replay to it, and then inspect fixture diffs. Land after persistent-resource work if both are active because that work can change which buys touch and when observations become terminal. It can otherwise land independently.

This plan does not alter candidate selection, probabilities, fills, P&L, or ranking. Only reported sell calibration changes. Run `go test ./internal/backtest`, the full internal suite, and the e2e backtest tests. On a pinned trace, independently count buy-touched selections and verify that this count is the sell-calibration denominator. The recommended implementer is `gpt-5.6-terra` at high effort because the code change is small but calibration population semantics and fixture review require care.
