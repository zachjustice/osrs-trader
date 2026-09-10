# Order size and slot time — implementation log

Evidence record for `plans/done/2026_08_26-order-size-time.md`. One section per phase:
what was measured or changed, and the numbers it moved.

---

## Phase 0 — measure, change nothing (2026-08-26)

### Method

Terminal-state buy rows from `ge_offers` in `data/journal.db`, joined to
`data/market.db`:

- `is_buy = 1`, `state IN ('BOUGHT','CANCELLED_BUY')` — terminal rows only,
  because a non-terminal row can be a ghost (`plans/done/2026_08_25-time-to-fill.md`).
- Both `posted_at_ms` and `completed_at_ms` present, `completed > posted`.
- `posted_at_ms >= 2026-08-06`, the first date `market.db` has coverage for
  after the 2026-07-24 → 2026-08-05 gap.
- Rows sharing a `posted_at_ms` SECOND with two or more others dropped: a
  client login stamps a whole batch at once. 469 rows in, 443 kept.

For each kept row the predicted wait is `estimators.TouchStats(s5m, Bid,
offer_price, 2h, posted_at).WaitH` — recomputed from the 24h of `market.db`
strictly before the offer was posted, so it is the number the tool WOULD
have produced at that price and moment. A second, smaller check joins the
tool's OWN stored `suggestions.expected_buy_wait_h` (v4, so only rows after
2026-08-23) to the offer placed within 15 minutes of that run.

Realized buy-leg time is `completed_at_ms - posted_at_ms`. It is reported
twice: raw, and CAPPED AT THE HORIZON. The capped number is the honest one
— the buy window is an operator deadline, and a model that frees the slot
at the horizon is not wrong about an order the operator chose to leave up
for nine hours. `realizedSlotHours` in `internal/experiment/panel` charges
the buy leg the same way.

### Result

Aggregate under-charge — total realized buy-leg hours over total charged
hours. The SUM is the right statistic here: gp/slot-hr is a rate, so it is
distorted by the total slot time, not by the median row.

| population | n | realized (capped) | charged | under-charge |
|---|---|---|---|---|
| all terminal buys | 440 | 226.3h | 138.6h | **1.6x** |
| fully filled (BOUGHT) | 279 | 140.2h | 82.9h | 1.7x |
| `qty_total` < 1,000 | 309 | 147.2h | 100.5h | 1.5x |
| `qty_total` 1k–10k | 56 | 17.7h | 17.7h | **1.0x** |
| `qty_total` >= 10k | 75 | 61.4h | 20.3h | **3.0x** |

Uncapped, the same table reads 10.1x overall and 39.5x for `qty_total >=
10k`: seventy-five orders of ten thousand units or more held slots for 804
hours in total, an average of 10.7h each against a 2h buy window. That
number is not the model's error — the operator left those orders up — but
it does say what happens in the market the model is being asked to price.

Against the tool's own journaled `expected_buy_wait_h` (n=61, the only
rows where that column exists):

| population | n | median realized / predicted |
|---|---|---|
| `qty_total` < 1,000 | 32 | 0.8x |
| `qty_total` >= 1,000 | 29 | **4.9x** |

### What it says

The defect is real, it is monotone in order size, and it is concentrated at
the large end. Below a thousand units the charge is roughly right (1.0–1.5x).
At ten thousand units and above the tool charges a third of the slot time
the order actually consumes.

That is the answer to the plan's open question about the buy limit binding
hard, and it is the opposite of the reassuring version: the limit does NOT
protect the mid-volume band from the error, it protects the 1k–10k band
specifically (1.0x), while items whose limit is large enough to let a
10k-unit order through carry the whole 3.0x.

Baseline for phases 3 through 5: horizon-capped aggregate under-charge
**1.6x overall, 3.0x for orders of 10k+ units**.

---

## Phase 1 — one objective, in one place (2026-08-26)

### Trigger

Four copies of the ranking objective, already drifted. `evaluate` gained
the stuck-branch mark-out charge; `panel.BaselineScore`,
`markout.Charge.Score` and `statecorr` each carried their own hand-written
version of the formula and none of them had any reason to fail. The
harness's CONTROL arm was therefore a strategy the tool no longer shipped,
and every later phase of this plan is judged by that harness.

### Change

