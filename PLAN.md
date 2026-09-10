# OSRS Grand Exchange — Flip Research Tool

## Purpose

A CLI script that outputs a **short, ranked shortlist** of items to trade on the Grand Exchange this cycle, with a concrete **buy price, sell price, and quantity** for each. It does research only — no game automation, no input simulation. The operator manually sanity-checks every suggestion and places the offers.

## Operator model (drives every design decision)

- The operator visits the GE roughly every **4 hours**, places offers, then leaves the client running while grinding.
- Offers are **passive limit orders** left unattended for ~2–4 hours. The tool must therefore predict *whether an offer fills*, not just whether a spread exists.
- **Buy limits reset 4 hours** after the first purchase of an item, so one cycle ≈ one full buy limit per item.
- **GE slots (8 members / 3 F2P) are the binding constraint**, not gold. Rank by expected profit *per slot*, not by ROI %.

---

## 1. Data source

OSRS Wiki Real-Time Prices API — `https://prices.runescape.wiki/api/v1/osrs/`

No key required. Send a descriptive `User-Agent` (e.g. `flip-research/1.0 - contact: <discord or email>`). Cache responses to disk; do not hammer the API.

| Endpoint | Use |
|---|---|
| `/mapping` | Item id, name, `limit` (buy limit), `members`, `value`. Fetch once, cache for days. |
| `/latest` | Current instabuy (`high`) / instasell (`low`) + timestamps. Prices are informational; timestamps are used for staleness checks. |
| `/1h` | Cheap full-market snapshot for the coarse prefilter. |
| `/timeseries?id={id}&timestep=5m` | ~30h of 5-minute buckets. Primary series for price-level estimation. |
| `/timeseries?id={id}&timestep=1h` | ~15 days of hourly buckets. Used for regime/trend context. |

**Field semantics — get this right, everything depends on it:**
- `avgHighPrice` = average price of **instant-buys** → the **ask** side. This is what you *sell into*.
- `avgLowPrice` = average price of **instant-sells** → the **bid** side. This is what you *buy into*.
- `highPriceVolume` / `lowPriceVolume` = units traded on each side in that bucket.
- Either price may be `null` when no trades occurred. Nulls are informative (illiquidity), not missing-at-random — do not forward-fill them into the level estimates.

---

## 2. Pipeline

```
/mapping + /1h  →  coarse prefilter (~4500 items → ~150)
                →  per-item /timeseries 5m + 1h  (concurrent, rate-limited)
                →  clean → estimate levels → estimate fill prob → score
                →  risk filters
                →  slot/capital allocation
                →  shortlist (default 8–12 rows)
```

> **Post-rewrite principle — "cleaned for choosing, raw for scoring."**
> Outlier (Hampel) cleaning applies ONLY to estimating levels and dynamics
> (quantiles, OU half-life, drift). Fill *outcomes* — predicted, graded, or
> simulated — are measured on RAW buckets with volume ≥ 1: a trade is a trade.
> The whole flow below is orchestrated by `evaluate()` (one call shared by
> `run`, `explain`, and the backtest), which computes every fact
> unconditionally and then runs a declarative check table, so `flip explain`
> always shows the full audit even for items that fail early.

### 2.1 Coarse prefilter (cheap, on the full market)

The prefilter admits an item only if it is *persistently* worth a close look, not
just worth one right now. It first drops items on structural grounds:
- Tradeable, and `members` matches the operator's account type.
- `limit` (buy limit) is not negative. A missing/null `limit` (~11% of mapping
  items, mostly rare teleport tablets/scrolls) is not treated as untradeable: the
  item gets a small `DEFAULT_BUY_LIMIT` (Change 4, 2026-08-15, default **100**)
  instead of being dropped. `limit` only ever acts as a `min()` cap alongside the
  Change-3 conservative flow (`cycle_profit`, `size_qty`), so a small default
  cannot inflate sizing on a thin book — the flow still does the real capping.
- Not on the manipulation blacklist (§5).

**Persistence gate (multi-hour, 2026-08-15).** For each surviving item, the tool
reads the last `PREFILTER_WINDOW_HOURS` (default **168h**) of hourly history from
`data/market.db` (5m buckets rolled up to per-hour VWAP levels + summed volume via
`MarketStore.hourly_metrics`). It applies the **per-hour** gate — combined volume ≥
`MIN_HOURLY_VOLUME` (default **5**), gross edge flowing per hour `volume × (high −
low − high×tax_rate)` ≥ `MIN_HOURLY_EDGE_GP` (default **25,000 gp**), and net
take-home margin `(high − low − high×tax_rate) / low` ≥ `min_net_margin` (operator
key, default **1%**; the "final % number," not the pre-tax gross spread) — to every
hour, and keeps the item if it cleared that gate in at least `PREFILTER_PASS_FRACTION`
(default **0.5**) of the hours it has data for. Judging the median/pass-fraction of
many hours instead of one snapshot means a single quiet hour can't hide a
consistently-good item, and a single lucky hour can't admit a usually-bad one
(retro evidence: recommended items historically passed a one-hour prefilter in a
median of only 50% of hours).

The per-unit margin floor is a **drift buffer, not a throughput tax** (Change 5,
2026-08-15): `MIN_HOURLY_EDGE_GP` already floors gp/hr throughput, so `min_net_margin`
only needs to block margins too thin to survive normal price noise before the sell
window closes. Lowered from 2% to 1% — 7d market.db evidence shows the sub-1% items
that also clear `MIN_HOURLY_EDGE_GP` are dominated by near-zero-gp/unit spreads
(noise), while liquid, high-velocity items with a real edge sit at 1-2% (e.g. Helm
of neitiznot, 1.6% margin × 324 sells/hr).

