# The sell leg — implementation log

Evidence record for `plans/done/2026_08_26-sell-leg-fill.md`. One section per phase: what
was measured or changed, and the numbers it moved.

---

## Phase 0 — measure, change nothing (2026-08-26)

### Method

Terminal-state SELL rows from `ge_offers` in `data/journal.db`, joined to
`data/market.db`. Same hygiene as the buy-side phase 0
(`plans/done/2026_08_26-order-size-time-log.md`), so the two are comparable:

- `is_buy = 0`, `state IN ('SOLD','CANCELLED_SELL')` — terminal rows only,
  because a non-terminal row can be a ghost (`plans/done/2026_08_25-time-to-fill.md`).
- Both `posted_at_ms` and `completed_at_ms` present, `completed > posted`.
- `posted_at_ms >= 2026-08-06`, the first date `market.db` has coverage for
  after the 2026-07-24 -> 2026-08-05 gap.
- Rows sharing a `posted_at_ms` SECOND with two or more others dropped: a
  client login stamps a whole batch at once. 692 rows in, 628 kept, 626
  with enough `market.db` history to score.

The charged sell-leg time is recomputed from the 24h of `market.db`
strictly before the offer was posted, as
`p*eff + (1-p)*sell_window` where `p` is
`estimators.TouchStats(s5m, Ask, offer_price, 1h, posted_at).Est.LCB()` and
`eff` is that call's `WaitH` — the ask-side twin of the buy-side
measurement, and the same expression `Quote.sellLegHours` evaluates.

Realized sell-leg time is `completed_at_ms - posted_at_ms`, reported both
raw and CAPPED AT THE SELL WINDOW. The capped number is the honest one: the
sell window is an operator deadline, and a model that frees the slot there
is not wrong about a position the operator chose to leave listed.

**One method caveat, stated up front.** The shipped model's `p_sell` is
CONDITIONAL on a bid touch (`RoundTrip`); this measurement uses the
unconditional ask-touch probability, because a standalone sell offer has no
paired buy to condition on without FIFO-matching it first. The conditional
probability is the higher of the two, which makes the charge SMALLER than
measured here. So the under-charge below is a lower bound.

### Result

| population | n | realized (capped) | charged | ratio | uncapped | filled fully |
|---|---|---|---|---|---|---|
| all terminal sells | 626 | 177.7h | 260.5h | **0.7x** | 4.0x | 70% |
| `qty_total` < 1,000 | 468 | 131.0h | 205.3h | 0.6x | 3.5x | 68% |
| `qty_total` 1k-9,999 | 87 | 19.3h | 37.1h | 0.5x | 3.6x | 71% |
| `qty_total` >= 10,000 | 71 | 27.4h | 18.2h | **1.5x** | 11.2x | 85% |
| filled fully | 440 | 123.5h | 170.6h | 0.7x | 5.0x | 100% |

And the money half — how much of the position actually sells:

| population | n | terminates incomplete | median filled frac of those | p75 duration |
|---|---|---|---|---|
| all | 626 | 30% | **0.00** | 0.46h |
| < 1,000 | 468 | 32% | 0.00 | 0.45h |
| 1k-9,999 | 87 | 29% | 0.01 | 0.23h |
| **>= 10,000** | 71 | 15% | **0.43** | **1.15h** |

### What it says

**This is not the buy leg's shape, and the headline is not "the sell leg is
under-charged".** Overall the sell leg is OVER-charged, 0.7x. That is the
`(1 - p_sell_lcb) * sell_window` term: `p_sell_lcb` is low, so most of the
charge is the full window, and most sells finish in minutes.

The defect is that the charge does not depend on the size AT ALL, and the
two bands prove it from opposite directions. Below ten thousand units the
tool charges 1.5x to 2x more slot time than the sale consumes. At ten
thousand units and above it charges two thirds of it.

