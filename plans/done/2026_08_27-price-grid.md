# The price grid searches the wrong axis

Read `CLAUDE.md` first. Read `PLAN.md` section 2 for the model. Read
`plans/2026_08_25-stale-buy-price.md` for the centroid trap — that document names the
hazard this one is built on top of, and getting it wrong is how the last
attempt at price-sensitive fill died. Read `plans/done/2026_08_26-order-size-time.md` and
`plans/done/2026_08_26-sell-leg-fill.md` for the method; this document does not repeat it.

`plans/done/2026_08_27-price-grid-log.md` carries every number quoted here, the scripts
that produced them, and the three claims that did NOT replicate.

## Terms

A **plan** is a priced (buy, sell) pair. `quoteAt` prices one, in
`internal/evaluate/quote.go`. `Evaluate` prices several and keeps the one
with the best `Score()`.

`QGrid` is the set of buy-side quantiles the plans are drawn from —
`{0.10, 0.20, 0.30, 0.40, 0.50}`, in `internal/evaluate/constants.go:264`.
Buy level is quantile `q` of the cleaned bid side; sell level is quantile
`1-q` of the cleaned ask side. `cleanLevel`
(`internal/evaluate/helpers.go:101`) computes both, as a volume-weighted
quantile with a `LevelHalfLifeH` recency weight.

The **bid/ask series** is the OSRS Wiki 5-minute `avgLowPrice` /
`avgHighPrice`. Each bucket is a volume-weighted CENTROID over every trade
on that side in those five minutes.

The **spread** is `ask_level - bid_level`. It is the axis a quote actually
moves along.

**Grid span** is the gp distance between the highest and lowest DISTINCT
INTEGER buy level the five q points produce. It is what the price search
can reach.

## The problem, in one line

The grid samples the dispersion of where trades happened, and a quote lives
in the gap between where they happened on each side. Those are different
axes, and for a liquid item the first is much smaller than the second.

## The same thing, with the arithmetic

For an item that trades hundreds of times in a five-minute bucket, the
volume-weighted centroid of those trades is a stable number. Five quantiles
of a stable number are five copies of that number. The dispersion the q
grid measures is the dispersion of a MEAN, and it shrinks with the trade
count — while the spread, the thing a quote can actually move through, does
not shrink at all.

Measured over the 24 hours of `data/market.db` ending 2026-08-27T18:05Z, on
the 416 items with at least 50% five-minute coverage on both sides:

| price band | n | median grid span | median spread | span/spread | span == 0 |
| --- | --- | --- | --- | --- | --- |
| <100gp | 70 | 1.0 gp | 1.0 | 0.13 | 32/70 |
| 100–1k | 114 | 2.5 | 8.0 | 0.24 | 33/114 |
| 1k–100k | 157 | 23.0 | 112.0 | 0.22 | 25/157 |
| >=100k | 75 | 15,392.0 | 74,845.0 | 0.16 | 1/75 |
| **ALL** | **416** | — | — | **0.18** | **91 (22%)** |

On the tool's own coverage gate (`MinCoverage = 0.10`, n=1,685) the same
median ratio is **0.07** and 37% of items have a span of exactly zero. So
the five-point price search explores somewhere between 7% and 18% of the
spread depending on which population you take, and for a fifth to a third
of items it explores **0 gp** — five plans, one price.

The median item's five q points collapse to **three** distinct integer buy
levels. On the live shortlist of 2026-08-27, half the rows collapse to
**one**: Law rune, Chaos rune, Death rune, Revenant ether and Ancient
essence each have exactly one buy price on the whole grid.

Law rune is the clean case. Its five q points are 124, 124, 124, 124, 124.
The grid cannot express "bid 125". On a 124gp item carrying a 2gp margin,
one gp is the entire decision, and the search cannot see it.

## The design

Anchor the grid on the spread as well as on the quantiles, and take the
union, so the change is a strict superset of what ships today.

    bidRef = cleanLevel(clean, Bid, q=0.50)
    askRef = cleanLevel(clean, Ask, q=0.50)
    spread = askRef - bidRef            (spread <= 0 -> no spread levels)

    buy_k  = round(bidRef + a_k * spread)
    sell_k = round(askRef - a_k * spread)     a_k in SpreadAlphas = {0, 0.15, 0.30, 0.45}

A plan becomes an integer (buy, sell) PAIR rather than a scalar `q`.
Enumerate the QGrid plans and the spread plans, deduplicate on the integer
pair, price each survivor, keep the best `Score()`.

**Dedup is the whole cost story.** At a 2gp spread every alpha rounds onto
the same one or two integers, so a thin item gains nothing and pays nothing.
At a 112gp spread the same four alphas are four levels the item has never
been priced at. Measured on the 416-item panel, the median item goes from 3
distinct integer buy levels to 5, and 19% of items gain no new level at all.
That degeneration is a feature: where there is nothing to search, the design
correctly manufactures no decision.