**Thin-history fallback.** An item with fewer than `PREFILTER_MIN_HISTORY_HOURS`
(default **24h**) of data in the window — and every item when no market store is
supplied (`flip explain`, tests, a cold DB) — is judged by the original
single-snapshot `/1h` gate (the same volume/edge-flow/margin thresholds on the live
`/1h` bucket). Short history never drops an item on its own.

If more than `MAX_PREFILTER_ITEMS` (default **200**) survive, keep the most
edge-rich by representative (median) hourly edge-flow. This is a *loose* filter; it
only exists to cut the timeseries fetches down to a manageable number.

### 2.2 Cleaning the timeseries

For each item, on the 5m series (last `lookback_hours`, default **24h**):

1. **Drop empty buckets.** A bucket contributes to the bid-side estimate only if `avgLowPrice` is non-null and `lowPriceVolume ≥ 1`; likewise for the ask side.
2. **Hampel filter** (median absolute deviation) on each side independently: rolling window of 12 buckets (1 hour); reject any point more than `k=3` MADs from the rolling median. Removes single-trade panic prints and manipulation spikes without touching genuine level shifts. MAD is scaled by 1.4826 for normal-consistency.
3. Record `data_coverage` = fraction of buckets surviving on each side. This is a quality signal used later.

Rationale: the mean of a 5-minute bucket with three trades is nearly meaningless. Median/MAD is the standard robust estimator for exactly this kind of spiky, low-count financial series.

### 2.3 Estimating the floor and ceiling (the core model)

This replaces the operator's eyeballing. Two components:

**(a) Robust levels via volume-weighted empirical quantiles.**

