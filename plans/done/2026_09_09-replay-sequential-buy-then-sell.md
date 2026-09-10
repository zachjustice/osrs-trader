# Make the backtest finish buying before it starts selling

## Status

DONE 2026-09-10. Evidence in `plans/done/2026_09_10-replay-sequential-buy-then-sell-log.md`:
the per-trade attribution for both re-baselines, the reference failure
reproduced on the old code before the fix landed, and three asymmetric arms
run on real data before and after (the S < H arm was leaking 522,334 units
and 9.8M gp, and starved itself down to 229 trades where it now opens 627).

Decided 2026-09-09.

Replaces an earlier draft that proposed reporting the lost units as
unresolved inventory while keeping partial selling. That patched the symptom
and left the two-slot design — and its whole slot-contention apparatus — in
place. Operator decision: remove the cause instead.

## The problem

Read this part first. The rest of the file assumes you already have it.

The backtest replay currently lets one trade hold TWO GE slots at once. It
opens a buy offer. As soon as that buy fills its first unit, it opens a sell
offer for the same trade in a second slot, while the buy is still filling.

That produces three separate difficulties.

**1. Units get lost.** The buy deadline is `horizon_hours` after the cycle
that picked the trade. The sell deadline is `sell_window_hours` after the
sell offer is PLACED. Two different clocks, so the sell offer can close
while the buy offer is still filling. When it closes, `apply()` in
`internal/backtest/replay_events.go` counts the leftover as
`tr.bought - tr.sold` and sets `tr.terminalTS`, which marks the trade
finished. Every unit the buy acquires after that is added to `tr.bought` and
then ignored forever, because `closeBoundary()` only computes
`tr.unresolved` for trades whose `terminalTS` is still zero.

A measured run — horizon 1.0h, sell window 0.5h, one tick, one item:

    bought=10 sold=1 marked=0 unresolved=0 status="sold"
    boundary: nil
    reconcile: free=999108 reserved=0 inv=0  want=1000008  diff=-900

Nine units vanish. The trade reports `status="sold"`, which is false, and
that string prints in `--trace` (`replay.go:523`). `BoundaryState` is nil,
so `PLAN.md` §6's rule that unresolved inventory "must be surfaced
explicitly, not silently scored at break-even" is broken in the exact case
it was written for.

This is reachable only when `sell_window_hours < horizon_hours`. The shipped
CLI is safe — a tier splits 50/50, so `HorizonHours == SellWindowHours`
always. `sweep_horizon_matrix_test.go` is not safe: it runs the full 6x6
cross product of `{0.25, 0.5, 1.5, 2, 2.5, 3}` for the two windows
independently, so 15 of 36 cells per span, 30 of 72 arms, run the leaking
path. The bias runs one way — a short sell window hides its stranded
inventory while a long one reports it — so short sell windows look better
than they are, in the one experiment meant to choose between them.

**2. It contradicts the model it exists to validate.** The live fill model
charges the buy leg "the time to fill the WHOLE order rather than the time
to its first trade" (CLAUDE.md; `plans/done/2026_08_26-order-size-time.md`). That was a
deliberate, measured change. A backtest that starts selling at the first
partial fill is not replaying the shipped model's assumption.

**3. It does not use the tier it was given.** A trade tier covers both legs
and splits 50/50. Under partial selling the sell window opens about five
minutes into the horizon, so a round trip takes roughly `S` rather than the
`H + S` the tier grants.

Everything else in the current design exists to service difficulty 1: the
`waiting` queue, `sellReadyTS`, `placeWaitingSells`, and the rule that a
sell must find a slot of its own and never borrow the still-open buy's.

## The fix

A trade buys, then sells. Never both at once.

The buy offer closes when it fills completely OR reaches its buy deadline,
whichever comes first — that behavior is unchanged. At that moment, and only
then, the trade opens a sell offer for everything it acquired, in the slot
the buy just released. The sell window runs `sell_window_hours` from there.

One trade holds exactly one slot for its whole life.

## What this buys

- The lost-unit defect cannot occur. The buy is closed before the sell
  exists, so no unit can arrive after the sell closes.
- The sell offer can never fail to find a slot, so slot contention between a
  trade and itself disappears, along with the queue that arbitrated it.
- `waiting`, `sellReadyTS`, and `placeWaitingSells` are deleted outright.
- The replay's buy-leg timing matches the live model's.
- The worst-case round trip becomes exactly `H + S`, which is the tier.