**Rounding, not truncation, and only on the new levels.** `quoteAt`
truncates its quantile levels (`int(*buyF)`), deliberately — both levels are
non-negative and truncation is the reference behaviour. Keep it, so that
every existing plan is bit-identical after this change and the diff is
attributable to the new plans alone. The spread levels ROUND, because
`a_k * spread` is a constructed offset rather than a quantile of an observed
price, and truncating a constructed offset biases every new level down by up
to a gp — which on a 2gp margin is the whole decision.

### The buy axis and the sell axis must be decoupled

This is the one place the design departs from the obvious version, and the
measurement is what forces it.

Both grids pair a buy with a sell DIAGONALLY: QGrid pairs `q` on the bid
with `1-q` on the ask, and the alphas pair `bidRef + aS` with
`askRef - aS`. A diagonal pairing hard-codes the assumption that you get
more aggressive on both legs at once. Its arithmetic consequence is that
every step up the grid burns margin from both ends, and `quoteAt`'s
existing `net <= 0 -> nil` guard eats the result.

On the panel, the diagonal spread plans are dropped by that guard **60% of
the time**, and 90% of the time at `a = 0.45`. The median item gains
**zero** new plan that is tradable after tax. On the live shortlist only
**4 of 20** items gain one.

Law rune, the flagship case, is the demonstration. The spread grid does
produce bid 125 — and pairs it with ask 126, whose after-tax margin is
**minus one gp**. The single gp the whole design exists to reach is
precisely the gp that eats the margin, because the design spent it twice.

Take the CROSS PRODUCT instead: every distinct buy level in the union
against every distinct sell level in the union. On the same panel that
raises the share of items gaining a tradable new plan from 36% to **77%**,
with a median of 12 new plans; on the live shortlist, from 4 of 20 to
**14 of 20**. Law rune's bid 125 becomes tradable the moment it is allowed
to keep the passive ask 128, at a net of 1.

This is not a bigger grid for its own sake. Buy aggressiveness and sell
aggressiveness are priced by two DIFFERENT fill models over two DIFFERENT
populations — `FillCurve` on `startGrid`, `SellFillCurve` on
`newSellConditioning` — and `plans/done/2026_08_26-sell-leg-fill-log.md` measured those two
sides as differing in depth by a median factor of 0.61. A model that
already knows the two legs are asymmetric should not be forced to quote
them symmetrically.

The cost is bounded and should be stated up front: median 26.5 cross plans
per item against 6 for the diagonal union, p90 56, max 64. Screen `net > 0`
BEFORE building any estimator — it is three integer operations and a tax
lookup — and the median drops to **14 priced plans**, against 5 today.
`FillCurve` depends only on the buy level, so memoize it across the sell
axis; `RoundTrip` and `SellFillCurve` need both and cannot be.

## Why the mechanism works: it is a volume-vs-margin trade

The score has to move for a reason, and the reason is not what it looks
like from the outside.

`P(touch)` contributes almost nothing to the price decision on the items
this change is aimed at. Measured over the last 24h at each alpha
(log, probe 1), Law rune, Nature rune, Fire rune, Water rune and Ancient
essence all report `p = 1.00` at the MOST PASSIVE level and `p = 1.00` at
the most aggressive one. `flip explain` agrees from the other side: those
items read `p_hat 100%, LCB 94%, n_eff 14.9`, and `n_eff` is **14.9 on
every item at every price**, so the 6-point LCB gap is window geometry, not
headroom a better price could buy. A reader who sees "94%" and assumes room
to move will be wrong.

What DOES move is the volume the level reaches. Mean touched volume per
1.5h window, relative to the passive level:

| item | spread | a=0 | 0.15 | 0.30 | 0.45 |
| --- | --- | --- | --- | --- | --- |
| Fire rune | 0 | 1.00x | 1.00x | 1.00x | 1.00x |
| Ancient essence | 1 | 1.00x | 1.00x | 1.00x | 1.00x |
| Nature rune | 3 | 1.00x | 1.00x | 1.18x | 1.18x |
| Law rune | 3 | 1.00x | 1.00x | 1.33x | 1.33x |
| Yew logs | 5 | 1.00x | 1.15x | 1.39x | 1.39x |
| Steel cannonball | 6 | 1.00x | 1.16x | 1.38x | 1.52x |
| Blood rune | 8 | 1.00x | 1.29x | 1.61x | 2.31x |
| Dragonfire shield | 74,845 | 1.00x | 1.87x | 2.63x | 3.21x |

