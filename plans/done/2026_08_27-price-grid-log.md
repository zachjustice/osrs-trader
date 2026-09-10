# The price grid — evidence log

Evidence record for `plans/done/2026_08_27-price-grid.md`. Measurements, the scripts that
produced them, the claims that did NOT replicate, and the two earlier
findings this work supersedes.

Everything below is measured on `data/market.db` over the 24 hours ending
`now = 1787853900` (2026-08-27T18:05:00Z), the newest bucket in the
database at the time, unless a line says otherwise. `flip explain` and
`flip run` output is from `bin/flip` at `main` (`ad30caa`+, semantics 12)
against the live wiki API on the same afternoon, so its levels are close to
but not identical with the DB-derived ones.

---

## Phase 0 — measure, change nothing (2026-08-27)

### Method

Nothing in this phase runs Go. The three quantities under test —
`series.Clean`'s Hampel filter, `evaluate.cleanLevel`, and
`estimators.VWQuantile` — were ported to Python and read `market.db`
directly, so the measurement can be re-run over any window without building
a binary or touching the live API. The ports are line-for-line:

- Hampel: window 12, k 3.0, MAD scale 1.4826, run over the OBSERVED values
  of a side in order, `mad == 0 -> keep iff value == median`
  (`internal/series/series.go:515`).
- `cleanLevel`: `VWQuantile(prices, vol * 0.5^(age_h / LevelHalfLifeH), q)`
  over buckets that survive Hampel AND have `vol >= 1` — the `observed()`
  filter at `internal/evaluate/helpers.go:17`. `LevelHalfLifeH = 1.0`.
- `VWQuantile`: stable argsort, smallest price whose cumulative weight
  fraction reaches q (`internal/estimators/estimators.go:248`).
- Integer levels: `int()` TRUNCATION, matching `quoteAt`.
- Tax: `min(int(p*0.02), 5e6)`, zero below 50 (`internal/taxes/taxes.go`).
  Exempt item ids are not modelled; there are few and none are in the
  shortlist rows quoted here.

```python
# gridspan.py  (abridged; full text below reproduces every table in this file)
DB, LOOKBACK_H, HAMPEL_WINDOW, HAMPEL_K, MAD_SCALE = "data/market.db", 24.0, 12, 3.0, 1.4826
LEVEL_HALF_LIFE_H, QGRID = 1.0, [0.10, 0.20, 0.30, 0.40, 0.50]

def hampel_mask(seq):                      # seq = observed values, in order
    n, half, keep = len(seq), max(HAMPEL_WINDOW // 2, 1), [True]*len(seq)
    for j in range(n):
        win = seq[max(0, j-half): min(n, j+half+1)]
        med = median(win); mad = median([abs(v-med) for v in win])
        keep[j] = (seq[j] == med) if mad == 0 else abs(seq[j]-med) <= HAMPEL_K*MAD_SCALE*mad
    return keep

def vw_quantile(prices, weights, q):
    idx = sorted(range(len(prices)), key=lambda i: prices[i])   # stable
    sw, run = sum(weights), 0.0
    for i in idx:
        run += weights[i]
        if run/sw >= q: return prices[i]
    return prices[idx[-1]]

def clean_level(obs, now, q):              # obs = [(ts, price, vol)], Hampel-kept, vol>=1
    w = [v * 0.5 ** (max(0.0, (now-ts)/3600.0) / LEVEL_HALF_LIFE_H) for ts, p, v in obs]
    return vw_quantile([p for _, p, _ in obs], w, q)

# per item, over the last 24h:
#   bid_raw = [(ts, avg_low_price, low_price_volume)  where avg_low_price  is not null]
#   ask_raw = [(ts, avg_high_price, high_price_volume) where avg_high_price is not null]
#   bid     = hampel-kept bid_raw with vol >= 1        (likewise ask)
#   buys    = [int(clean_level(bid, now, q))   for q in QGRID]
#   sells   = [int(clean_level(ask, now, 1-q)) for q in QGRID]
#   bidRef, askRef = clean_level(bid, now, 0.50), clean_level(ask, now, 0.50)
#   span    = max(buys) - min(buys);  spread = askRef - bidRef
```

