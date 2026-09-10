# The tool charges a slot for one trade, not for the whole order

Read `CLAUDE.md` first. Read `PLAN.md` section 2 for the model. Read the
`2026-08-23` entry in `tuning/CHANGELOG.md`. That entry made the slot time
per item. This document is the next fault in the same model.

## Terms

A slot is one Grand Exchange trade space. The operator has 8 slots. Slots
are the bottleneck, not gold.

`slot_hours` is the slot time the tool charges one suggestion. The tool
computes it in `quoteAt`, in `internal/evaluate/quote.go`.

`buy_wait_h` is the time the tool thinks the buy takes. The tool computes
it in `estimators.TouchStats`, in `internal/estimators/predict.go`.

`qty` is the number of units the tool tells you to buy. The tool computes
it in `SizeQty`, in `internal/evaluate/sizing.go`.

## The problem

`buy_wait_h` measures the time until the FIRST trade at your price. The
slot stays busy until the LAST unit fills. Those are different times. For a
large order they are very different.

## The evidence

Look at three orders the operator placed on 2026-08-23, nine minutes after
each went on the book. Read them in `ge_offers`, in `data/journal.db`.

Ancient essence: 3,978 units filled of 15,364.
Chaos rune: 5,000 units filled of 18,000.
Air rune: 3 units filled of 50,000.

Blood rune shows the same shape over a longer time. The operator bid 335
for 22,544 units at about 16:55. The order filled 18,117 units and was then
cancelled, near 17:47. The tool predicted a buy wait of about 5 minutes.
The first units did trade quickly. The order never finished in 50 minutes.

Every one traded at once. So `buy_wait_h` was right about the first unit.
Every one still held a slot nine minutes later. Air rune had moved 3 units
in nine minutes against an order of 50,000.

The tool charged each of these about 5 to 10 minutes of slot time.

## A warning about the new calibration

`flip grade` now prints a predicted buy wait and a realized buy wait. See
`CalibrationSummarize`, in `internal/grade/grade.go`.

The realized number is `BuyTouchTS` minus the run time. That is also the
time to the first trade. So both sides of that comparison measure the same
first touch.

The calibration will therefore look correct while the slot sits busy. Do
not read a good buy-wait calibration as proof that the slot cost is right.

## The hypothesis

`slot_hours` understates how long a suggestion holds a slot. The error
grows with `qty`.

The tool asks for a large share of the flow on purpose. `SizeQty` sizes
against the buy limit and against `conservativeFlow`, a low quantile of the
volume that trades at your price over the buy window. `QueueShare` is 0.15,
in `internal/estimators/estimators.go`. So the tool knows it is asking for
a slice of a whole window of flow. Then it charges time as if one unit
needed to trade.

If this holds, the tool over-ranks large orders in slow markets. That is
the same shape of error the flat `horizon/2` had, and it hides inside the
fix for it.

## Measure it before you change it

The truth is already in `data/journal.db`. `ge_offers` carries
`qty_filled`, `qty_total`, `posted_at_ms` and `completed_at_ms`. The
package `internal/tradelog/matching` reads those rows.

Take the operator's own filled orders. Compute the real time from posting
to full fill. Group by item and by order size. Compare that to the
`buy_wait_h` the tool predicted, which `suggestions.expected_buy_wait_h`
now stores.

Take care with the timestamps. `posted_at_ms` has a known bug, and this
measurement depends on it. See `runelite-plugin/.../offers/OfferTracker.java`.
When the plugin starts watching a slot that already holds an offer, it is
supposed to record an unknown (null) posted time. A race defeats that: a
`GrandExchangeOfferChanged` event can reach the tracker before
`adoptActiveOffers()` runs, and that path stamps the offer with the current
time. So an order placed an hour earlier can carry a posted time from the
moment the client logged in.

The same race writes a second row for an offer that already has one, under
a new uuid. The first row then freezes at whatever state it last held. So
`ge_offers` contains open orders that are not open, and one real order can
appear twice.

Blood rune on 2026-08-23 shows both faults. Row `c1997e0d` says posted
16:55, BUYING, 0 of 22,544. Row `f6b7e422` says posted 17:47, CANCELLED_BUY,
18,117 of 22,544. There was one order. The first row is a ghost.

Two rules for the measurement. Use rows in a terminal state, because a
non-terminal row can be a ghost. Treat a group of rows that share one
`posted_at_ms` to the second as suspect, because a login stamps a whole
batch at once.

Fix the plugin first if you can. A measurement of fill TIME cannot be
better than the timestamps it reads.

Report the ratio of real fill time to predicted wait, against order size.
That number sizes the whole problem.

## A proposed direction

Make the buy leg's time depend on the size of the order and on the flow,
not only on the first touch.

The parts exist. `conservativeFlow` already estimates the units that trade
at your price over the buy window. `qty` divided by that flow is a first
estimate of how long the order takes. How to combine that estimate with
the first-touch wait is the open design question.

Ask whether the sell leg has the same fault. `expected_hold_h` measures the
gap from the first buy trade to the first sell trade. It carries the same
defect by construction.

## What not to do

Do not raise `QueueShare` and do not cut `qty` to compensate. That changes
the size step to hide an error in the time step. The size would then be
wrong for its own purpose, and the timing error would still be there.

## Constraints

Do not add a key to `internal/config`. Rule 4 says no new knobs. Put a
strategy value in a named constant, in the package that owns it.

Keep every strategy computation auditable through `flip explain`.

`internal/estimators` holds exactly one fill walker, `SimulateFlip`. Read
the package doc comment before you add anything that walks buckets. Note
that `SimulateFlip` already grants a partial fill for each bucket, at
`ReplayFillRate` (0.10), and returns `Bought` and `Sold`. So the replay
path already holds a notion of partial fill that the live path does not.
The same doc comment forbids the replay to use `QueueShare`. Keep that
split.

Update `e2e/` in the same change.

Add an entry to `tuning/CHANGELOG.md`. State the trigger, the change, the
evidence, and the before and after numbers.

Bump `cliSemantics` in `cmd/flip/common.go` if the candidate population
changes. It is 8 now.