Over the cleaned 24h window, compute the **volume-weighted empirical quantile** of each side (each bucket's price is weighted by its trade count, so a 200-unit bucket counts more than a 2-unit bucket):

- `buy_price(q)  = VWQuantile(avgLowPrice,  q)`      for q ∈ {0.10, 0.20, 0.30, 0.40, 0.50}
- `sell_price(q) = VWQuantile(avgHighPrice, 1-q)`    for the same q grid

Interpretation is direct and matches the operator's mental model: `buy_price(0.20)` is a price the instasell side reached or beat in 20% of recent trading volume — a defensible "floor." Symmetrically for the ceiling. **q is the aggressiveness dial:** low q = better margin, worse fill odds. Do not hardcode it — see (c).

**(b) Mean-reversion check (Ornstein–Uhlenbeck / AR(1) half-life).**

Flipping only works if price is mean-reverting over the holding horizon. Fit the discrete OU model to the cleaned **mid** series (`mid = (avgHigh + avgLow)/2`):

```
Δp_t = β · p_{t-1} + c + ε_t          (OLS)
half_life = -ln(2) / ln(1 + β)        (in bucket units → convert to hours)
```

- `β ≥ 0` → no mean reversion (trending or random walk). **Reject the item.**
- `half_life > sell_window_hours` (the selected tier's sell leg) → too slow to revert within a full round trip. **Reject.** (The gate is the sell window, not the buy window: a position may take the whole sell window to revert, so it is only rejected when it reverts slower than that.)
- Otherwise, `half_life` becomes a scoring input: faster reversion = more reliable round-trip.

This is the standard pairs-trading mean-reversion estimator, and it directly answers the operator's real question ("will this come back within a couple of hours?") in *time units* rather than a vague volatility number.

**Sparse-series fallback.** The 5m mid only exists where both sides traded in the same bucket. On illiquid items that leaves a few points separated by multi-hour gaps, and differencing them as if adjacent makes the AR(1) structurally invalid — it reads a rangebound-but-thin item as trending. Below `ou_sparse_min_mids` (default 24) same-bucket 5m mids, fit the same model on the **1h mid series** instead (hourly buckets aggregate ~12× more trades, so both sides are almost always present and steps are genuinely adjacent). The half-life gate itself is unchanged; only the estimator's data source adapts to liquidity.

**(c) Choosing q by expected value, not by taste.**

For each item, grid-search q over {0.10, 0.20, 0.30, 0.40, 0.50} and pick the q maximizing expected profit (§2.4). This is why the tool beats eyeballing: it prices the trade-off between margin and fill probability explicitly instead of guessing.

### 2.4 Fill probability and expected profit

**Two windows, derived from a trade-horizon TIER.** `horizon_hours` is the buy window — how long a buy offer sits before the operator revisits and reprices. `sell_window_hours` is how long the sell may take *after* the buy fills. Neither is an operator key any more (both are in `config.RemovedKeys`): the operator sets `trade_horizon_minutes`, a list of round-trip deadlines in minutes, each covering BOTH legs and split 50/50 — the 240 tier is a 2h buy window and a 2h sell window. One tier is selected per request (`--horizon`, `?horizon=`), and the live scheduler scores every configured tier on each tick. The two window fields survive on `Config` as DERIVED values, so every formula below still reads as written; what changed is where the number comes from.

Note that a window doubles as the recency half-life inside the fill estimators, so the short tiers are data-starved by construction: a 15-minute leg has an effective sample of roughly 9 starts and its probabilities are heavily shrunk by the Wilson lower bound. A short or empty 30-tier shortlist is a measurement, not a defect. Decoupling the half-life from the window is a documented follow-up, not shipped.

**Windowed fill estimators (non-parametric, sequential).** Rather than compounding two independent per-bucket touch probabilities, the model measures the *canonical round-trip event* directly on a sliding, censor-safe grid:

- `P(buy)` = weighted fraction of buy-window start points whose forward buy window touches `buy_price` (`window_touch_fraction`).
- `P(sell|buy)` = weighted fraction of censor-safe bid-touch buckets after which the ask touches `sell_price` within the **sell window** (`round_trip_fraction`) — the identical event the grader scores. When `sell_window_hours > 12` this is estimated on the cleaned 1h series (the 5m series is too short to be censor-safe over a long window); a 1h *average* touching the level is a stricter event than the grader's 5m average, so long-window sell predictions run deliberately conservative.

Start points are recency-weighted with a half-life equal to their own window length. Each point estimate is haircut to a **Wilson lower confidence bound** using an overlap-capped effective sample size (`min(Kish ESS, span / window)`), so a lucky estimate built on a handful of effectively-independent windows can't win the ranking (`ρ`/`fill_probability` are retained but no longer on the scoring path).

**Quantity: chosen, not computed (Change 5, 2026-08-26).** `qty` is the candidate order size with the best `score` (`gp/slot-hr`) over a searched grid, using the same `Quote.Score()` the shortlist is ranked by — `evaluate.SizeQty` in `internal/evaluate/sizing.go`. The grid is geometric (`SIZE_SEARCH_RATIO`, **1.25**), runs from 1 to a ceiling of `min(buy_limit, max(SIZE_SEARCH_OVERSHOOT × fill_capacity, full_flow))` (`SIZE_SEARCH_OVERSHOOT` = **2.0**), and a larger size must beat the incumbent by more than `SIZE_SEARCH_MIN_GAIN` (**0.02**) to displace it. The search also refuses a size expecting less than one whole unit while a fillable size is on the grid — the `expected_fill` check (§2.5) applied where the size is chosen, so a thin item is not discarded for a size the search itself picked. **Since Change 6 (2026-08-26) the objective has a genuine interior maximum** inside the buy limit for any item whose sell side is thinner than its buy side, which is most of them (67% of experiment-panel candidates). It used to rise, dip at each 5m step of the median fill time, and then go flat, because the buy leg is bounded above by `horizon_hours` and so the slot cost saturates at the same time expected units bought does. What turns it over is the sell side's MONEY, not its time: past the depth the sell side can absorb, extra units are not merely unpaid but charged a mark-out (§2.4, profit). Measured on real 5m history: **Law rune** (buy capacity 29,478, sell capacity 8,247) peaks near 3,600 units at 1,951 gp/slot-hr and scores **-8,466** at its full 18,000 buy limit — the size the tool ordered before the change. **Nature rune** (buy 22,239, sell 78,939) is the counterexample: its sell side is deeper, nothing binds, and it still orders its full limit. `SIZE_SEARCH_MIN_GAIN` therefore rarely decides anything now; it earns its place on the flat-topped items and on the stepped local dips. Gold is deliberately not a bound here — `allocate` applies the real budget afterwards (§2.6), and bounding twice would double-cap. `full_flow` remains a market MEASUREMENT: the thinner side's **conservative** capturable volume over the *buy* window, a low quantile (`VOLUME_QUANTILE`, **Q25**) of recency-weighted per-bucket capturable volume scaled to the horizon, weighted with a half-life matched to the buy window (`VOLUME_HALF_LIFE_H`, **4h**) rather than the 1h price-level half-life. It gates liquidity, bounds the search, sizes the `cycle_profit` order, and is shown in the shortlist — but it no longer *is* the quantity. `BUY_QUEUE_SHARE` (**0.15**) and `SELL_QUEUE_SHARE` (**0.22**) are the per-leg capture rates used by the fill ladders, not fractions a sizing formula multiplies by. The split's direction is plausible, but the 0.22 magnitude is provisional because the original completed-offer diagnostic was completion-selected and admitted partial market coverage; `flip calibrate-fill` now exposes that uncertainty. (The replay walker `simulate_flip` still uses a separate `REPLAY_FILL_RATE`, **0.10**.)

> Superseded (Change 3, 2026-08-15 → Change 5, 2026-08-26): `qty = min(buy_limit, max(QUEUE_SHARE × flow, min(flow, impact_free_units)))`. That formula could not have been right, and not because its constants were mistuned. `QUEUE_SHARE` is the share of the flow you win; asking for `QUEUE_SHARE` of a whole *window* of flow is by construction asking for an order that takes the whole window to fill — while the slot cost charged the time to the FIRST unit. `impact_free_units` was a hand correction pasted on top for the case where that came out too small to place. Neither chose anything: profit was linear in `qty` and the slot cost did not depend on `qty` at all, so more was always better. `impact_free_units` is deleted, not retuned. See `plans/done/2026_08_26-order-size-time.md`.

**Expected fill (Change 5, 2026-08-26; sell side added Change 6).** For any order size, the fill model (`estimators.FillCurve`, summarised onto the quote as an `estimators.FillLadder`) answers two questions over the same censor-safe start grid the buy-touch probability uses: how many units the order would ACQUIRE inside the buy window, and the recency-weighted median time until the whole order finishes (censored at `horizon_hours`). Both are conditional on the price being touched at all, so they compose with `P_buy_lcb` without double-counting. Expected units bought is `E[min(qty, units the market supplies)]` — concave in `qty`, and bounded by it. It is pinned against `simulate_flip` start by start (`TestFillCurveMatchesSimulateFlip`); the quote carries the *shape* of the distribution rather than one expectation, because the order size is not fixed once the quote exists (`cap_quote_to_budget` caps it to gold, `cycle_profit` asks about a different size again). The sell leg has the same machinery, `estimators.SellFillCurve`, pinned the same way (`TestSellFillCurveMatchesSimulateFlip`) and reading `round_trip`'s own conditioning population rather than a grid of its own (`TestSellFillCurveSharesRoundTripConditioning`). Both quantities it reports are conditional on the *sell* price being touched, so they compose with `P_sell_lcb` the same way the buy side composes with `P_buy_lcb`.

> **Liquidity gate (2026-08-14):** liquidity protection is now an **explicit, named `liquidity` risk check** (§2.5), not just the incidental `min_qty` side effect. It gates on `full_flow` (the **conservative Q25** fillable units/horizon that `size_qty` computes and returns alongside `qty`; Change 3, 2026-08-15 moved it off the mean flow onto the Q25), so it is a *market* measurement independent of the sizing formula — a future sizing change cannot silently remove it (the reverted buy-limit experiment did exactly that: decoupling `qty` from flow surfaced junk like Topaz ring, gp/slot-hr inflated to 401k on 2 effective samples). Its threshold `MIN_FILLABLE_FLOW` ships at **1.0**; junk with no flow at your price sizes to 0 and is dropped here, while low-flow high-value gear (Wizard boots, Verac's, divine severance — conservative `full_flow ≈ 2–7`) has a low but nonzero Q25 flow and stays. Raising the floor is a `/tune` decision that must be re-validated against that gear. (Change 5, 2026-08-26 deleted `impact_free_units`, which used to be what kept that gear at a usable size; the sizing search now reaches the same sizes by computing them, and the `expected_fill` check below is what drops the gear whose thin book means the order would not actually fill.)

**Profit and per-slot-hour score.**

```
net_unit  = sell_price × (1 - tax_rate) - buy_price      # see §3 for tax rules
units     = E[units acquired | buy touched] at qty       # <= qty, and concave in it
sold      = E[units sold | sell touched] at units        # <= units, and concave in it
E[profit] = P_buy_lcb × [
      P_sell_lcb       × ( sold × net_unit
                         + (units − sold) × PARTIAL_MARKOUT_FRAC × buy_price )
    + (1 − P_sell_lcb) ×   units × STUCK_MARKOUT_FRAC × buy_price ]

expected_slot_hours = P_buy_lcb  × expected_fill_h
                    + (1 − P_buy_lcb)  × horizon_hours
                    + P_sell_lcb × expected_hold_h
                    + (1 − P_sell_lcb) × sell_window_hours
score = E[profit] / expected_slot_hours                  # gp per slot-hour
```

`expected_hold_h` is the recency-weighted median buy→sell hold among successful round trips. A failed sell occupies the slot for the full sell window (same `P_sell_lcb` as the numerator), so a slow or shaky seller is penalised in the denominator instead of inflating the score.

**The sell side saturates (Change 6, 2026-08-26).** `sold` comes from `estimators.SellFillCurve`, the twin of the buy-side fill model, over the SAME conditioning population `round_trip` builds — so `P_sell`, `expected_hold_h`, `sold` and `sell_h` are four statements about one set of historical moments. Before this, `E[profit]` split all-or-nothing at `P_sell_lcb`: the whole position sold, or none of it did. `P_sell` is a *touch* probability, so a large position was paid `net_unit` in full the moment the ask price traded at all. Measured on the operator's own terminal sell orders (`plans/done/2026_08_26-sell-leg-fill-log.md`, phase 0): a sell order under a thousand units that ends incomplete has sold NOTHING (median filled fraction 0.00) — a price failure, which a touch probability models correctly — while one of ten thousand units or more has sold **43%** of the position, a depth failure the model had no term for. The two mark-out rates exist for the same reason: `STUCK_MARKOUT_FRAC` (**-2.45%**) was fitted on positions that never sold a unit, and leftover inventory in the branch where the price WAS reached is a cheaper event, `PARTIAL_MARKOUT_FRAC` (**-1.27%**), measured at -0.0127 against -0.0224 on training ticks. The split reduces to the old expression term for term where the sell side absorbs the whole position, which is what makes anything it moves attributable to depth alone.

**The sell leg's time is deliberately NOT the whole position (Change 6, 2026-08-26).** `expected_hold_h` still times the FIRST sell trade, not the last, and that is a decision on evidence rather than an oversight. The defect is real — measured on the operator's own terminal sell orders, the first-touch charge understates the sell leg by 1.5x at 10k+ units and *overstates* it by 1.5–2x below 1k, the signature of a charge that does not depend on size at all. But charging the whole-position time lost gp/slot-hr in all three validation windows alone, and lost far more in combination with the sell-side money change (both charges penalise size and compound). `SellFillCurve` computes `sell_h`, the `Quote` carries it, and `flip explain` prints it — measured and reported, not charged. One caveat that is why the code was kept: the harness's own realized sell leg charges the full sell window unless the position sold *completely*, and the realized sell fraction averages 0.48, so it is nearly a constant and can barely credit a position that clears faster. See `evaluate.Quote.sellLegHours` and `plans/done/2026_08_26-sell-leg-fill-log.md`.

**The buy leg times the WHOLE order (Change 5, 2026-08-26).** `expected_fill_h` is the recency-weighted median time from placing the offer until the *last* unit fills, censored at `horizon_hours`. It replaced `expected_buy_wait_h` in the slot cost. The slot stays busy until the order finishes, not until its first trade, and for an order sized against a window of flow those are different times by one to two orders of magnitude. Measured against the operator's own filled orders over 2026-08 (`plans/done/2026_08_26-order-size-time-log.md`, phase 0), the first-touch charge understated the realized buy-leg occupancy by **1.6x overall and 3.0x for orders of ten thousand units or more**. `expected_buy_wait_h` is still computed, still journaled, and still shown by `flip explain` — it is the right answer to "is this price competitive at all", it is simply not the slot cost. Note that `flip grade`'s buy-wait calibration compares a predicted first touch to a realized first touch, so it will go on looking correct while the slot sits busy; do not read it as evidence about the slot cost.

**Per-item buy-leg time (Change 1, 2026-08-23).** `expected_buy_wait_h` is the buy leg's twin of `expected_hold_h`: the recency-weighted median time from a censor-safe start to the first bucket that touches the buy level, among starts that touched it inside the horizon (`estimators.TouchStats`, `WaitH`). The buy leg used to be the constant `horizon_hours / 2`, which made `score` a rate over a number that had nothing to do with the item: `horizon_hours` is an operator *deadline*, so a rune that fills in five minutes and a piece of gear that sits for ninety were charged the same slot time, and the ranking between them was wrong by the ratio of their true fill times. Both legs are now priced the same way — the median time the leg takes when it completes, the full window when it does not — with the same LCB in the slot cost as in the numerator. When history shows no touch at all, `expected_buy_wait_h` is undefined and the leg is charged the full `horizon_hours`.

The sell leg stays unconditional on `P_buy_lcb`, though a slot whose buy never fills is really released at the horizon. That over-charges low-`P_buy` items, which is the conservative direction (they are the ones that get stuck holding inventory) and is a separate change from measuring the buy leg's time.

**Minimum profit: a per-cycle floor, not a per-shard one (Change 2, 2026-08-15).** Reject if `net_unit ≤ 0`. Otherwise reject if the profit for one full buy-limit cycle falls below `min_profit_per_slot`:

```
cycle_qty    = min(buy_limit, conservative_volume)
cycle_profit = E[units acquired | buy touched] at cycle_qty
             × P_buy_lcb × [ P_sell_lcb × net_unit
                           + (1 − P_sell_lcb) × STUCK_MARKOUT_FRAC × buy_price ]
```

`conservative_volume` is the Q25 flow (`full_flow`). The order size a cycle *asks for* is unchanged; since Change 5 it is run through the same fill model `E[profit]` is charged by, so the gate and the ranking saturate together — an item cannot fail the gate on units it would never acquire and then be ranked as though it acquired them. This floor judges the item's full-cycle earning capacity, not `E[profit]` (which scales with the smaller sized `qty` — a single thin shard of one cycle). A fast, thin-margin flip with a small `qty` but a high `gp/slot-hr` (e.g. Smoke rune, Earth rune, Adamant dart) is no longer dropped just because one shard looks small; `score` (`gp/slot-hr`) stays the sole ranking value regardless. The `allocate` gold-scale-down re-check (§2.6) uses the same `cycle_profit`, not the gold-scaled `qty`'s `E[profit]`, so a tight budget on one row does not itself fail this gate.

### 2.5 Risk filters (applied after scoring, before output)

- **Adverse drift guard.** Fit a **Theil–Sen** robust slope to the cleaned 1h mid series over 7 days (robust regression — resistant to the outliers that wreck OLS here). Reject if the projected drift over `horizon_hours` exceeds `0.5 × net_unit` *against* the position. Buying into a steady decline is the main way "great margin" flips lose money.
- **Coverage.** Reject if `data_coverage < 0.5` on either side — too thin to trust.
- **Staleness.** Reject if the `/latest` timestamp for either side is older than `max_staleness` (default 30 min).
- **Volume concentration.** Reject if a single 5m bucket accounts for >30% of the window's volume (a whale or a manipulation attempt, not a market).
- **Expected fill (Change 5, 2026-08-26).** Reject if the sized order expects to acquire less than one WHOLE unit, given the buy price is touched at all. A game item is indivisible, so an order expecting 0.2 units is one that essentially never completes, whatever its margin. It is a separate check from minimum profit, and ordered before it, for two reasons: it is a different failure with a different fix (the market is too thin at this price, not the trade is unprofitable), and at `min_profit_per_slot: 0` an item that expects no fill has a `cycle_profit` of exactly zero, which would otherwise CLEAR that floor — "nothing is known to fill here" must not read as "no worse than break-even".
- **Liquidity.** Reject if `full_flow < MIN_FILLABLE_FLOW` (the **conservative Q25** fillable units/horizon on the thinner side; Change 3). This is the explicit, sizing-independent liquidity gate (see §2.4). Default **1.0** — junk with no flow at the level sizes to 0 and is dropped here; raisable via `/tune` with validation against low-flow high-value gear.

### 2.6 Allocation (browse leaderboard, 2026-08-13)

**Ranking problem, not a joint selection problem** (changed from the original design; see tuning/CHANGELOG.md 2026-08-13). The shortlist is a *decision-support leaderboard*: the top `shortlist_size` items by achievable gp/slot-hour, each priced **as if it were the only trade**. The operator reads it and hand-picks which rows to run.

For every passing item: cap `qty` to `available_gold // buy_price` if the full buy-limit order exceeds gold (re-checking the `min_profit_per_slot` per-cycle floor — `cycle_profit`, §2.4 — after the scale-down; this floor does not itself move with the scale-down, since it judges the item's cycle capacity, not the gold-scaled `qty`), then **rank by the resulting `score`** — the gp/slot-hour actually realizable with the operator's gold. Capping *before* ranking matters: an expensive item the operator can only partly afford is demoted below a cheaper one they can fully deploy into (the capped quote's `score` is RE-DERIVED from its own `qty`, not scaled: since Change 5 a smaller order buys a larger *fraction* of what it asked for and fills faster, so its `gp/slot-hr` is generally higher than a proportional scaling would predict). This gold-cap-then-recheck rule is a single function, `evaluate.cap_quote_to_budget`, shared by `allocate`, `allocate_live` (§2.6.1), and `/api/quote/{item_id}` (§2.6.2) — not three copies of it.

Explicitly **removed** in browse mode:
- **No cross-item budget deduction.** One row's capital is never subtracted from another's — each is sized against the full `available_gold`. (Rows are no longer dropped because an earlier, pricier pick "spent" the gold, which was hiding thin-margin/high-volume items entirely.)
- **No `n_slots` cap.** The leaderboard shows `shortlist_size` rows regardless of how many GE slots exist; the operator decides how many to run.
- **No category diversification cap.** The old `max_per_category` cap is gone — the operator judges concentration themselves. (`categorize`/`MAX_PER_CATEGORY` deleted.)

`cash_reserve_frac` / `max_position_frac` remain neutralized (allocation uses gold directly).

The shortlist output carries a **`Flow`** column (raw `full_flow`, fillable units/horizon) next to `Qty`, so the operator can judge real fill depth even when `Qty` is capped by the buy-limit or gold. The run is journaled to the top **`n_slots`** rows only (the executable subset), not the full `shortlist_size` leaderboard, so `flip grade`'s calibration sample reflects what is actually run.

### 2.6.1 Session mode (`run --live`, `allocate_live`)

A second, opt-in mode for the RuneLite-plugin workflow: walking down the shortlist placing real trades one at a time, where the browse leaderboard's "size every row against the full budget" is exactly the wrong semantics — row 5 should reflect what's actually still affordable after rows 1-4 committed real gold and real slots.

`flip run --live` resolves, **before** scoring/ranking runs:
- **Remaining gold** — `available_gold` minus gold reserved in GE offers currently open (state `BUYING`/`SELLING`) in the RuneLite plugin's own offer history (`ge_offers`, imported fresh from the plugin's live JSON). An open buy offer reserves its full `price * qty_total` (the GE takes the whole order's gold up front); an open sell offer reserves no gold.
- **Remaining slots** — `n_slots` minus the count of those open offers.

A physical GE slot holds one offer at a time, but the plugin can leave a *stale* non-terminal row behind (a missed `EMPTY` transition — crash, or a manual collect outside the tracked flow) while a later offer already completed in that same slot. So openness is judged per **slot number**, keeping only the most-recently-posted record for each slot and checking only that one — not every row that happens to still say `BUYING`/`SELLING`.

`evaluate.allocate_live(evals, cfg, remaining_gold, remaining_slots, recent_buys)` then does what `allocate` deliberately does not: a genuine joint walk. It ranks the same way as browse mode (per-item cap against the live `remaining_gold`/`recent_buys`, then by achievable `score`), then walks that ranking top-down, deducting each pick's capital and one slot from a running balance, re-capping or dropping a row that no longer fits what earlier picks left behind. Stops when slots or gold run out. `cfg`/`allocate`'s browse mode are never mutated by this — the two modes coexist.

`/api/recommendations` (the RuneLite plugin's sidebar poller) always runs this mode — it's inherently a live session, not a browse leaderboard — returning `remaining_gold`/`remaining_slots`/`open_offers` alongside `items` in the response. The Evaluate() pipeline behind `items`' scores/prices only reruns on the background scheduler's own cadence (`LiveShortlistIntervalSeconds`, throttled to `flip collect`'s cadence — see `internal/tradelog/web`), but allocation itself is re-run fresh on EVERY request, against the caller's own `gold` (a required query parameter — the server never guesses it) and `slots`/`skip`/`holding` (each optional; `slots` falls back to a live count derived from open GE offers, and `skip`/`holding` default to empty) — a completed trade, a skip, or a gold change is reflected the instant the plugin's next request carries it, with no separate push endpoint or server-cached gold figure involved.

### 2.6.2 On-demand quote (`/api/quote/{item_id}`)

The RuneLite plugin's "viewing item" panel wants a suggestion for one item, possibly not on the shortlist at all — no ranking, no list to walk. So this is a **single-item cap against `remaining_gold`/the item's own remaining buy limit** (`evaluate.cap_quote_to_budget`, same rule as `allocate`'s per-row cap, just against the live budget), not a running balance across other items the way `allocate_live` deducts across a list — each on-demand request is independent, resolving `_live_remaining()` fresh every call.

`remaining_slots <= 0` forces `qty` (and `e_profit`/`score`, which are pure functions of `qty`) to `0` outright, bypassing the gold/buy-limit cap entirely: no free GE slot means no trade can be placed right now regardless of gold or buy limit. `buy`/`sell`/`net_unit` are never capped — always the raw fitted price, shown as reference even when `qty` is `0`. The response carries both the raw `full_qty` (what `evaluate()` sized this trade to) and the live-capped `qty`, plus `live_capped` (`qty != full_qty`) and `remaining_buy_limit` (the item's own live buy-limit capacity, see §2.6.3) so a client can tell the two apart. `rejected` (evaluate()'s structural check-table verdict) and `live_capped` (budget/slot/buy-limit fit) are orthogonal — an item can fail one, both, or neither.

### 2.6.3 Live buy-limit awareness

`size_qty`/`cycle_profit` already cap `qty` to an item's full STATIC buy limit (§2.4) — but that ignores units the operator has ALREADY bought recently, which OSRS's own rolling buy limit (`BUY_LIMIT_WINDOW_HOURS = 4.0`, a fixed game mechanic — distinct from the tool's own buy-fill window, the selected tier's buy leg) would refuse to let them buy again. The live modes (`run --live`, `/api/recommendations`, `/api/quote/{item_id}`) close that gap; the default browse leaderboard (`flip run`, no `--live`) deliberately does not — same reasoning as why it ignores current gold/slots (§2.6): a hypothetical "if this were your only trade" view.

`OfferStore.recent_buy_qty_by_item(since_ms)` sums `qty_filled` per item across every buy offer with a nonzero fill in the trailing window — including an in-flight `BUYING` offer's already-filled portion, since those units are genuinely already bought even though the offer itself hasn't completed. `_live_remaining()` computes this alongside gold/slots and returns it as `summary["recent_buys"]` (`{item_id: qty}`). Callers derive `remaining_buy_limit = max(0, item.limit - recent_buys.get(item.id, 0))` and pass it as `cap_quote_to_budget`'s `limit` parameter (default `None` → the item's full static limit, a no-op for browse mode); `allocate`/`allocate_live` thread `recent_buys` straight through so the RANKING pass also demotes items whose remaining capacity is nearly exhausted, not just the final qty.

---

## 3. GE tax rules (configurable — verify against the wiki at build time)

```yaml
tax_rate: 0.02              # applied to the SELL side only
tax_cap_per_item: 5_000_000 # max tax charged per item sold
tax_min_price: 50           # items selling below this are untaxed
tax_exempt_item_ids: []     # bonds and a small fixed list — pull from the wiki
```

Tax is a hard input to profitability; make it a config block with a single source of truth, and unit-test the exemption and cap edge cases.

---

## 4. Inputs

CLI flags or a YAML config:

```yaml
available_gold: 50_000_000
n_slots: 8
members: true
trade_horizon_minutes: [30, 60, 240, 480]   # round-trip tiers; each covers
default_trade_horizon_minutes: 30           # BOTH legs, split 50/50
min_profit_per_slot: 50_000
min_net_margin: 0.01
shortlist_size: 10
holdings:                   # optional: items already owned, for sell-side pricing
  - {id: 561, qty: 5000, avg_cost: 132}
```

If `holdings` is supplied, emit a separate **SELL** table: for each held item, the recommended ask (from the same quantile/fill model) plus a flag if the position is now underwater.

---

## 5. Output

A table to stdout (and optionally CSV), sorted by expected profit:

| Item | Buy | Sell | Qty | Capital | Net/unit | E[profit] | P(buy) | P(sell) | Half-life | Drift | Flags |
|---|---|---|---|---|---|---|---|---|---|---|---|

Plus, for each row, a **wiki price-graph URL** (`https://prices.runescape.wiki/osrs/item/{id}`) so the operator can eyeball the chart in one click — the tool narrows the research, the human confirms it.

Include a `--explain <item>` mode that dumps the cleaned series, the fitted levels, the chosen q, and each filter's pass/fail, so the model's reasoning is auditable and the parameters can be tuned against reality.

---

## 6. Backtest harness (build this second, but do build it)

Without it, the parameters above are guesses.

- Replay historical `/timeseries` data (pull 6h/24h timesteps for 90+ days of history).
- At each simulated 4-hour cycle, run the pipeline on data available *at that time only* (no lookahead — this is the easiest bug to introduce and the most expensive one).
- A DB replay supports two item universes, and both are causal. `--universe top-volume` ranks items by collected volume over each cycle's own trailing lookback window, ending that window at `t0-1` so a row stamped at the decision instant is not counted as prior evidence; an explicit `--item-ids` panel is the one exception, since a caller-stated experiment universe is not a claim about historical liquidity. `--universe prefilter` is the fuller research mode: at each completed-hour epoch it runs the shared prefilter over the prior 168 complete hours, uses the prior completed hour for the thin-history fallback, and applies that ordered admit set to cycles in the next hour. A horizon sweep must use `prefilter`, pin one common decision span, and require the same admission-schedule hash across arms.
- Simulate fills: a buy offer at price P fills in a bucket if `avgLowPrice ≤ P`, pro-rated by `REPLAY_FILL_RATE × lowPriceVolume` (the replay's own fill rate, separate from the live fill ladders' `BUY_QUEUE_SHARE` / `SELL_QUEUE_SHARE`); symmetric for sells.
- Report: GP/cycle, GP/hour, fill rate, % of cycles profitable, max drawdown, and **realized vs. predicted fill probability** (the single best check that the model is calibrated rather than merely plausible).
- Use it to tune `ρ`, the q grid, and `min_edge`. Do not use this replay to tune `BUY_QUEUE_SHARE` or `SELL_QUEUE_SHARE`: its realized fills are generated by the independent `REPLAY_FILL_RATE`, so it cannot validate those live capture rates. Use operator offers and `flip calibrate-fill` for that audit.

**Canonical cross-cycle resource policy (implemented — see `plans/done/2026_08_30-test-backtest-persistent-resources.md` and `plans/done/2026_09_09-replay-sequential-buy-then-sell.md`).**
The replay once started every cycle with a fresh `cfg.AvailableGold` and `cfg.NSlots` and resolved each selected trade's whole future window (buy fill through sell fill) inside the cycle that selected it, so it could silently deploy more physical GE offers and capital than the operator owns whenever a trade's buy or sell window outlived its own `horizon_hours` cycle. One portfolio now persists across the whole decision grid, under this policy:

- **A trade buys, then sells, and never both at once.** One trade occupies exactly one physical GE slot from the moment its buy offer is placed until its sell offer closes.
- A buy offer reserves that slot and its unspent order gold from the moment it is placed until it completes (fills in full) or reaches the buy deadline (`horizon_hours` after placement); that reserved gold is not available to fund any other candidate in the meantime.
- At the instant the buy offer closes, and only then, that trade's sell offer is placed for exactly the units the buy acquired, in the slot the buy just released. It is never placed earlier and never waits for a slot, so a trade can never contend with itself.
- The sell deadline (`sell_window_hours`) begins at that placement, which is the buy close, which is `min(buy completion, buy deadline)`. A buy that closes having acquired zero units ends the trade there, with no sell offer at all.
- Acquired inventory keeps its purchase cost committed (neither cash nor a slot) until it sells or is marked at the replay's end boundary; unresolved inventory at that boundary must be surfaced explicitly in the result, not silently scored at break-even.

Sequential buy-then-sell is a deliberate choice over three rejected alternatives.

The first is **partial selling** — starting a sell offer for the acquired units as soon as the buy fills its first one, in a second physical slot. Operators do sometimes do this, and it was the shipped policy until 2026-09. It loses on two counts. The scoring model this replay exists to validate already charges the buy leg "the time to fill the WHOLE order rather than the time to its first trade" (`plans/done/2026_08_26-order-size-time.md`), so a replay that starts selling at the first partial fill is not replaying the shipped model's assumption. And a trade holding two slots on two independent clocks can have its sell offer expire while its buy offer is still filling, which stranded every unit acquired after that point — measurable as a reconciliation shortfall, and biased in favour of short sell windows, in the one experiment meant to choose between them (`plans/done/2026_09_09-replay-sequential-buy-then-sell.md`).

The second is **cancelling the unbought remainder on the first partial sale**: simpler, but it throws away real fills the operator would have kept, and it is not what sequential buy-then-sell does — the buy runs to completion or to its deadline either way, and the sell covers everything it acquired.

The third is an abstract **"one strategy slot"** reservation, which was rejected when a sell could overlap its own buy because it then undercounted physical slots. Under sequential buy-then-sell one trade really is one slot, so the two now agree by construction; the accounting is kept concrete because slot *release* timing (buy close, then sell close) is what the slot-hour cost is built from.

`estimators.SimulateFlip` is unaffected by this policy: it keeps its buy-first-touch sell anchor and its overlapping windows, because `flip grade` and the live path still use it. There is no operator-facing config knob for any of this — it is a fixed property of how the canonical replay accounts for slots and capital, matching `internal/estimators/simulate.go`'s causal-inventory fill walk (`plans/done/2026_08_30-test-simulate-causal-inventory.md`), which this policy depends on and does not redefine.

---

## 7. Non-goals / constraints

- **No game automation.** No clicking, no input injection, no reading client memory. Research output only; the operator places every offer by hand. Automating GE input is bannable.
- No price manipulation strategies.
- Respect the wiki API: cache aggressively, set a real User-Agent, keep concurrency modest (≤5 in flight).

---

## 8. Suggested stack

Go · standard library `net/http` (fetch + web server) · `modernc.org/sqlite` (pure Go, no cgo) · `gopkg.in/yaml.v3` · `github.com/spf13/cobra` (CLI). Numeric routines that would elsewhere come from numpy/scipy (Hampel filter, Theil–Sen, OU fit, weighted quantiles) are hand-written.

Actual layout (`plans/done/2026_08_22-go-migration.md`):

```
cmd/flip/
  run.go, explain.go, collect.go, grade.go, backtest.go, web.go, pipeline.go, decode.go

internal/
  series/    MarketSeries — dense NaN-filled 5m/1h grid + Hampel cleaning
  estimators/ SimulateFlip (THE canonical event) + TouchWithin/RoundTrip
             (its vectorized equivalents) + pure stats (Wilson, ESS, OU, …)
  evaluate/  Evaluation/Quote/Check, the q-grid, sizing, allocate, hold advice
  taxes/     all GE-tax data + arithmetic (one implementation)
  wiki/      wiki fetch + disk cache
  store/     market cache DB (five_minute only; coverage derived)
  journal/   journal DB: runs + suggestions (+ ge_offers/flip_overrides)
  grade/     SimulateFlip at run_ts + calibration (grouped by runs.semantics)
  backtest/  cycle loop over Evaluate() + one SimulateFlip(qty=…) per candidate
  config/    13-key operator YAML + code constants
  tradelog/  offers/, matching/ (FIFO), web/ — open journal.db
```

The suggestion engine is built on ONE canonical flip event (`simulate_flip`);
grade and backtest call it directly, and the predict-time estimators
(`touch_within`, `round_trip`) are its vectorized equivalents, proven equal by
brute-force parity tests. Keep it that way: no phase adds a second fill walker.
