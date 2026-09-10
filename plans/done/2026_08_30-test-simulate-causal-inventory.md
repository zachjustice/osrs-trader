# Make simulated sales obey causal inventory

## Status

DONE. Implemented, reviewed, and validated 2026-09-09. Two fixtures moved
and both were regenerated against an independent reimplementation; see
`plans/done/2026_09_09-test-simulate-causal-inventory-log.md`.

## Verification status

CONFIRMED. In quantity mode, `estimators.SimulateFlip` first walks the entire buy window and computes the eventual `Bought` total and timestamped `BuyFills`. It then opens the sell window after the first buy touch and walks ask volume against that eventual total. Sell liquidity in an early bucket can therefore be credited against units whose `BuyFill.Timestamp` is later. The final guard `sold <= bought` prevents selling more than the eventual position, but it does not prevent selling inventory before it exists.

The existing partial-selling policy is intentional and must remain. Selling may begin in the first bucket after the first partial buy fill. The defect is not that selling starts before the buy order completes. The defect is that each sell bucket can use future buy fills.

## Intended contract

The quantity walker remains the one canonical event used by backtest, grade, and estimator parity. The sell window still opens strictly after the first buy touch. At every bucket timestamp, cumulative units sold must be no greater than cumulative units bought at or before that timestamp. Sell capacity that arrives while no inventory is available is lost; it cannot be banked and applied to a later buy fill. The existing conservative flooring of participation-adjusted volume to whole game units remains.

When a later bucket contains both eligible buy and sell volume, use the inventory produced by that bucket before applying that bucket's sell capacity. Five-minute aggregate rows have no intrabucket ordering, so this is an explicit optimistic convention at bucket resolution. Record it in the `SimulateFlip` doc comment. Changing to a conservative sell-before-buy convention would move the canonical outcome and requires separate evidence; do not leave iteration order accidental.

Touch semantics do not change. `SellTouchTS` is still the first eligible ask-price touch after the first buy touch, even if participation floors its filled quantity to zero. `HoldH`, coverage, censoring, and `ExitBid` keep their current meanings.

## Implementation plan

Keep the existing buy pass and `BuyFills` ledger, then make the sell pass causal. Before each sell bucket, advance through `BuyFills` up to that timestamp to obtain inventory acquired so far. Track cumulative potential sell units from participation-adjusted ask volume, but convert each bucket's newly available whole-unit capacity into an immediate fill capped by current unsold inventory. Discard any whole-unit capacity that cannot execute in that bucket. Retain only the sub-unit participation remainder across buckets so the existing floor behavior remains stable without carrying missed market depth forward.

An equivalent single chronological pass is acceptable if it preserves every documented window, touch, presence, and flooring rule and leaves only one walker. Do not introduce a second simulator or derive the expected answer with `FillCurve` or `SellFillCurve`; those are vectorized models pinned to this function and cannot serve as its oracle.

Extend `Outcome` with timestamped sell fills only if the persistent-resource plan needs them. That extension is useful, but it is not necessary for the causal fix itself and should not broaden this change unless the work is deliberately sequenced with that plan.

## Tests

Add one hand-authored case to `internal/estimators/simulate_flip_test.go`, preferably as ordinary Go rows so the causal timeline is readable. Use a quantity of 2 and participation of 1.0. Arrange one unit bought in the first touched bucket, sell capacity for two units in the following bucket, and the second unit bought in a later bucket with no later sell capacity. Require literal `Bought == 2`, `Sold == 1`, the exact buy-fill timestamps and quantities, and the exact first buy and sell touch timestamps. The current implementation returns two sold, so this test proves the defect rather than restating the new loop.

Add one assertion helper for `BuyFills` if needed, but do not create a matrix of window and censoring cases already covered by `simulate_flip.json`. Existing fill-curve and sell-fill-curve parity tests must remain green after their expected semantics are updated. If those vectorized curves also bank early sell capacity against future acquired units, change them in the same semantic patch and add a start-by-start parity check; do not weaken parity to preserve stale numbers.

## Sequence, dependencies, and validation

Land this plan before persistent resource accounting because the portfolio must not schedule proceeds from impossible sales. Update the function contract and the literal causal test first, then implement the walker, then inspect parity fixture diffs. Regenerate a frozen fixture only after independently reviewing the hand-authored timeline.

This plan does not decide whether the operator uses a second GE slot to sell while the buy offer remains open. It models inventory causality inside the current canonical market event. Physical slot policy belongs to `test-backtest-persistent-resources.md`. It does not add a strategy knob, change prices, change tax, or force selling to wait for a complete buy.

Run `go test ./internal/estimators`, `go test ./internal/grade ./internal/backtest`, `go test ./internal/...`, and the e2e module. Compare a pinned DB backtest trace and explain every changed sold quantity and P&L by an early-capacity/later-buy timeline. The recommended implementer is `gpt-5.6-sol` at xhigh effort because this function is the shared outcome oracle and a small-looking loop change can alter prediction, grading, and replay together.