`panel.Sample` now carries the whole `evaluate.Quote` instead of a
flattened copy of the numbers a consumer happened to need. `BaselineScore`
is one line: `s.Quote.Score()`. The loose `Buy`/`Sell`/`Qty`/`NetUnit`/
`FullFlow`/`SlotHours`/`PBuy*`/`PSell*` fields are gone, replaced by
accessor methods that read the Quote, so there is no second copy to fall
out of date.

Arms now perturb inputs rather than re-implementing the objective. An arm
whose formula a Quote cannot express gets exactly ONE seam,
`panel.ScoreWithPerUnitDelta(q, delta)` — the shipped score plus an
explicit gp-per-bought-unit term. `markout` was rewritten onto it: its arm
is now the difference between the fraction it fits and the constant the
shipped Quote already charges.

`evaluate.Quote.Units()` was added — the unit count `EProfit` is computed
over, today exactly `Qty`. It exists so the assumption "we buy every unit
we order" lives in one named place, which is what phase 3 replaces.

`internal/experiment/statecorr` (6 files, ~1,070 lines) was deleted: a
closed, rejected experiment carrying a hardcoded algebraic inversion of
`quoteAt`'s slot-hours expression that phase 4 turns into silent garbage.
`panel.WaitOrHorizon` went with it (statecorr was its only caller), and the
shared harness env vars were renamed `STATECORR_OUT`/`STATECORR_END_TS` ->
`PANEL_OUT`/`PANEL_END_TS`. The writing was kept and annotated:
`plans/done/2026_08_25-state-correction.md`, `plans/done/2026_08_25-state-correction-log.md` and the
`2026-08-24` CHANGELOG entry are the evidence record for a rejected
hypothesis and are the reason nobody re-runs it.

### The test that pins it

`internal/experiment/panel/objective_test.go`.
`TestBaselineScoreIsShippedScore` asserts `BaselineScore(sample) ==
q.Score()` over a spread of quotes including zero-profit,
negative-expected-profit and zero-slot-hours cases;
`TestNegativeProfitSurvivesTheBaseline` guards that the spread still
contains the negative case, which is where a copy is most likely to
disagree. `TestScoreWithPerUnitDeltaIsAdditive` pins the seam: zero delta
is the shipped score exactly. Hermetic — they run in
`go test ./internal/...`, unlike the gated drivers beside them.

### Evidence: the markout driver re-run

Same panel, same pin (`end_ts=1787625000`, 415 ticks). Full table in
`plans/done/2026_08_25-markout-charge-log.md`.

The control moved, as expected: 11,926 -> 12,918, 18,408 -> 22,335, 1,705
-> 2,991 gp/slot-hr across the three windows. That is exactly the gain the
mark-out experiment measured, now sitting in the baseline where it belongs.

Arm A (flat charge) is now the control EXACTLY — +0.0 gp/slot-hr and
identical P&L in all three windows — because the fraction it re-fits per
split (−0.0241 / −0.0245 / −0.0248) is the shipped constant, and a matching
fit is a zero delta through the seam. The **arm-versus-control conclusion
is unchanged**: arm B (per-liquidity) still fails to beat the flat charge,
winning 1 of 3 windows at a mean absolute of −14.

### Behaviour change

None in the shipped tool. `go vet ./...` and `go test ./internal/...` clean.

---

## Phase 2 — `SlotHours` becomes a method (2026-08-26)

`Quote.SlotHours` was a stored field. `CapQuoteToBudget` scales `Qty` down
on a copy and did not recompute it — harmless while the slot time is
independent of `Qty`, and silently wrong the moment phase 4 makes it depend
on `Qty`.

It is now a method over stored inputs, alongside `EProfit()` and
`CycleProfit()`. The two windows the quote was priced under (`HorizonH`,
`SellWindowH`) moved onto the `Quote` so it is self-contained; the two
medians and the two probabilities were already there.

**No behaviour change.** The fixture-pinned `TestEvaluateFullCheckTable`
and the whole e2e suite pass untouched, which is the point of doing it as
its own phase.

---

## Phases 3, 4 and 5 (2026-08-26)

### What each phase changed

**Phase 3 — expected units bought.** `estimators.FillCurve` answers, over
the same censor-safe start population `TouchStats` builds, how many units
an order of `qty` would ACQUIRE in the buy window and when it would finish.
`Quote.Units()` reads it in place of the bare `Qty`, so profit is paid on
what the market supplies rather than on what was asked for. `CycleProfit`
runs its cycle-sized order through the same model.