The base query is one statement:

```sql
SELECT item_id, ts, avg_high_price, avg_low_price, high_price_volume, low_price_volume
FROM five_minute
WHERE ts >= (SELECT max(ts) FROM five_minute) - 24*3600
ORDER BY item_id, ts;
```

**"Real activity" is not a defined term and the answer depends on it**, so
four populations are reported rather than one. `nbid`/`nask` are the counts
of Hampel-kept, `vol >= 1` buckets on each side, out of 288 possible.

| panel | definition | n |
| --- | --- | --- |
| A | `nbid,nask >= 144` (50% coverage) AND >=5,000 units traded in 24h | 309 |
| B | `nbid, nask >= 144` (50% coverage both sides) | 416 |
| C | any trade on both sides in 24h | 3,672 |
| D | `nbid, nask >= 29` — the tool's own `MinCoverage = 0.10` | 1,685 |

### Result

Panel B (the one quoted in the design document):

| price band | n | median span | median spread | span/spread | span == 0 |
| --- | --- | --- | --- | --- | --- |
| <100gp | 70 | 1.0 | 1.0 | 0.13 | 32/70 |
| 100–1k | 114 | 2.5 | 8.0 | 0.24 | 33/114 |
| 1k–100k | 157 | 23.0 | 112.0 | 0.22 | 25/157 |
| >=100k | 75 | 15,392.0 | 74,845.0 | 0.16 | 1/75 |
| ALL | 416 | — | — | **0.18** | **91 (22%)** |

Panel D, the tool's own coverage gate:

| price band | n | median span | median spread | span/spread | span == 0 |
| --- | --- | --- | --- | --- | --- |
| <100gp | 314 | 0.0 | 1.0 | 0.00 | 198/314 |
| 100–1k | 408 | 1.0 | 13.0 | 0.03 | 189/408 |
| 1k–100k | 625 | 15.0 | 136.0 | 0.07 | 207/625 |
| >=100k | 338 | 8,505.5 | 67,506.5 | 0.12 | 33/338 |
| ALL | 1,685 | — | — | **0.07** | **627 (37%)** |

Panel C, every item with a trade on both sides: median ratio **0.00**,
**2,306 of 3,672 (63%)** with a span of exactly zero, and 756 items whose
`askRef - bidRef` is zero or negative (they get no spread levels at all
under the design).

Panel A is Panel B minus the illiquid high-value tail; it reads 0.22
overall with 82/309 (27%) at zero span, and its `>=100k` band collapses to
n=3, which is why it is not the panel quoted.

### Three claims that did NOT replicate

The measurement this work was commissioned from reported, over "396 items
with real activity", a median span/spread of 0.31 and 133 items (34%) at
zero span, with these bands:

    <100gp   n=118  span 0.0    spread 2.0     ratio 0.00   63/118 zero
    100-1k   n=150  span 3.0    spread 12.0    ratio 0.33   45/150 zero
    1k-100k  n=122  span 23.0   spread 47.0    ratio 0.56   22/122 zero
    >=100k   n=6    span 373.0  spread 6659.0  ratio 0.08    3/6   zero

**1. The population could not be reconstructed.** No coverage threshold, no
volume threshold, and no combination of the two reproduces those band
counts. The blocker is the `>=100k` band: it is n=6 there, and it is n=71
to n=338 in every panel I can build. A volume floor high enough to leave 6
items at `>=100k` (>=5,000 units/24h) leaves 338/359/456 in the other three
bands, not 118/150/122. Whatever selected that panel is not coverage and is
not volume.

