# Carry backtest slots and capital across cycles

## Status

DONE. Policy recorded in PLAN.md section 6; phases 1-4 implemented,
reviewed, and validated 2026-09-09. See
`plans/done/2026_09_09-test-backtest-persistent-resources-log.md`.

## Verification status

CONFIRMED. `PLAN.md` says unfilled offers carry to the next cycle or are cancelled per policy. `replayWithStart` instead creates a fresh `cfg.AvailableGold` and `cfg.NSlots` at every cycle and resolves every selected trade through its entire future window immediately. A cycle starts every buy horizon even when trades selected in prior cycles are still open. The code comment explicitly says there is no persistent cash or open-slot model. With overlapping buy and sell windows, the replay can deploy more physical offers and capital than the operator owns.

The earlier proposed fix was incomplete. The current canonical simulator permits selling partial inventory while later buy fills are still possible. In real GE use that can require a second physical slot, unless the operator cancels the remaining buy or waits. The operator has confirmed that both partial-first and wait-for-full behavior occur. Persistent accounting cannot silently pretend these policies consume the same resources.

`plans/done/2026_08_30-sweep-slot-accounting.md` is related but not contradictory. That plan deliberately adds realized gp/slot-hour as an additive comparison ruler and rejects a persistent portfolio as too disruptive for a horizon sweep. This plan addresses feasibility of the backtest itself. If both are implemented, the additive metric may remain useful, but it must not be presented as fixing impossible cross-cycle deployment.

## Required policy decision

Before production code changes, record one deterministic canonical replay policy in `PLAN.md`. Do not add an operator configuration knob. The recommended policy is to preserve partial selling: a buy offer reserves one slot and its unspent order gold until it completes or reaches the buy deadline; after the first partial buy, a sell offer starts immediately only when another physical slot is free; otherwise it waits until a slot becomes free. When the buy offer closes, that slot becomes available and may host the sell. The sell deadline begins when the sell offer is actually placed. Acquired inventory keeps its purchase cost committed until sold or marked at the replay boundary.

This policy matches the confirmed real behavior without granting a free simultaneous offer. It also makes the consequence of all eight buy slots being occupied explicit: partial inventory cannot start selling until some slot opens. If the intended operator policy is instead to cancel the remainder on the first partial sale, or always wait for full buy completion, choose that policy in the spec and adapt the event rules and tests before implementation. Do not proceed with an abstract “one strategy slot” reservation while `SimulateFlip` overlaps live buy and sell offers; that would still miscount physical GE slots.

## Implementation design

Represent replay time as an event queue, not as independent completed trades nested inside a cycle loop. A portfolio state must track cash available, gold reserved by each open buy, acquired inventory and its cost basis, open buy and sell offers with their slot IDs and deadlines, and the rolling per-item buy-limit ledger. Decision ticks add new buy offers only after all events at or before the tick have been applied. New recommendations are scored from historical market data as today, then `AllocateLive` receives the actual free cash, free slots, and recent fills.

Put the new state and event ordering in `internal/backtest/portfolio.go` with focused tests in `internal/backtest/portfolio_test.go`. Change the orchestration in `internal/backtest/replay.go`, extend `Result` and trace types in `internal/backtest/backtest.go`, and update text and JSON coverage in `cmd/flip/backtest.go` and `e2e/cli_backtest_test.go`. Canonical fill event fields belong on `Outcome` in `internal/estimators/estimators.go` and are populated only by `internal/estimators/simulate.go`, with literal timeline tests in `internal/estimators/simulate_flip_test.go`. Record the chosen policy in `PLAN.md` before those code changes.

Extend the canonical simulator primitives rather than create a backtest-only fill walker. `Outcome` currently has timestamped buy fills but no sell fills or completion timestamps. Add timestamped `SellFill` events and explicit buy/sell completion timestamps, or expose an estimator event stream that both `SimulateFlip` and the portfolio consume. Preserve the causal-inventory contract from `test-simulate-causal-inventory.md`. The portfolio applies purchase cash when fills occur, releases unused reserved gold when a buy completes or is cancelled, credits taxed sale proceeds when sell fills occur, and frees slots only at actual completion or deadline.

The existing trace remains keyed to recommendation time, but add terminal timestamps or status if needed to reconcile it. Attribute realized P&L to the timestamp at which sale proceeds or terminal mark-out occur for the equity and drawdown series. Preserve a separate selection count at the originating cycle. At the final replay boundary, surface open offers and inventory explicitly in `Result`; do not silently score unresolved inventory at break-even. The existing `ExitBid` mark can be used only when a covered terminal mark timestamp exists and the report labels it as unrealized.

Implement this in phases. First add canonical fill events and completion times with estimator tests. Then add a small portfolio state with pure methods for reserving cash, applying fills, expiring offers, and counting free slots. Then change replay to merge decision ticks and fill/deadline events chronologically. Finally update P&L, calibration populations, trace output, and JSON documentation. Keep ranking and price evaluation separate from portfolio mutation so the same scored candidate cannot see resources changed by its own future outcome.

## Critical tests

The first independent test uses one slot and enough gold for one order. At cycle one, select a buy that remains open beyond cycle two. At cycle two, present another otherwise-valid candidate. Require the second candidate not to be selected, require cash and free-slot counts to remain reserved, and require no second trace line. Expected timestamps and quantities must be literal fixture facts, not generated by `SimulateFlip` inside the assertion.

The complementary test uses the same setup but makes the first round trip terminal before cycle two. Require the slot and resulting cash to be available and the second candidate to be selected. This is a materially different resource-release edge and is worth a separate case.

Add one partial-buy case for the chosen physical-slot policy. With one slot, a partial buy cannot open a concurrent sell; with two slots, it can. Require exact open-offer counts and sell placement time. This test is essential because otherwise a portfolio can pass the two-cycle cases while still giving overlapping buy and sell offers one slot for free. Avoid a full Cartesian state-machine suite; pure state methods need only boundaries that determine reservation, release, and partial-sale concurrency.

## Dependencies, scope, and validation

This plan depends on the causal-inventory plan. It should precede rebaselining ranked replay and summary metrics because it changes selections, timing, P&L attribution, and drawdown. Coordinate with `plans/done/2026_08_30-sweep-slot-accounting.md`: implement shared realized occupancy once, and do not maintain two formulas.

This is backtest infrastructure, not a live trading automation feature. It does not place offers, infer the user's moment-to-moment choice, add config knobs, or tune strategy constants. API mode's shallow span may produce very few portfolio decisions; DB mode is the primary validation surface.

Run focused estimator and portfolio tests, the full internal suite, `go vet ./...`, and all e2e tests. On a pinned DB period, reconcile starting cash plus realized proceeds, reserved gold, inventory cost/mark, and ending cash to the reported result. Assert at every event that cash, free slots, inventory, and remaining buy limits never go negative. The recommended implementer is `gpt-5.6-sol` at ultra effort. This is a stateful event-simulation redesign, and the physical-slot policy must be resolved before delegation begins.