A quote carries the fill model as an `estimators.FillLadder` — 33
equally-weighted quantiles of the per-start capture distribution — not a
single expectation, because the order size is not fixed once the quote
exists: `CapQuoteToBudget` caps it to gold and `CycleProfit` asks about a
different size again. Carrying the SHAPE is what lets those callers
re-derive instead of scale.

A new `expected_fill` check sits between `min_qty` and `min_profit`: the
order must expect at least one WHOLE unit. It is separate from `min_profit`
for two reasons. It is a different failure with a different fix. And with
`min_profit_per_slot: 0`, an item with no expected fill has a cycle profit
of exactly zero, which CLEARS a `>= 0` floor — without the check, "nothing
is known to fill here" would have read as "no worse than break-even". That
was a real regression the panel caught: the candidate pool grew 17,912 ->
18,631 before the check went in.

**Phase 4 — time depends on size.** The buy leg of `SlotHours()` reads
`FillH` (the median time to fill the whole order) instead of `BuyWaitH`
(the median time to its first trade). `BuyWaitH` stays on the quote and in
`flip explain` — it is still the right answer to "is this price
competitive", it is simply not the slot cost.

**Phase 5 — choose the size.** `SizeQty` replaces
`min(limit, max(QueueShare*FullFlow, min(FullFlow, ImpactFreeUnits)))` with
a search over a geometric grid of candidate sizes, scoring each with the
shipped `Quote.Score()`. `ImpactFreeUnits` is deleted, not retuned.

### The plan was wrong about the shape of the objective

`plans/done/2026_08_26-order-size-time.md` argues that a flattening numerator over a rising
denominator gives the score a real interior peak. Measured, it does not.

The numerator does flatten. The denominator flattens too: the buy leg is
bounded above by the horizon, because the operator frees the slot at their
deadline whether the order finished or not. And the denominator is
STEPPED — the fill time is a median over historical starts, so it moves in
whole 5-minute buckets, and the ratio dips at every step.

So gp/slot-hour rises overall, dips locally at each step, and goes exactly
flat once both halves saturate. On real 5m history from `market.db`
(Nature rune, buy limit 18,000, horizon 1.5h):

| qty | E[bought] | fill_h | slot_hrs | gp/slot-hr |
| --- | --- | --- | --- | --- |
| 4,096 | 3,923 | 0.83 | 1.15 | 1,489 |
| 16,384 | 12,781 | 1.25 | 1.48 | 3,778 |
| 32,768 | 20,803 | 1.50 | 1.68 | 5,428 |
| 65,536 | 27,260 | 1.50 | 1.68 | 7,113 |
| 131,072 | 30,241 | 1.50 | 1.68 | **7,891** |
| 262,144 | 30,241 | 1.50 | 1.68 | **7,891** |

There is no single maximum to find. A strict argmax lands on the largest
size the grid offers — the "order more" answer the whole exercise exists to
stop giving — so the search needs a stated preference: a larger order must
beat the incumbent by more than `SizeSearchMinGain` (2%) to displace it,
making the answer the smallest size that reaches the flat top. Two per cent
sits just under the fill ladder's resolution (33 bands, about 3% each), so
the rule never trades away a gain the model can actually resolve. The
hysteresis also keeps the walk from landing just before a step.

**It rarely binds, and that should temper how much weight the rule is
given.** For any item whose GE buy limit is reached before the curve
flattens — most of them, since limits sit well below a liquid item's flow —
the limit IS the answer and the rule never fires. Nature rune's limit is
18,000 and the curve does not flatten until ~131,000, so the tool orders
18,000. Sizing a liquid item to its full buy limit is the correct call
under this model, and it is what the tool now does.

`TestSizeQtySearchStopsAtTheFlatTop` pins the invariant the walk actually
maintains (nothing on the grid beats the chosen size by more than the gain
band; nothing smaller is within it) rather than an interior optimum the
model does not produce. `TestSizeQtyPrefersTheBuyLimitForALiquidItem` pins
the common case.

### Why the curve has no peak: the sell leg