So the price decision across the widened grid is a **volume-against-margin
trade, carried entirely by the fill ladders** — how many units are acquired
and how long the order holds the slot. That is the mechanism the design
rests on. It is also the mechanism `SizeQty` already searches over, which
is why price and size have to be chosen together and not in sequence: the
`ec08908` result (below) is the proof that moving the fill side relocates
the argmax in price.

Note the ordering of that table. The gradient is worth most where the
spread is wide and exactly nothing where the spread is a single gp. The
design degenerates gracefully rather than manufacturing a decision where
none exists, and that is a point in its favour.

## The risk that may kill it

**The volume gradient is produced by the same binary-predicate-on-a-centroid
that sank the rejected capture ramp.**

`startGrid.touches` is `avg_low <= level` (`internal/estimators/fill.go:158`).
A bucket either counts in full or not at all. So moving the level up one gp
does not admit "a bit more depth" — it flips whole five-minute buckets from
zero to their entire volume. Law rune's 1.00x -> 1.33x is **a single integer
step**. That is a step function on a volume-weighted mean, not a measured
depth response.

`plans/2026_08_25-stale-buy-price.md` already names why this is dangerous, from the
opposite direction: `avg_low_price` is an average, so "a bucket that
averages 341 can hold real trades at 335". Run that backwards. A bucket
whose centroid sits at 124.6 counts fully at a level of 125 and not at all
at 124, but the trades inside it were spread across both — and there is no
guarantee that the incremental volume the model just credited to bid 125 was
ever reachable at 125, nor that the volume it denied bid 124 was truly out
of reach. The predicate is a proxy for accessibility and it is quantized at
the wrong resolution.

**Can this data distinguish a real depth response from a centroid artifact?
No.** The 5m aggregate has no intra-bucket distribution — one price and one
volume per side, and the price is a mean. Nothing in `market.db` can
separate "the market traded 33% more volume at or below 125 than at or
below 124" from "one more bucket's centroid happened to land under 125".
Saying otherwise would repeat the error the `queue-priority-ramp` branch
was rejected for.

Two things make this a risk worth taking rather than a repeat of that
branch, and they should be checked rather than assumed:

1. **The claim being made is weaker.** The ramp asserted a per-bucket
   capture function of price and had to discriminate BETWEEN offers to earn
   its keep; it scored Spearman +0.185 (buy) and −0.135 (sell) at n~100 and
   failed. This design asserts only that a monotone level-vs-volume ordering
   exists, and uses the objective already in the tool to trade it against
   margin. A weaker claim can survive a coarser instrument.
2. **The predicate is unchanged.** `startGrid` is not touched. The touch
   probability keeps its present calibration; only the set of levels offered
   to the search grows. If the result is bad, the rollback is deleting
   `SpreadAlphas`.

The honest reading of the ramp's failure is nonetheless the pessimistic
one, and this document should not be read as having answered it: the
mechanism this design monetizes and the mechanism that branch failed to
monetize are the same measurement.

## The decisive negative result to watch for

Pre-registered, so it cannot be re-litigated afterwards.

**If the share of chosen plans that come from the new spread-derived levels
is ~0, the grid widened and the objective did not use it, and that is the
answer.** Not "the effect is small". The answer. Report that share first,
before any gp/slot-hr number, because a gp/slot-hr difference with a zero
provenance share is noise from somewhere else.

The second reading, in order: the shortlist's `q`-equivalent distribution
and whether the chosen buy levels moved at all. The third: gp/slot-hr on
three disjoint panel windows with absolute differences beside percentages,
the way the last two experiments were validated.

## `flip backtest --source db` IS a valid instrument here

`.claude/skills/ab-compare/SKILL.md` (commit `4149e14`) carves fill/capture
model changes out of the "`--source db` is valid" rule. That carve-out does
not apply to this change, and the distinction is worth stating precisely
because it is easy to get backwards.

The carve-out exists because the replay grades fills with
`estimators.ReplayFillRate` (0.10), a flat scalar that a change to the
model's capture rate does not touch. Raise the model's capture and it
orders bigger while the grader still fills 10% of touched flow, so the
grade falls BY CONSTRUCTION. The ruler and the thing being measured are
coupled through the order size.

Nothing here changes a capture rate. `BuyQueueShare`, `SellQueueShare`,
`ReplayFillRate` and `startGrid.touches` are all untouched. What changes is
which PRICES the search may consider — and the replay grades a price
honestly, because `ReplayFillRate` applies to the flow that traded at
whatever level the strategy chose. A strategy that picks a better level
gets more touched flow to take 10% of, and a strategy that picks a worse
one gets less. The grader is exogenous to the decision under test, which is
exactly the property `calibrate-fill` was built to restore for the case
where it is not.

Use `--source api` and a prefilter admit-set diff as well, for the reason
in the next section.