## What this costs

Both of these are real. Neither is a reason not to do it, but do not
discover them halfway through.

**Fixtures will move.** Sells start later, so fewer units clear inside the
sell window. `internal/backtest/testdata/replay_core_parity.json` and the
e2e backtest goldens both need re-baselining.

**It gives up a real operator behavior.** Operators do sometimes start
selling a partial fill. `PLAN.md` §6 currently preserves that deliberately.
The deciding argument against keeping it is difficulty 2 above: the shipped
scoring model already assumes the whole buy completes first, so partial
selling made the replay disagree with the thing it validates.

Note that the two changes pull the aggregate in OPPOSITE directions. Selling
starts later, which lowers realized P&L. But a trade now occupies one slot
instead of two, so the same `n_slots` supports more concurrent trades, which
raises it. Do not predict the net in advance and do not treat a move in
either direction as evidence of a mistake. Explain the observed deltas from
the trace, per trade, the way `98610c7` and `9bc560b` did.

## Not a revert

This is not the pre-`9bc560b` behavior. That anchored the sell window on the
buy's FIRST TOUCH via `estimators.SimulateFlip`, which is more optimistic
than either the current code or this proposal. This is a third policy,
stricter than both: the sell window opens at buy CLOSE.

`estimators.SimulateFlip` itself is not changed by this plan. It keeps its
first-touch anchor and its overlapping windows, because `flip grade` and the
live path still use it and it is pinned by
`internal/estimators/testdata/simulate_flip.json`. Commit `98610c7`'s causal
inventory rule inside `walkSellLeg` stays too: it becomes trivially
satisfied on the replay path once the buy is closed first, but it is still
load-bearing for `SimulateFlip`'s own overlapping-window call.

## Intended contract

A trade occupies exactly one physical GE slot from the moment its buy offer
is placed until its sell offer closes.

A trade's sell offer is placed at the instant its buy offer closes, for
exactly the units the buy acquired, in the slot the buy released. It is
never placed earlier and never waits for a slot.

The sell deadline is `sell_window_hours` after the sell offer is placed,
which is the buy close, which is `min(buy completion, buy deadline)`.

A buy that closes having acquired zero units ends the trade there, status
`"no-fill"`, with no sell offer. This is already the behavior and does not
change.

Unresolved inventory at the replay boundary is still reported rather than
scored, per `PLAN.md` §6's last clause. That clause is unaffected — what
changes is that far fewer trades reach the boundary unresolved.

The account must reconcile on every arm, including asymmetric ones:
`FreeCash + ReservedCash + InventoryCostGP == AvailableGold + Total`, within
the existing 2 gp rounding slack.

## Implementation plan

Rewrite `PLAN.md` §6's "Canonical cross-cycle resource policy" FIRST, before
any code. Its current partial-selling bullets state the policy this plan
replaces, and its "rejected alternatives" paragraph must be rewritten too —
it rejects "cancelling the unbought remainder on the first partial sale",
which is NOT this proposal and should not be left standing as though it
were. Record why sequential buy-then-sell wins: alignment with the live
model's whole-order buy timing, and the tier's own `H + S` budget.

In `internal/backtest/replay_events.go`:

- Delete the `waiting []*replayTrade` field, `replayTrade.sellReadyTS`, and
  `placeWaitingSells` entirely, along with both of its call sites in
  `drainThrough`.
- In `apply()`, case `evBuyFill`: delete the `sellReadyTS == 0` block that
  enqueues the trade. A buy fill now only records units.
- In `apply()`, case `evBuyClose`: after `CloseBuy` succeeds and the
  `finalBought == 0` branch does not fire, call `placeSell(tr, ev.ts)`
  directly. The slot is free at that instant, so `OpenSell` cannot fail;
  keep its `!ok` branch as an internal-error return rather than deleting it.
- Keep the `prioFill` / `prioClose` ordering. Fills before closes still
  matters: a buy that completes in a bucket must be credited that bucket's
  units before its slot is released and its sell is placed.
- `ordBuyFill` / `ordSellFill` can stay as they are. They now order events
  that can no longer collide within one trade, which is harmless, and
  removing them is churn.

In `internal/backtest/portfolio.go`:

- The doc comment on `Portfolio` describes the two-slot policy at length
  ("even for a partially-filled buy still open in another slot, since
  SimulateFlip can hold a live buy and a live sell open on the same trade
  simultaneously"). Rewrite it. That paragraph is the rationale for a rule
  this plan removes.
- `CloseSell` returns `unsold = s.Qty - s.Filled`. Under the new policy
  `s.Qty` is the final acquired count and the buy is already closed, so this
  is now correct. Its one caller still ignores it in favour of
  `tr.bought - tr.sold`. Either wire the caller to it or drop the return
  value — do not leave two disagreeing sources for the same number.

## Tests

`TestReplayPartialBuySellNeedsItsOwnSlot` pins the behavior being removed.
Delete it and replace it with a case pinning the new rule: a buy that
partially fills, then continues filling, opens NO sell offer until it
closes; and at that close the sell appears in the buy's own slot with a
deadline of `buyCloseTS + sell_window`.

`TestReplayCycleOneCommitmentBlocksCycleTwo` and
`TestReplayTerminalRoundTripReleasesForCycleTwo` both use `evFullBuy`, which
fills all ten units in the bucket at `+300`, so the buy completes and closes
there and the sell opens there under both old and new policy. Expect them to
pass unchanged. Verify that rather than assuming it — if either moves, the
change did more than intended.

Add an asymmetric-window case, since that is the gap that hid the original
defect. Horizon 1.0h, sell window 0.5h, one tick, one buy fill early and one
late. Under the new policy both fills land before the buy closes, so the
sell covers all of them. Assert the account reconciles and no units are
stranded. Build it the way the file's other cases are built: literal
buckets, quantities derived by hand from `estimators.ReplayFillRate = 0.10`,
never by calling `SimulateFlip` inside an assertion.

`evCfg` hardcodes `HorizonHours: 0.5, SellWindowHours: 0.5`. Add a variant
taking both rather than changing `evCfg` and disturbing the cases already
pinned against it.

Confirm the asymmetric test FAILS on today's code before the fix lands. The
reference failure is `diff -900` on the reconciliation, with `status="sold"`
and a nil boundary. Both `98610c7` and `9bc560b` shipped with a check that
existed but never bit; do not add a third.

## Re-baselining

`internal/backtest/testdata/replay_core_parity.json` is a compact
single-line JSON fixture. Edit it by targeted string replacement of the
specific numbers that moved. Do NOT reformat the file — a whole-file rewrite
produces a 60,000-line diff and destroys the only thing that makes the
change reviewable.

For the e2e golden, follow the standard set by `98610c7`: itemize every
trade whose P&L moved, show old and new, and demonstrate that the deltas sum
to exactly the change in `Total`. If they do not sum, something else moved
and must be explained before anything is baselined.

Both `GP/cycle` and `GP/hour` must be re-derived from the same run.
`GPPerHour == GPPerCycle / HorizonHours` (`replay.go:566`), so moving one
without the other is a mistake. The e2e bands are now 2 gp
(`plans/done/2026_09_09-test-e2e-numeric-tolerances.md`, DONE 2026-09-09, commits `7e7d6cf`
and `c1a2217`), so a stale half fails on its own — do not widen them to make
a re-baseline easier.

## Sequence, scope, and validation

1. `plans/done/2026_09_09-test-e2e-numeric-tolerances.md` — DONE 2026-09-09. The bands are
   2 gp, so the re-baseline below happens against a band that detects a 5 gp
   drift. Nothing to do; this step is recorded so the ordering stays legible.
2. `PLAN.md` §6 rewrite.
3. Code, then tests, then fixtures.

One other plan moves these same fixtures:
`plans/2026_09_09-calibrate-queue-share-selection.md`, which will change
`estimators.BuyQueueShare` / `SellQueueShare`. Those constants do not feed the
replay's own fills (that is `ReplayFillRate`), but they do feed
`evaluate.Evaluate`, so they change which candidates a cycle picks and at what
size — and therefore every backtest fixture. It is BLOCKED on new observation
data as of 2026-09-10, so there is no conflict today. Do not let both be in
flight at once: two independent fixture-moving changes cannot be attributed
from a single diff.

This changes no shipped recommendation: `flip run`, `flip web` and the
scheduler do not use `internal/backtest`. It DOES change every backtest
aggregate, so any tuning conclusion drawn from a replay before this change
should be re-checked before it is relied on again.

Run `go test ./internal/backtest`, `go test ./internal/...`, `go vet ./...`,
and the full `e2e` module. Run the horizon sweep once with a reduced grid on
real data afterwards, since the asymmetric arms are the ones this plan
repairs and they are env-gated out of the normal suite.