Worth stating separately, because it is a known gap and not a fact about
markets. The SELL leg of `SlotHours` does not depend on the order size at
all — `p_sell_lcb * hold + (1 - p_sell_lcb) * sell_window`, with no `qty`
in it anywhere. The model currently believes a 30,000-unit rune position
unloads exactly as fast as a 1-unit one.

That is the only reason ordering more never turns unprofitable here. It is
also the most likely explanation for the one number that moved the wrong
way in validation — stuck share up from 5.0% to 10.1% and from 8.0% to
9.4%: the tool is sizing up into a sell leg that does not charge it for
doing so. Fixing that is the next document, and it may give the objective a
genuine maximum.

### The measuring stick had the same defect

`plans/done/2026_08_26-order-size-time.md` says `panel.realizedSlotHours` "already charges
the buy leg to the actual fill", so it is an honest stick for this work.
It did not. It charged `TBuyH`, the first TOUCH — the same quantity phase 4
is replacing, and in the direction that flatters the fix: an arm that
orders more would have been credited the same slot time as one that orders
less.

It now charges the whole horizon to any order that did not fully fill,
which is what actually happened to the slot. (`SimulateFlip` reports the
first touch and the quantity, not the moment the quantity was reached, so a
fully-filled order is still charged at its first touch. The stick remains a
lower bound on realized occupancy — a much tighter one.) **Every number
below is on the corrected stick, and the pre-change baseline was
re-measured on it too, so the comparison is like for like.**

### Result

Panel pinned at `end_ts=1787625000`, 415 ticks (2026-08-16 .. 2026-08-25),
three DISJOINT evaluation windows, 2.5h embargo. Control gp/slot-hr:

| window | before (semantics 9) | after phase 3 | after phases 3+4+5 | absolute | percent |
| --- | --- | --- | --- | --- | --- |
| 1 | 7,284 | 11,429 | **15,176** | **+7,892** | +108% |
| 2 | 4,933 | 18,735 | **23,731** | **+18,798** | +381% |
| 3 | 3,967 | 4,118 | **10,802** | **+6,835** | +172% |

Mean absolute **+11,175 gp/slot-hr**; mean excluding window-3 **+13,345**.
Positive in all three windows and LARGER without window-3 — the opposite of
the small-denominator pattern that made the state-correction result
untrustworthy, and the same shape the mark-out charge showed before it
shipped.

Realized P&L over each window rose 885k -> 1.79M, 1.22M -> 5.65M, 1.48M ->
3.84M. Drawdown improved in the two windows that had any: 358k -> 44k and
208k -> 115k.

Not everything moved the right way. The **stuck share rose** in two of
three windows (5.0% -> 10.1%, 8.0% -> 9.4%) and fell in the third (16.8% ->
12.9%): larger orders end the window half-filled more often. The mark-out
charge already prices that branch, and gp/slot-hr is up despite it, but it
is the honest cost of sizing up and it is where the sell-leg work (the next
document) should expect to find something.

The candidate pool SHRANK, 17,912 -> 14,343 tradable candidates, on the new
`expected_fill` check.

### Where the change lands

Phase 0 predicted the correction would concentrate in large orders, and it
does — but the sizing moved in BOTH directions, which phase 0 could not
have shown:

- Liquid commodities size UP toward their buy limit. Law rune in the
  `evaluate` fixture goes 17,114 -> 18,000 units (its limit); Water rune in
  the e2e corpus goes 28,033 -> 49,355.
- Thin, expensive items COLLAPSE. Abyssal whip goes 8 units -> 1; Dragon
  claws goes 2 -> 1 and is then rejected at `expected_fill`, because an
  order of one unit expects to acquire 0.15 of it.

The backtest replay shows the same split from the other side: on the
`custom_order_short_span` fixture, realized total P&L goes 118,701 ->
744,343, entirely from Water rune orders that are ~9x larger and still
fill 74% of the way.

### The `flip grade` warning still stands

`CalibrationSummarize` compares a predicted buy wait against a realized buy
wait and BOTH are times to the first touch. It will go on looking correct
while the slot sits busy. `expected_buy_wait_h` is still journaled and is
still the first-touch prediction; the slot cost is now built from a
different quantity, and the calibration does not see it.

---

## The plan's open questions, answered