Do NOT "fix" anything by coupling `ReplayFillRate` to the model's capture.
`internal/estimators` split those two deliberately.

## The prefilter goes stale, and this change cannot see it

`PrefilterBidQuantile = 0.30` is documented at
`internal/evaluate/constants.go:137` as "the midpoint of `QGrid`, the same
buy-side quantile grid the quoter's own q sweep centers on". After this
change that sentence is false: the quoter's sweep no longer centers on
anything expressible as a bid quantile.

The consequence is a blind spot with a direction. A widened grid may find a
profitable plan on an item the prefilter already rejected at a level the
quoter would no longer choose — and the item never reaches `Evaluate`, so
the shortlist diff cannot show it and the panel cannot count it. Every
number this change produces is therefore measured on the OLD admit set, and
is a lower bound on the effect.

Name it, measure the admit set before and after so the bound is known, and
do not design the fix here. A spread-anchored prefilter gate is a change to
the candidate population, which is a `cliSemantics` bump and its own
document.

## `Quote.Q` stops being the grid coordinate

`Q` is journaled (`suggestions.q`, `NOT NULL`), printed by `flip run` and
`flip explain`, and in the `--json` shape of both. Once a plan is an integer
pair drawn from a union, `Q` is not the coordinate that identifies it —
there is no `q` for `(125, 128)`.

Do not overload it. Add explicit plan provenance — which generator produced
the chosen plan, and its parameter — and leave `Q` meaning exactly what it
means today for plans that came from `QGrid`, with a defined value for
plans that did not. Overloading a journaled column is how a calibration
stratum silently blends two populations, which is the failure
`cliSemantics` exists to prevent.

While the prototype is behind a default-off flag, no `cliSemantics` bump is
needed: no journaled row changes meaning, because no shipped run takes the
new path. Turning it on by default is a separate change and it DOES need
one — both the columns and the candidate population move. It is 12 in the
working tree.

## What not to do

Do not add alphas above 0.45 to "reach further". The margin, not the alpha
count, is what binds: 90% of the `a = 0.45` plans already die at
`net <= 0`. More alphas buy more dead plans.

Do not assume the alpha cap guarantees `buy < sell`. In real arithmetic it
does; after rounding to integers it does not. `buy_k - sell_k` is a rounding
of `-(1 - 2a) * spread`, which is under one gp whenever
`spread < 1/(1-2a)` — spread < 10 at `a = 0.45`, which is most liquid
items. Those plans collapse to `buy == sell` and are dropped by `quoteAt`'s
existing `net <= 0` guard. No new rule is needed; do not write one, and do
not report the alpha count as though it were the plan count.

Do not touch `startGrid`, `touches`, `QueueShare` or `ReplayFillRate`. The
whole argument for `--source db` being a valid ruler here rests on those
being untouched, and the whole argument for this being a weaker claim than
the rejected ramp rests on the predicate being unchanged.

Do not delete `QGrid`. The union is what makes the result attributable: any
difference is caused by a plan that did not exist before, never by a plan
that moved.

Do not fix the prefilter in the same change.

## Constraints

Do not add a key to `internal/config`. `SpreadAlphas` is a named constant
in `internal/evaluate`, beside `QGrid`.

Keep every computation auditable through `flip explain`. It must be able to
show which plan won, which generator produced it, and what the runners-up
scored — the "41 candidate sizes" line is the precedent.

`internal/evaluate/constants_test.go` reads `QGrid` from a frozen fixture;
`SpreadAlphas` joins it there. Fixtures are contracts — regenerate
deliberately, as a visible diff.

Update `e2e/` in the same change if any output shape moves.

Add an entry to `tuning/CHANGELOG.md`: trigger, change, evidence, before
and after numbers.

## Open questions

**Should `bidRef`/`askRef` be `q=0.50`?** They are the anchor for every new
level, and `q=0.50` is the tightest and least fillable point on the existing
grid — 36% of `q=0.50` plans are already `net <= 0`. A more passive anchor
(`q=0.25`) would put the alphas over a wider real range. Decide with data,
not by argument.

**Is the spread the right scale, or is the side's own dispersion?** The
alphas scale by `askRef - bidRef`. On an item whose two sides are far apart
because they are noisy rather than because there is edge, that is the wrong
ruler. The rejected ramp's own postmortem asked the matching question about
its depth DENOMINATOR and never answered it. Answer it once, here, for both.

**Does the cross product need pruning?** Median 14 priced plans after the
`net > 0` screen is affordable; p90 36 and max 61 may not be, per item, per
tick, across the whole candidate set. Measure the wall-clock cost of a live
scheduler tick before deciding whether a cap is needed, and cap by dropping
the least aggressive plans rather than by sampling.
