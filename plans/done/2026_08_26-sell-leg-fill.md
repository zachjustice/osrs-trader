# The sell leg charges and pays for one trade, not for the whole position

Read `CLAUDE.md` first. Read `PLAN.md` section 2 for the model. Read
`plans/done/2026_08_26-order-size-time.md` and `plans/done/2026_08_26-order-size-time-log.md` — this
document is the change that document deferred, and it does not repeat the
method established there.

## Terms

A slot is one Grand Exchange trade space. The operator has 8. Slots are the
bottleneck, not gold.

`slot_hours` is the slot time the tool charges one suggestion.
`Quote.SlotHours` computes it, in `internal/evaluate/types.go`. It has two
legs. The buy leg is fixed. The sell leg is this document.

`p_sell` is `RoundTripResult.Est`, from `estimators.RoundTrip` in
`internal/estimators/predict.go`. It is the chance the ask price is TOUCHED
at all inside the sell window, given the bid was touched. It says nothing
about depth.

`hold_h` is `RoundTripResult.HoldH`. It is the median gap from the first
bid touch to the FIRST ask touch.

## The problem, in one line

The tool sizes a position against the buy limit, then prices its sale as if
one trade cleared it.

## The two defects

**Time.** `sellLegHours` is `p_sell_lcb * hold_h + (1 - p_sell_lcb) *
sell_window`. `hold_h` times the first unit sold. The slot is held until
the last. There is no `qty` in that expression anywhere, so the model
believes a 30,000-unit rune position unloads exactly as fast as a 1-unit
one.

**Money.** `perUnitValue` splits all-or-nothing at `p_sell_lcb`: either the
whole position sells at `net_unit`, or none of it does and the whole thing
marks out at `StuckMarkoutFrac`. Since `p_sell` is a TOUCH probability, a
large position is paid as though the market absorbed all of it the moment
the price was reached.

## Why now

`plans/done/2026_08_26-order-size-time.md` fixed the buy leg and said this was next. It
left two loose ends that both land here.

The objective has no peak. `plans/done/2026_08_26-order-size-time-log.md` records that
`gp/slot-hr` rises, dips at each step of the median fill time, and then
goes exactly flat — so `SizeQty` has to be TOLD to stop rather than finding
a maximum. The reason is named in that log: the sell leg does not depend on
the order size, so ordering more never turns unprofitable.

The stuck share rose. In two of three validation windows it went 5.0% ->
10.1% and 8.0% -> 9.4%. The log's own reading: "the tool is sizing up into
a sell leg that does not charge it for doing so."

## The design

Mirror the repaired buy leg, and nothing else.

A sell-side fill curve over the conditioning population `RoundTrip` already
builds, answering two questions about a position of a given size:

1. `E[sold | units]` — the units the position is expected to shed inside
   the sell window.
2. `t_sell(units)` — the recency-weighted median time until that sale
   completes, or the full sell window when it does not.

Then the money becomes a per-unit split instead of an all-or-nothing
branch,

    sold  = p_sell_lcb * E[sold | units]
    stuck = units - sold
    value = sold * net_unit + stuck * mark_per_unit

and the time becomes

    sell leg hours = p_sell_lcb * t_sell(units) + (1 - p_sell_lcb) * sell_window

`p_sell` keeps its present meaning. Touching and filling are different
events and the check table keeps showing them separately — the same rule
the buy leg follows.

Both reduce EXACTLY to today's formulas when the sell side absorbs
everything, which is what makes the result attributable to depth alone.

## What not to do

Do not re-express `RoundTrip` on `startGrid`. Its start range differs
slightly and `p_sell` would move — a change beyond the intended one, in the
fixture that feeds the whole ranking. Share the conditioning population by
extracting the builder `RoundTrip` already has, and prove the refactor by
`internal/estimators/testdata/round_trip.json` staying green.

Do not fix the OTHER sell-leg asymmetry in the same change. `quoteAt`
charges the sell leg unconditionally rather than scaling it by `p_buy`, so
a slot whose buy never fills is over-charged. It is a different defect
(conditioning, not first-unit-vs-last-unit), it errs conservatively, and
two changes at once makes the result unattributable.

Do not lengthen the sell window to make positions clear "on time". The
window is an operator deadline, not an estimate.

## Constraints

Do not add a key to `internal/config`. Named constants live in the package
that owns them.

Keep every computation auditable through `flip explain`.

Update `e2e/` in the same change. Bump `cliSemantics` in
`cmd/flip/common.go`; it is 10 in the working tree. Add an entry to
`tuning/CHANGELOG.md`.

Validate with `internal/experiment/panel` at a pinned `end_ts`, three
disjoint windows, absolute gp/slot-hr differences beside percentages. The
harness's own sell leg carries this same defect and must be corrected
first — see the log.

## The pre-registered read

The change is judged on the stuck share falling without `gp/slot-hr`
falling. A `gp/slot-hr` gain that arrives with an unchanged stuck share
means something else moved.

## Outcome: half of this shipped

Recorded here so the document is not read as a description of the code.

**The money shipped.** The per-unit sold/stuck split is live, with a second
mark-out rate for the partial case. Sell completion improved in all three
validation windows and `gp/slot-hr` was flat on average.

**The time did not.** `sellLegHours` still reads `hold_h`. Charging
`t_sell` lost in all three windows on its own, and lost much more in
combination with the money change. `SellFillCurve` computes it, the `Quote`
carries it, `flip explain` prints it — it is measured and reported, simply
not charged. `evaluate.Quote.sellLegHours` carries the reasoning and
`plans/done/2026_08_26-sell-leg-fill-log.md` the numbers.

That split was only visible because the two were measured separately. The
combined change looked like a straightforward loss; the 2x2 showed one half
carrying the benefit and the other paying for it.