**Does `QueueShare` survive phase 5?** Yes, but with a different job. It is
no longer a fraction a sizing formula multiplies by — there is no sizing
formula. It is the capture rate the fill model uses
(`estimators.NewFillCurve`), i.e. the share of the volume at your price you
win from other players, which is what the constant always meant. Reading
the operator's realized capture out of `ge_offers` per item was considered
and not done: `ge_offers` has 443 usable terminal buy rows over the whole
window against thousands of items, so a per-item capture rate would be
fitted on one or two observations for all but a handful of runes. Revisit
when the offer history is a year old, not a month.

**What happens when the buy limit binds hard?** Not what the plan expected,
and the difference matters for how the change is reported. The plan
supposed the limit would cap `qty` far below anything flow-related for
high-volume items, making the correction small there. Phase 0 says the limit
protects the **1k–10k band specifically** (1.0x — charged exactly right),
while items whose limit is large enough to let a 10k-unit order through
carry the whole 3.0x error. The correction is concentrated at the top of the
size range, not in the middle of it.

**Was the flat `horizon/2` closer to the truth for large orders than the
first-touch estimate that replaced it?** Yes, for orders of ten thousand
units or more. On the same phase-0 rows, against realized buy-leg hours
capped at the horizon:

| order size | flat `horizon/2` | first touch |
| --- | --- | --- |
| all (n=440) | 1.9x over-charged | **1.6x under-charged** |
| < 1,000 units (n=309) | 2.1x over | **1.5x under** |
| 1k–10k (n=56) | 3.2x over | **1.0x — right** |
| >= 10k (n=75) | **1.2x over** | 3.0x under |

The semantics 7 → 8 entry in `tuning/CHANGELOG.md` has been qualified
accordingly. The per-item estimate was still the right SHAPE — a constant
cannot make gp/slot-hr a rate — but the quantity it estimated was the wrong
one for a large order.

## What was deliberately not done

The sell leg. `expected_hold_h` measures the gap from the first buy trade to
the first SELL trade and carries the identical defect by construction: it
times the first unit sold, not the last. It is real, the stuck-share numbers
above suggest it got worse under this change, and it is next. Two legs at
once would make the result unattributable.

---

## Correction: "you never get all the units you order" is false

Raised by the operator, whose experience is that buy orders do fill. They
are right, and the claim as first written was wrong. The measurement, on
the same phase-0 population (terminal buy rows, 2026-08-06 onward,
login-stamped batches dropped, n=468):

| population | n | fills completely | completes <= 1.5h | full-fill time p75 | p90 |
| --- | --- | --- | --- | --- | --- |
| all | 468 | **65%** | 52% | 0.70h | 10.88h |
| qty < 100 | 308 | 62% | 51% | 0.41h | 9.15h |
| qty 100–999 | 20 | 75% | 60% | 0.63h | 8.11h |
| qty 1k–9,999 | 56 | 62% | 59% | 0.18h | 1.21h |
| qty >= 10k | 84 | **75%** | **48%** | **10.78h** | 13.29h |

Two thirds of orders fill completely. The right statement is not "you never
get all your units" — it is "you do not always get them INSIDE THE BUY
WINDOW". Every quantity in this model is conditioned on the window, and the
qualifier was missing from the write-up.

The split is sharp rather than gradual. Of the 165 cancelled buys (35% of
the population), the median filled fraction is **0.17** and not one had
actually completed. So an order either fills, or it barely moves. That is
why `expected_fill`'s floor of one whole unit is a workable gate: the
middle of that distribution is thinly populated.

### A question for the operator this raises

`config.yaml` sets `horizon_hours: 1.5` and describes it as "how long a buy
offer sits before the next GE visit". The model treats that as a DEADLINE:
it charges the slot up to 1.5h and then frees it.

The history says the offers are not actually cancelled at 1.5h. For orders
of 10k units or more, the 75th percentile full-fill time is 10.78 hours.
Those slots were held for ten hours, not for one and a half.

Both readings have consequences and they point opposite ways:

- If the operator really does clear the board every 1.5h, the model is
  right and simply has stale evidence to learn from.
- If the operator leaves offers up until they fill, the slot is genuinely
  held for those ten hours, `horizon_hours` should be closer to the real
  visit interval (PLAN.md's operator model says ~4h), and the slot cost is
  STILL under-charged even after this change.

This is an operator-config decision, not a code defect, so nothing here was
changed on the strength of it. It is worth settling before the next
calibration pass, because it moves the buy-leg cost for exactly the large
orders this work re-priced.