The money half is the same story and is sharper. When a small sell order
terminates incomplete it has sold NOTHING — median filled fraction 0.00.
That is a price failure, and a price failure is exactly what a touch
probability models correctly. When a large one terminates incomplete it has
sold 43% of the position. That is a depth failure, and the model has no
term for it: `p_sell` is a touch probability, so those 57% unsold units are
being paid `net_unit` in full.

So the correction is targeted, and narrow by construction. It cannot move a
small order, whose position clears inside the first touching bucket and
whose `t_sell` therefore equals `hold_h` exactly. It only moves the large
end — which is the same end the buy-leg change sized UP into, and the most
likely explanation for the stuck share that rose when it shipped.

**What this phase does NOT address, and a reader should not expect it to:**
the 0.6x over-charge on small orders lives in the `(1 - p_sell_lcb)` branch
and in the unconditional sell leg (`quoteAt`'s documented asymmetry). Both
are out of scope here, both err conservatively, and neither is touched.

Baseline for the later phases: **1.5x under-charge for orders of 10k+
units, and 57% of an incomplete large position paid as though it sold.**

---

## Phase 1 — correct the measuring stick (2026-08-26)

`panel.realizedSlotHours` charged the sell leg `s.HoldH`, the FIRST sell
touch — the same defect under repair, in the same flattering direction. It
now charges the whole sell window unless `s.SellFrac >= 1`, exactly as the
buy leg has charged the whole horizon unless `s.BuyFrac >= 1` since
`plans/done/2026_08_26-order-size-time.md` phase 1.

A new driver, `TestControlBaseline`, reports the shipped strategy's own
numbers over the three evaluation windows. The arm drivers beside it cannot
express this comparison — both of their arms come from one build, and what
is being compared here is the tool before a change against the tool after
it.

Baseline, on the fully-corrected stick, panel pinned at
`end_ts=1787625000`, 413 ticks, 33,655 samples, 14,343 tradable:

| window | trades | gp/slot-hr | P&L | drawdown | stuck% | sell frac |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 99 | 13,122 | 1.79M | 0 | 10.6% | 0.773 |
| 2 | 245 | 17,911 | 5.65M | 44k | 9.7% | 0.704 |
| 3 | 280 | 8,931 | 3.84M | 115k | 13.6% | 0.636 |

Note the sell fraction: 23% to 36% of the units bought never sold inside
the window. The model was paying `net_unit` on all of them.

The buy-leg log's table is NOT comparable to this one — it was measured on
the half-corrected stick, where the sell leg was still charged at its first
touch. Its window-1/2/3 figures of 15,176 / 23,731 / 10,802 become
13,122 / 17,911 / 8,931 once the sell leg is charged honestly. Nothing
about the tool changed between those two readings; only the ruler did.

---

## Phase 5 — the shape of the objective (2026-08-26)

> **Superseded in part.** This section was measured with BOTH the money and
> the time change applied. The time change did not ship, so its numbers are
> not the shipped ones — see "Phase 5, corrected" at the end of this file.
> The conclusion that the objective now has a real interior maximum
> survives; the attribution to the sell leg's TIME does not.

**The objective now has a genuine interior maximum, and the sell leg was
indeed the reason it did not have one before.**

`plans/done/2026_08_26-order-size-time-log.md` states, in a section headed "Why the curve
has no peak: the sell leg", that gp/slot-hour rises, dips at each step of
the median fill time, and then goes exactly flat — and names the
size-independent sell leg as the cause. That guess was right. Measured on
the same 5m history, over each item's own GE buy limit, horizon 1.5h, sell
window 1h:

**Law rune** (limit 18,000; buy capacity 32,660, sell capacity 16,095):

| qty | E[bought] | fill_h | sell_h | slot_hrs | gp/slot-hr |
| --- | --- | --- | --- | --- | --- |
| 3,600 | 3,600 | 0.25 | 0.25 | 0.64 | 3,573 |
| 5,400 | 5,400 | 0.33 | 0.33 | 0.79 | 4,314 |
| **7,200** | 7,200 | 0.50 | 0.42 | 1.03 | **4,351** |
| 10,800 | 10,800 | 0.58 | 0.67 | 1.33 | 3,278 |
| 14,400 | 14,328 | 0.75 | 0.83 | 1.64 | 1,658 |
| 18,000 | 17,813 | 1.00 | 1.00 | 2.03 | **-249** |

That is not a plateau. Ordering the full buy limit — which is exactly what
the tool did before this change — turns a 4,351 gp/slot-hr trade into a
losing one. The reason is visible in the two capacities: the buy side can
supply 32,660 units and the sell side can absorb 16,095, so the last third
of a limit-sized order is inventory bought into a market that will not take
it back inside the window.

**Yew logs** (limit 13,000) peaks at 6,500 and declines gently after.
**Nature rune** (limit 18,000, sell capacity 58,510 against a buy capacity
of 28,022) is the exception and stays roughly flat inside its limit: its
sell side is twice as deep as its buy side, so the sell leg never binds.
That is the shape the old log generalised from, and it generalised from the
one item where this correction has nothing to do.

**It still flattens far ABOVE the buy limit**, and that part of the old
finding stands, for a reason worth stating precisely: both legs are
censored at operator DEADLINES, so the slot cost is bounded above by
`horizon + sell_window` however large the order, while expected units
bought is bounded by the market. Two bounded quantities cannot make a ratio
that falls forever. Nature rune unbounded still reads 7,770 gp/slot-hr at
131,072 units and 7,770 at 524,288.

So the accurate statement is: **inside the range an operator can actually
trade — up to the GE buy limit — the objective has a real maximum for items
whose sell side is thinner than their buy side, and goes flat for the rest.
Above the buy limit it is always flat.**

`SizeSearchMinGain` stays at 2%. It is no longer load-bearing for the
"prefer the smallest size" reason it was introduced with, since most curves
now have something to find, but the stepped local dips are still there
(Nature rune drops 5,690 -> 5,081 between 9,000 and 10,800 as its median
fill time crosses a bucket) and the hysteresis is what keeps the ascending
walk from stopping in one.

---

## Phases 2-4 — what shipped, and the 2x2 that decided it (2026-08-26)

### Built

`estimators.SellFillCurve`, over the conditioning population `RoundTrip`
already builds. The builder was extracted rather than duplicated, so
`p_sell`, `hold_h`, `E[sold]` and `t_sell` are four statements about one set
of historical moments; `testdata/round_trip.json` staying green is the proof
the extraction moved nothing.
`TestSellFillCurveMatchesSimulateFlip` pins the quantities start by start
against the canonical walker, and
`TestSellFillCurveSharesRoundTripConditioning` pins the shared population by
reproducing `RoundTrip`'s own `p` off it.

Two changes were then available, and were measured apart:

- **Money.** `Quote.value(units)` splits per unit instead of
  all-or-nothing at `p_sell_lcb`.
- **Time.** `sellLegHours` reads `SellH` instead of `RT.HoldH`.

### The 2x2

Panel pinned at `end_ts=1787625000`, three disjoint windows, on the
phase-1-corrected stick. Control: 13,122 / 17,911 / 8,931 gp/slot-hr.

| arm | window-1 | window-2 | window-3 | mean |
| --- | --- | --- | --- | --- |
| money only | **+1,845** | -1,708 | **+181** | **+106** |
| time only | -827 | +707 | -854 | -325 |
| both | -1,436 | -1,280 | -2,467 | **-1,728** |

Realized sell fraction (control 0.773 / 0.704 / 0.636):

| arm | window-1 | window-2 | window-3 |
| --- | --- | --- | --- |
| money only | **0.795** | **0.731** | **0.722** |
| time only | 0.747 | 0.700 | 0.617 |
| both | 0.740 | 0.760 | 0.720 |

**The money half carries the mechanism.** It is the only arm that improves
the realized sell fraction in all three windows, and it does so while
holding `gp/slot-hr` flat on average, cutting the stuck share (10.6% ->
8.3%, 9.7% -> 9.7%, 13.6% -> 13.5%) and reducing drawdown in two windows of
three (0 -> 8.8k, 44k -> 14k, 115k -> 93k).

**The time half does not, and the two together are worse than either.**
Each is roughly neutral alone; together they are -1,728. They compound: both
charges penalise size, and the tool gives up more order size than the extra
accuracy is worth.

### Shipped: the money. Not shipped: the time.

`sellLegHours` still reads `RT.HoldH`. `SellH` and `SellComplete` are
computed, carried on the `Quote` and printed by `flip explain`, so the
measurement is available and auditable — it is simply not charged.

The defect it would fix is real (phase 0: 1.5x under-charge at 10k+ units),
so this is a decision on evidence rather than a judgement that the charge is
wrong. One honest caveat, which is why the code was kept rather than
deleted: the harness may not be able to see the benefit. Its realized sell
leg charges the full sell window unless the position sold COMPLETELY, and
the realized sell fraction averages 0.48, so its sell-leg cost is very
nearly a constant. A strategy that clears its position faster earns almost
no credit there. That is a limitation of the ruler.

### Two defects found on the way, both fixed

**The sizing search ignored feasibility.** `chooseQty` took the best-scoring
size whether or not that size expected to acquire a whole unit; the check
table then rejected the item for the size the search had picked. It never
mattered while ordering more only helped, because the walk never landed on a
tiny size. Once the objective turned over it did, constantly: 12,597
candidates were being discarded this way, 3,988 of which had the buy-side
capacity to fill something larger. The search now applies the check table's
own `expected_fill` rule while choosing, and falls back to the best of the
rest when nothing is fillable, so an item that genuinely cannot fill still
reaches the check table and is still rejected there by name.

**The mark-out was charged at the wrong price.** `StuckMarkoutFrac`
(-2.45%) was fitted on positions that sold NOTHING. The per-unit split
applies a mark-out to partial leftovers too, which is a different event with
a different price. Measured per unsold unit as a fraction of the buy price,
training ticks only: fully stuck -0.0224 (n=4,233), partially sold -0.0127
(n=1,493). Charging the first rate against the second event over-penalised
partial fills by about 2x and was most of why the first pass sized orders
down too hard. `PartialMarkoutFrac` is the second rate.

### Where it lands

The sell side is the thinner of the two for **67%** of panel candidates
(median sell capacity / buy capacity 0.61). So this is not a rare correction
— it moves most items, and it moves them by sizing down.

Re-measured on real 5m history, horizon 1.5h, sell window 1h:

| item | buy cap | sell cap | old qty | new qty | gp/slot-hr at the buy limit |
| --- | --- | --- | --- | --- | --- |
| Law rune | 29,478 | 8,247 | 18,000 (limit) | 2,712 | **-8,466** |
| Yew logs | 10,825 | 4,492 | 13,000 (limit) | 1,110 | -2,467 |
| Nature rune | 22,239 | 78,939 | 18,000 (limit) | 18,000 | +5,485 |

Nature rune is the control case: its sell side is deeper than its buy side,
nothing binds, and the tool still orders the full limit.

### Phase 5, corrected

The phase 5 section above was written against the combined change and its
numbers are superseded by the table here. Its conclusion survives and is
stronger: the objective now has a genuine interior maximum inside the buy
limit. What was wrong is the CAUSE. It is not the sell leg's time — that did
not ship. It is the sell leg's MONEY: past the depth the sell side can
absorb, extra units are not merely unpaid, they are charged a mark-out, and
that is what drives the score negative rather than flat.

### Calibration note

The sell-side head is optimistic, not pessimistic: predicted sell fraction
0.637 against a realized 0.481 (n=14,979), a ratio of 0.76x. So the sizing
is if anything still too generous, and the loss the time arm showed is not
explained by the model under-predicting sales.

`expected_hold_h` is unchanged and still journals `RT.HoldH`, so `flip
grade`'s predicted/realized hold pair stays first-touch against first-touch
on both sides.