**2. The headline ratio is too HIGH, not too low.** At a comparable
zero-span share (Panel D, 37% vs the reported 34%) the median span/spread
is **0.07**, not 0.31. The grid explores less of the spread than the
briefing claimed, not more. That is a correction in the direction that
flatters the change, so it deserves the extra scrutiny: it is driven by the
`<100gp` and `100–1k` bands, where median span is 0–1 gp against a 1–13 gp
spread, and the ratio is a small integer over a small integer. The Panel B
number (0.18) is the conservative one and is what the design quotes.

**3. "Worst at both ends" is wrong.** The `>=100k` band is not the worst
band; it is the best one. It has the largest absolute span in every panel
(8,505 gp at Panel D, 15,392 at Panel B) and only 1 of 75 items at zero
span in Panel B, against 32 of 70 in the `<100gp` band. At Panel D its
ratio (0.12) is the HIGHEST of the four. The correct statement is that the
defect is worst at the cheap end and mildest at the expensive end, which is
the opposite of a U shape. It is also the more useful shape for this repo:
the cheap end is what the operator trades.

What DOES replicate, in every panel and by a wide margin, is the finding
itself: the five-point search explores a small minority of the spread, and
for a fifth to two thirds of items it explores nothing at all.

---

## Law rune, worked end to end

The item the design is named around. From `market.db`, 24h to
`now = 1787853900`:

    bid side: 215 Hampel-kept buckets with volume;  ask side: 233
    buys  (q = 0.10 .. 0.50)  = [124, 124, 124, 124, 124]
    sells (1-q = 0.90 .. 0.50) = [128, 128, 127, 127, 127]
    bidRef (q=0.50) = 124   askRef (q=0.50) = 127   spread = 3
    grid span = 0 gp        distinct integer buy levels = 1

Five plans; two distinct pairs, `(124,128)` and `(124,127)`; one buy price.
The grid cannot express bid 125.

`bin/flip explain "Law rune" -c config.yaml` on live data the same
afternoon agrees:

    positive_net: PASS — q=0.10 buy=124 sell=128 net=2
    Chosen q=0.10: buy 124 → sell 128, net/unit 2, qty 12937
    P(buy):      p_hat 100%  LCB 94%  n_eff 14.9
    E[profit] (LCB): 15.8k ... gp/slot-hr 17.8k

Now the spread grid, `SpreadAlphas = {0, 0.15, 0.30, 0.45}`:

| a | `round(124 + 3a)` | `round(127 - 3a)` | new? | net after tax |
| --- | --- | --- | --- | --- |
| 0.00 | 124 | 127 | no (= the q=0.30 plan) | +1 |
| 0.15 | 124 | 127 | no | +1 |
| 0.30 | 125 | 126 | **yes** | **−1** |
| 0.45 | 125 | 126 | dup of a=0.30 | −1 |

**The design reaches bid 125 and cannot trade it.** One new plan, and
`quoteAt`'s `net <= 0 -> nil` guard discards it, because the diagonal
pairing spent the same gp of spread on the ask at the same time. Law rune
gains nothing.

Allow the buy axis and the sell axis to move independently and `(125, 128)`
exists: `128 - 2 - 125 = +1`. Tradable. That single arithmetic line is why
`plans/done/2026_08_27-price-grid.md` argues for the cross product rather than the diagonal
union; it is not a preference, it is the difference between the flagship
example working and not working.

---

## Probe 1 — P(touch) across the widened grid

**Question.** Does moving up the grid buy touch probability, and is there
headroom in that term at all?

**Method.** Same predicate as `startGrid.touches`
(`internal/estimators/fill.go:158`): a RAW 5m bucket touches a bid level `L`
iff `avg_low <= L`; `NaN` never touches. Over the last 24h, take every start
index with a full 18-bucket (1.5h, the operator's `horizon_hours`) forward
window — 270-odd overlapping windows — and report the fraction containing at
least one touching bucket, at each `round(bidRef + a * spread)`.

This is an unweighted window fraction. `TouchStats` recency-weights its
starts and reports a Wilson LCB over `n_eff`; the point estimate is the
comparable quantity and `p_hat` from `flip explain` is quoted beside it as
the cross-check.

```python
levels = [int(round(bidRef + a*spread)) for a in (0.0, 0.15, 0.30, 0.45)]
for L in levels:
    hits = sum(1 for s in range(0, n-18+1)
                 if any(not isnan(low[j]) and low[j] <= L for j in range(s, s+18)))
    p = hits / (n-18+1)
```

**Result.**

| item | spread | levels | a=0 | 0.15 | 0.30 | 0.45 |
| --- | --- | --- | --- | --- | --- | --- |
| Law rune | 3 | 124/124/125/125 | 1.00 | 1.00 | 1.00 | 1.00 |
| Nature rune | 3 | 140/140/141/141 | 1.00 | 1.00 | 1.00 | 1.00 |
| Fire rune | 0 | 5/5/5/5 | 1.00 | 1.00 | 1.00 | 1.00 |
| Water rune | 0 | 5/5/5/5 | 1.00 | 1.00 | 1.00 | 1.00 |
| Ancient essence | 1 | 18/18/18/18 | 1.00 | 1.00 | 1.00 | 1.00 |
| Yew logs | 5 | 110/111/112/112 | 0.97 | 0.98 | 1.00 | 1.00 |
| Steel cannonball | 6 | 255/256/257/258 | 0.89 | 0.97 | 1.00 | 1.00 |
| Blood rune | 8 | 347/348/349/351 | **0.72** | 0.82 | 0.90 | 1.00 |
| Dragonfire shield | 74,845 | 3.198M/3.210M/3.221M/3.232M | **0.58** | 0.99 | 1.00 | 1.00 |

**Reading, and a correction to how this was framed to me.** I was told
`P(touch)` is "a DEAD TERM across the entire price axis for liquid items"
and asked to write it as the central claim. That is right for the five
tight-spread items at the top of the table and **wrong for the rest**. Blood
rune runs 0.72 -> 1.00 and Dragonfire shield 0.58 -> 1.00 across the grid;
those are 1.4x and 1.7x factors in a term that multiplies the score
directly. The version of the numbers I was given (Blood rune 0.90 at
`a=0`, Dragonfire shield 0.99) does not replicate on this window.

The structure the table actually has is sharper than either framing:
**`P(touch)` is dead exactly where the spread is too narrow to search, and
alive exactly where the spread is wide enough for the search to matter.**
Spread <= 3 gp: flat at 1.00, nothing to gain, nothing to lose. Spread >= 5
gp: monotone and material.

That reinstates the original saturation concern in a sharper form and the
design document treats it as live: on wide-spread items an aggressive level
gains BOTH touch probability AND touched volume (Dragonfire shield: 1.7x
and 3.2x), the two compound multiplicatively in the score, and both come
out of the same binary-predicate-on-a-centroid. The model will reward the
aggressive level roughly 5x on those items, and this data cannot say how
much of that is real.

**The `LCB 94%` is not headroom.** `flip explain` reports `n_eff = 14.9` on
Law rune, Nature rune, Fire rune, Steel cannonball, Yew logs, Blood rune
AND Dragonfire shield — every item, at whatever price the search chose. A
Wilson LCB at `p_hat = 1.0` over ~15 effective observations is ~0.94, so
0.94 is a ceiling set by the geometry of a 24h lookback under a 1.5h window,
not a number a better price can move. A reader who sees 94% and infers six
points of available upside is reading an artifact of the effective sample
size.

Cross-check from `flip explain`, live data, same afternoon:

| item | chosen | p_hat | LCB | n_eff |
| --- | --- | --- | --- | --- |
| Law rune | q=0.10 buy 124 | 100% | 94% | 14.9 |
| Nature rune | q=0.20 buy 140 | 100% | 94% | 14.9 |
| Steel cannonball | q=0.30 buy 254 | 100% | 94% | 14.9 |
| Fire rune | q=0.10 buy 5 | 100% | 94% | 14.9 |
| Yew logs | q=0.10 buy 109 | 98% | 91% | 14.9 |
| Blood rune | q=0.10 buy 346 | **85%** | 74% | 14.9 |
| Dragonfire shield | q=0.10 buy 3,192,060 | **42%** | 30% | 14.9 |

Dragonfire shield is rejected at `expected_fill` (`expect 0.00 of 0 units`),
so it never reaches the shortlist; it is in this log because it is the
clearest wide-spread case in the data, not because it is a candidate.

---

## Probe 2 — the gradient that does exist

**Question.** If not touch probability, what does a more aggressive level
buy?

**Method.** Same windows and the same predicate; instead of counting
windows that touch, sum the `low_price_volume` of the touching buckets and
average over windows. Reported relative to the passive level.

**Result.**

| item | spread | a=0 | 0.15 | 0.30 | 0.45 |
| --- | --- | --- | --- | --- | --- |
| Fire rune | 0 | 1.00x | 1.00x | 1.00x | 1.00x |
| Water rune | 0 | 1.00x | 1.00x | 1.00x | 1.00x |
| Ancient essence | 1 | 1.00x | 1.00x | 1.00x | 1.00x |
| Nature rune | 3 | 1.00x | 1.00x | 1.18x | 1.18x |
| Law rune | 3 | 1.00x | 1.00x | 1.33x | 1.33x |
| Yew logs | 5 | 1.00x | 1.15x | 1.39x | 1.39x |
| Steel cannonball | 6 | 1.00x | 1.16x | 1.38x | 1.52x |
| Blood rune | 8 | 1.00x | 1.29x | 1.61x | 2.31x |
| Dragonfire shield | 74,845 | 1.00x | 1.87x | 2.63x | 3.21x |

Monotone in the alpha and monotone in the spread. Blood rune and Dragonfire
shield read higher here than in the version of this probe I was given
(2.31x vs 1.58x, 3.21x vs 1.86x); the shape is identical and the direction
of the difference is the same as in probe 1, so both probes are reading a
slightly wider spread on this window than the briefing's did.

**The caveat that matters more than the numbers.** Every step in these
columns is a whole number of 5-minute buckets flipping from contributing
zero to contributing their entire volume, because `avg_low <= L` is binary
and `avg_low` is a volume-weighted mean. Law rune's 1.00x -> 1.33x is ONE
integer step of the level. There is no partial credit anywhere in this
measurement, and there is no intra-bucket price distribution in `market.db`
to supply one.

So this table is consistent with a real depth response and equally
consistent with an accounting artifact of where each bucket's centroid
happens to fall, and **nothing available here separates them**.
`plans/2026_08_25-stale-buy-price.md` makes the same point from the other side: an
`avg_low` of 341 can contain real trades at 335, which means the predicate
both over- and under-credits and does so at a resolution finer than the
data. The `queue-priority-ramp` branch was rejected for building a
mechanism on exactly this measurement.

---

## The measurement that most nearly kills the design

Both grids pair a buy with a sell diagonally. The consequence is
arithmetic, and it was found before any prototype ran.

`quoteAt` returns `nil` when `sell - tax(sell) - buy <= 0`. Applying that
guard to Panel B (n=416), with the QGrid plans as the baseline:

| generator | plans | dropped by `net <= 0` |
| --- | --- | --- |
| QGrid, q=0.10 | 416 | 63 (15%) |
| QGrid, q=0.20 | 416 | 71 (17%) |
| QGrid, q=0.30 | 416 | 90 (22%) |
| QGrid, q=0.40 | 416 | 113 (27%) |
| QGrid, q=0.50 | 416 | 149 (36%) |
| **QGrid, all** | **2,080** | **486 (23%)** |
| spread, a=0.00 | 368 | 101 (27%) |
| spread, a=0.15 | 368 | 184 (50%) |
| spread, a=0.30 | 368 | 269 (73%) |
| spread, a=0.45 | 368 | 332 (**90%**) |
| **spread, all** | **1,472** | **886 (60%)** |

(368 = the Panel B items with `spread > 0`; 48 have `spread <= 0` and
generate no spread plans at all.)

**Median new TRADABLE plans per item: 0.** Only 151 of 368 items (41%) gain
even one plan that is both new and clears `net > 0`.

On the live shortlist of 2026-08-27 (`bin/flip run -c config.yaml --json`,
20 rows), the diagonal union gains a tradable plan on **4 of 20** items:
Demon tear (1), Amethyst dart (2), Amethyst arrow (1), Large dragon keel
parts (2). The other sixteen — including Law rune, Nature rune, Steel
cannonball and every 5gp rune — gain zero.

That is very nearly the pre-registered negative result, reached from
arithmetic rather than from a backtest.

### The cross product recovers it

Same panel, same guard, but enumerating every distinct union buy level
against every distinct union sell level instead of pairing them by index:

| enumeration | items gaining >=1 tradable new plan | median new | mean new |
| --- | --- | --- | --- |
| diagonal union | 151 / 416 (36%) | 0 | 0.6 |
| **cross product** | **321 / 416 (77%)** | **12** | **13.6** |

Live shortlist: **14 of 20** items gain, against 4. Law rune gains exactly
one — `(125, 128)`, net +1 — which is the plan the whole document is about.

Cost, Panel B:

| quantity | median | mean | p90 | max |
| --- | --- | --- | --- | --- |
| distinct union buy levels | 5.0 | 5.2 | 8 | 8 |
| distinct union sell levels | 5.0 | 5.0 | 8 | 8 |
| diagonal-union plans | 6.0 | 5.9 | 8 | 8 |
| cross plans | 26.5 | 29.1 | 56 | 64 |
| **cross plans surviving `net > 0`** | **14.0** | **16.3** | **36** | **61** |

The `net > 0` screen is integer arithmetic and a tax lookup, so it can run
before any estimator is built. The median item therefore prices 14 plans
against 5 today, not 26.

### How much wider the axis gets, before the guard

Panel B, QGrid alone against the diagonal union:

| band | n | median spread | span (old -> new) | distinct buy levels (old -> new) | gains nothing |
| --- | --- | --- | --- | --- | --- |
| <100gp | 70 | 1.0 | 1.0 -> 1.0 | 2 -> 2 | 41/70 |
| 100–1k | 114 | 8.0 | 2.5 -> 8.0 | 2 -> 5 | 13/114 |
| 1k–100k | 157 | 112.0 | 23.0 -> 118.0 | 3 -> 6 | 23/157 |
| >=100k | 75 | 74,845.0 | 15,392 -> 53,607 | 5 -> 8 | 0/75 |
| ALL | 416 | 30.5 | **7.0 -> 36.0** | **3 -> 5** | **77/416 (19%)** |

The dedup claim holds: 19% of items gain no level, concentrated entirely in
the `<100gp` band (41 of 70 there, 36 elsewhere out of 346). The design's
"a thin item gains and costs nothing" is measured, not assumed.

---

## Two superseded findings

Recorded so a future reader does not re-derive them and reach the same
wrong conclusion — that the price search is inert and not worth touching.

### "q=0.10 wins on 187/187 items"

**Superseded.** That measurement was on raw after-tax `net_unit`, not on
`Score()`. It is a tautology, and it can be proved rather than measured:

    net(q) = sell(1-q) - tax(sell(1-q)) - buy(q)

`buy(q)` is non-decreasing in `q` (a higher quantile of the bid side) and
`sell(1-q)` is non-increasing in `q` (a lower quantile of the ask side).
`tax` is non-decreasing in its argument, and by inspection
`p - int(0.02p)` is non-decreasing in `p`. So `net(q)` is non-increasing in
`q` for every item, and an argmax over `net_unit` alone ALWAYS returns the
first grid point.

Confirmed empirically anyway, Panel B: `net_unit` is non-increasing across
`QGrid` on **416 of 416** items, and `q=0.10` strictly beats `q=0.50` on
367 of them.

The objective is not monotone. `Score()` is `EProfit() / SlotHours()`, and
both terms depend on the level through two fill models. On the live
shortlist of 2026-08-27, the chosen `q` is:

    q=0.10: 11 items    q=0.20: 2    q=0.30: 3    q=0.40: 2    q=0.50: 2

Nine of twenty rows do NOT choose the most passive price. The search is not
degenerate; it is confined.

I could not find the "187/187" figure anywhere in `plans/`, `tuning/` or
`.claude/`, so it is recorded here as reported to me rather than as
verified provenance.

### "The price search does not respond to fill-side changes"

**Superseded, and by the repo's own record.** Two data points, one on each
side:

- **`27465ea` (`queue-priority-ramp`, branch only, do not merge).** A
  per-bucket priority-depth capture ramp, built specifically to make quote
  aggressiveness pay off through fill rather than only through touch. Its
  own commit message: "median chosen q is 0.15 before and after, one item
  of 18 changed price level". It was rejected on other grounds too —
  overshooting realized capture by 30% (buy) to 50% (sell), Spearman
  +0.185 / −0.135 at n~100, and running Law rune to its full 18,000 limit
  at 23% completion.
- **`ec08908` (shipped, semantics 11 -> 12).** Splitting `QueueShare` per
  leg — sell 0.15 -> 0.22, buy left at 0.15 — moved the chosen PRICE on
  **10 of 14** common shortlist items, median q 0.15 -> 0.20, in mixed
  directions. Its own commit message calls this "the most interesting thing
  here" and gives the reason: size and price are chosen by one objective,
  so a deeper sell ladder relocates the argmax in price as well as in size.

There is a third, older instance in `tuning/CHANGELOG.md`: when the buy leg
of `slot_hours` became per-item, the entry records that "pricing time per
item makes a tighter, faster spread beat a wider, slower one (fixture
trace: Nature rune 145/151 -> 146/149)".

So the price search responds to fill-side changes reliably. What it does
not have is room to move in: three distinct integer buy levels on the
median item, one on half the live shortlist. A mechanism designed to move
price selection (the ramp) moved 1 item of 18; a single constant on one leg
moved 10 of 14. The difference is not that one mechanism was better — it is
that both were pushing against a grid with almost no interior.

---

## Reproducing everything in this file

Four scripts, all in Python, all read-only against `data/market.db` and
`data/journal.db`:

1. `gridspan.py` — the Hampel/`cleanLevel`/`VWQuantile` port and the
   per-item span/spread record. Abridged above; the loop is
   `for each item -> hampel both sides -> clean_level at the five q and at
   0.50 -> span, spread`. Emits one JSON row per item; every panel table in
   this file is a filter and a median over that file.
2. `probes.py` — probes 1 and 2. Rebuilds the dense 5m grid per item over
   the raw (uncleaned) low side, walks every 18-bucket forward window, and
   reports touch fraction and mean touched volume per level. `bidRef`,
   `askRef` and the levels come from `gridspan.py`'s functions, so the two
   probes and the span table are measured at identical levels.
3. The `net <= 0` and cross-product tables — a filter over `gridspan.py`'s
   JSON plus the tax port; no new data is read.
4. `bin/flip run -c config.yaml --json` and `bin/flip explain "<item>" -c
   config.yaml` for every live-data cross-check.

The only inputs are `now = max(ts)` and the panel definition. Re-running on
a different day will move the item counts; the shape (a small ratio, a
large zero-span share, a monotone volume gradient, and a diagonal pairing
that dies at `net <= 0`) should not move, and if it does that is the
finding.

## What was deliberately not measured

**Whether the widened grid actually changes the chosen plan under
`Score()`.** That requires the prototype. Everything here bounds what is
AVAILABLE to the search — new levels, their touch probability, their
touched volume, and how many survive the after-tax guard. None of it says
the objective will take them. The pre-registered read in
`plans/done/2026_08_27-price-grid.md` is the test, and the provenance share is the first
number to look at.

**The prefilter admit set.** `PrefilterBidQuantile = 0.30` still gates the
candidate population at a bid quantile, so every panel above is measured
over items the CURRENT grid was allowed to see. The effect is a lower
bound. Measuring the admit set before and after is a phase of the
implementation, not of this log.

**Anything on the sell axis in isolation.** The `net <= 0` and cross-product
tables treat the two axes together because the guard does. Whether the sell
levels are individually worth having — the sell side is the thinner one for
67% of candidates (`plans/done/2026_08_26-sell-leg-fill-log.md`) — is a separate question
and a 2x2, not a one-line assertion.

---

# OUTCOME: measured, and NOT shipped (2026-08-27)

The prototype was built, wired behind `--wide-grid` (default OFF), and A/B'd.
**The result is negative and the flag stays off.**

## The decisive negative result did NOT occur

The pre-registered failure mode was "the grid widens but the objective will not
use it". That is not what happened. On a live shortlist, **3 of 20 chosen plans
(15%) came from the new spread-derived levels**, and one item changed price in
exactly the way the cross product was built to allow:

    Demon tear   (buy 267, sell 278) -> (buy 269, sell 278)

The buy leg moved up 2gp while the sell leg stayed put — aggressive on one leg,
passive on the other, which the diagonal pairing could not express at all. The
mechanism works.

## But the model's own score is not evidence, and the replay disagrees

The widened shortlist's summed score rose +7.1%. **That number proves nothing.**
An argmax over a superset of plans can only be greater than or equal to the
argmax over the subset, so a score increase is guaranteed by construction. It
measures the search, not the market.

`flip backtest --source db` is a valid instrument for this change (price
selection, grader exogenous to it — see the design doc's argument), and it says
the opposite, consistently across three windows:

    end-ts        GP/cycle off -> on        delta
    1787799000    84,557 -> 72,528         -14.2%
    1787600000    86,118 -> 74,782         -13.2%
    1787400000    96,910 -> 81,497         -15.9%

At end-ts 1787799000: profitable cycles 90% -> 85%, max drawdown 136,324 ->
157,717 (16% worse).

## Why it loses, and it is the risk this log named in advance

Touch and fill did NOT degrade — predicted buy touch 94% -> 95%, realized
90% -> 91%, mean qty filled flat at 65%. The model is not wrong about whether
the aggressive prices fill. It is wrong about what they are WORTH. It buys
higher, fills about as well, and earns less; the margin given up exceeds the
volume gained.

That is the centroid step-function risk this log argues at length, confirmed:
`avg_low <= L` counts a whole bucket's volume, so moving the level one gp flips
entire buckets from zero to full and manufactures a volume gradient that is an
artifact of where the 5-minute centroid happens to fall, not a measurement of
real accessible depth. The objective optimises against that artifact. Widening
the grid gave it more places to do so.

## What this does and does not settle

Settled: a wider price grid scored under the CURRENT objective loses money. Do
not ship it, and do not retune `SpreadAlphas` — the alphas are not the problem,
the volume term they are optimised against is.

Not settled: whether a wider grid would help under an objective whose volume
term measured real depth rather than centroid crossings. That is the same
data-granularity wall the rejected capture ramp hit
(`queue-priority-ramp` @ 27465ea), reached from the opposite direction. Two
independent changes have now failed on it, which is itself the finding: the 5m
centroid feed may simply not support price-level discrimination at all, and the
next attempt here should be aimed at the measurement, not the search.

The code stays on the branch, default-off, as a working prototype and a
reproducible negative. `--wide-grid` reproduces it in one command.
