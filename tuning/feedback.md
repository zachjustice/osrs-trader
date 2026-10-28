# Operator feedback log

Append-only. Each entry records a real-world observation about the algorithm's
suggestions — either a rejection ("this won't work because X") or an outcome
the grader can't see (e.g. "filled instantly, price was way too conservative").
`/tune` reads this file, so be concrete: name the item, the run date, and the
reason. Entries citing `plans/done/` name files that are no longer in the tree;
`git show 5ea6ad25^:<path>` prints one.

Entry format:

```
## 2026-08-06 — Nature rune (run 08-06 14:00)
Won't work: the buy price is above what the item has traded at all day;
the recency weighting is chasing a spike.
```

---

## 2026-08-15 — The fixed gold floor removes high gp/slot-hr items
Retro-driven. min_profit_per_slot removes fast, thin-margin flips with a high
gp/slot-hr: Snakeskin bandana (586 gp/slot-hr), Headless arrow (293), rejected at
min_profit. The floor also judges an under-sized flip, not a full cycle. Keep
gp/slot-hr as the only sort; replace the floor with a gate on profit per cycle =
min(buy_limit, conservative_volume) × net_unit × P(buy) × P(sell). Cheap items
(Mind/Earth rune) still rank low on gp/slot-hr on their own.

## 2026-08-15 — The prefilter judges items on one noisy hour
Retro-driven. Over 7 days, the recommended items passed the prefilter in a median of
only 50% of hours; 25% passed in under 30% of hours (picked on a lucky hour). 95
never-recommended items passed more reliably than the median recommendation. Example
misses: Draynor manor teleport (tablet), Zombie helmet, Apples(5). Cause: the
prefilter reads one 1h snapshot, so persistent edge is invisible. Judge persistence
over many recent hours from market.db, with a live-1h fallback for thin coverage.

## 2026-08-14 — Harden the liquidity gate: make it explicit, named, and un-buriable
Retro-driven hardening (not a suggestion report). After the buy-limit/junk episode
the operator asked to make the implicit liquidity protection first-class. A
fresh-eyes review then found that **fillable flow cannot separate junk from the
operator's valued thin gear** — both show low flow. The documented top earners are
low-flow gear: Wizard boots (`full_flow ≈ 4`), Verac's (`≈2`), divine severance
(`≈2`), Mind shield (`≈6`); the 2026-08-06 `impact_free_units=8` change exists
specifically to keep them. So any real threshold (~5) would re-reject exactly that
population. The junk (Topaz ring) is already handled by participation *ranking*
(tiny qty → low gp/slot-hr → never near the top), not by a filter.

Operator chose Option 1: ship the `liquidity` check at a **1.0 no-op floor**. It
gates on `full_flow` (a market measurement, independent of the sizing formula), so
it names + tests the gate and makes it un-buriable by a future sizing change, while
changing no accept/reject today. Also journal only the top `n_slots` rows (not the
full browse leaderboard) and add a `Flow` column so thinness is visible. Raising
the floor is a future `/tune` decision requiring validation against the thin-gear
earners above. See CHANGELOG 2026-08-14.

## 2026-08-13 (b) — Buy-limit sizing produced junk; participation was load-bearing
After shipping buy-limit sizing (entry below), operator saw junk recommendations:
"the topaz ring is barely selling. My understanding is that participation ensured
there was consistent volume for trades — is that correct?" Correct in effect:
participation sized `qty` FROM realized flow, so a barely-traded item sized to ~0
and was rejected by `min_qty` — an implicit liquidity gate. Buy-limit sizing
severed qty from flow, so Topaz ring (17% ask coverage) sized to its 10k buy limit
and its thin-book spread inflated it to gp/slot-hr 401k. Resolution: reverted the
sizing change, kept the allocation change (browse leaderboard). The allocation fix
alone solved the original complaint — high-*volume* items surface (participation
sizes them fine, budget contention no longer drops them) while low-*volume* junk
stays filtered. See CHANGELOG 2026-08-13.

## 2026-08-13 — Make the shortlist a browse leaderboard of max achievable gp/slot-hr
Operator set `min_net_margin: 0.005` to surface low-margin/high-volume items
(Diamond, Diamond dragon bolts, Moonlight antler bolts) but the shortlist still
showed only big low-buy-limit gear. Diagnosis: `min_net_margin` is only a
prefilter admission gate, never a ranking term; and the greedy `allocate`
deducted each pick's cost from the budget, so a top-ranked 7.56M item exhausted
the 8.5M gold in ~3 slots and every remaining item was dropped by budget
contention, not by score.

Operator's decision: "I want the shortlist to be the top `shortlist_size` items
by max money I can make with my available GP, each item ignoring GP hypothetically
spent on another item. I'll look at each item myself to decide whether to trade
it. End goal: I see the highest gp/slot-hr in the recommendations."

Follow-up Q — "why the participation thing, why not just buy as much as I can?"
Explained participation models the *fillable-at-your-price* liquidity ceiling
(market impact), not gold or buy-limit. Operator chose to size to the theoretical
max (buy-limit capped by gold) and judge real liquidity per-item themselves, and
to drop the category-diversification cap. Accepted the tradeoff that this inflates
thin/illiquid items and breaks calibration-consistency (measured: backtest
GP/cycle −9%, buy fill-rate 86%→77%). Resulting change: CHANGELOG 2026-08-13.

## 2026-08-10 — General tune review; operator caution on top earners
Not a single-item report. Operator asked for a general tune from grades,
historical data, and live RuneLite (Flipping Utilities) history, then added:
"it's also possible the stuff that makes me lots of money is suboptimal and/or
is no longer a good deal — that's just one possibility though." Recording so
the resulting analysis (CHANGELOG 2026-08-10) stays auditable.

- The model's live shortlist barely overlaps my real trades. Of my top-6
  earners over the last 14 days (Verac's set 3.76M, Contract of divine
  severance 2.43M, Mind shield 1.68M, Amethyst dart 1.01M, Wizard boots 859k,
  Dragonstone bolts (e) 552k), only Wizard boots and Amethyst dart pass the
  filters. `flip explain` attributes the rest to distinct causes, not one bug:
  Verac's fails `coverage` (bid 8% < 10%) + `staleness` (69m) — a thin/stale
  book, a data limit; divine severance fails `min_profit` because the fitted
  levels sit near the mid (net 235 gp/unit vs the ~8k spread I actually trade);
  Mind shield's sell level is fitted above the recent ask band (40.5k vs recent
  highs ~31k) so P(sell)=0; Dragonstone bolts (e) fails `drift_guard` (mild
  current downtrend).
- Operator's caution is supported by the backtest: I do NOT treat the
  divergence as "the model is broken." See the reverted sell-window experiment
  in the changelog — lengthening the sell window to fit the slow gear cut
  backtested GP/cycle 16%.

## 2026-08-08 (b) — Peer-review corrections to the entry below

A fresh-eyes agent reviewed `plans/done/2026_08_08-model-calibration.md` and independently
reproduced every calibration number in the 2026-08-08 entry, but found two
mislabeled statistics (this file is append-only, so correcting here):

- The "winning holds median 19.1h, p75 36.6h" are buy-*posted* →
  sell-completed standing times — they include buy-wait. The fill-to-fill
  distribution (buy completed → sell completed) is median 13.7h / p75 32.9h.
  Verac's fill-to-fill median is 6.3h, so "top earners hold 16–36h median"
  was wrong as stated. Direction of the argument unchanged; magnitudes
  corrected, and `sell_window_hours` must be sized from fill-to-fill numbers
  since the plan models buy-wait separately.
- The "~18 effective buckets" is the decayed weight total (Σw); the Kish
  effective sample size of the same grid is ~35. Same conclusion, right
  units now specified in the plan.
- `sell_window_hours: 36` is derived from the same 5-week sample it is meant
  to serve — recorded as an operator preference to validate with `flip
  grade`, not a fitted constant.
- Collection gaps in the last 24h had grown from 3 to 6 between analysis and
  review — the collect pipeline is actively degrading, not just historically
  spotty.

## 2026-08-08 — Strategic review: overconfidence concentrates at the top of the shortlist

Not a single-item report; a review of all three data sources (grade journal,
Flipping Utilities history, collected DB). Recording the evidence here so the
resulting plan (`plans/done/2026_08_08-model-calibration.md`) stays auditable.

- `flip grade`, 26 scored suggestions: P(buy) predicted 95% vs realized 81%;
  P(sell|buy) predicted 97% vs realized 71% (the big miss); profit expected
  2.62M vs realized 1.55M.
- Winner's curse, measured: split scored suggestions by predicted E[profit] —
  top half completed 5/13 round trips, realized/expected 0.52; bottom half
  10/13, 0.92. Every large failure (Zamorak d'hide body 222k×2, Saradomin
  sword, Dark bow) carried predicted probabilities of 0.98–1.00.
- Saturation mechanism: `recency_half_life_hours: 1` collapses the 288-bucket
  lookback to ~18 effective buckets; that fraction is compounded over
  144 × ρ(0.6) ≈ 86 effective draws → P ≈ 1.0. Ranking then degenerates to
  `net × qty`, which favors the widest *estimated* spreads — where thin-book
  level estimates are most wrong.
- Structural mismatch with how the sell actually happens: the model multiplies
  independent P(buy) × P(sell) over the full horizon; the grader (correctly)
  scores sequentially — sell only gets the time remaining after the buy fills,
  and a filled buy means price just dipped.
- Operator ground truth (FIFO-matched Flipping Utilities lots, 5 weeks, 24.4M):
  winning holds median 19.1h, p75 36.6h; top earners Mind shield 5.3M /
  Verac's set 3.4M / divine severance 3.2M hold 16–36h median; worst item −28k
  total. 29% of buy offers were cancelled/repriced. `horizon_hours` has
  oscillated 1 → 6 → 12 — per this file's own header, that oscillation flags a
  structural problem, not a threshold problem: one number can't be both the
  ~4h revisit cycle and the 1–2 day hold.
- Loop hygiene: 7 of 33 suggestions ungradeable (`no_data`); collect coverage
  38.2% with 3 gaps in the last 24h.
The mean-reversion (OU/AR(1)) fit is unreliable on sparse series and reads thin
data as a price trend. Verac's has bid data in only ~15% of 5m buckets, so the
fit returns "trending — reject" on an item that oscillated in a stable
760k–930k band all week (2.40M realized profit). Mind shield same mode. The
gate rejects exactly the illiquid-but-rangebound profile I exploit.
Related, second mechanism (not yet addressed): quantile levels compress the
spread on thin items — divine severance priced 41.5k→42.4k (35 gp margin)
where I actually traded 37.6k→46–48k.

## 2026-08-06 — Verac's armour set, Wizard boots, Mind shield, Contract of divine severance
The qty model zeroes out low-volume high-value gear. These are my biggest
earners (Verac's 2.40M, Mind shield 1.19M, Wizard boots 842k, divine severance
2.04M over the last week per manysmolbear.csv), and `flip explain` shows each
one dying at `min_qty` with qty=0: `participation × one horizon of unit flow`
rounds to zero for items that trade a few units per hour, even though their
buy limits (8–70) are exactly the sizes I actually fill.

## 2026-08-15 — The size step buys the average volume, not a safe volume
Retro-driven, informed by the 2026-08-15 research report. size_qty sizes qty on the
MEAN capturable volume × a flat 0.10 — a number the market undershoots ~half the
time — while p_buy/p_sell use a Wilson LCB (a safe low number). The two sides are
inconsistent. Snakeskin bandana qty 27 vs 125 limit; Draynor tablet qty 8 vs 10,000
limit. Fix: size on a Q25 conservative volume (the shared volume definition); split
PARTICIPATION into QUEUE_SHARE (sizing) and a separate replay fill rate; gate
liquidity on the conservative volume, not a fixed minimum quantity; use a ~4h
half-life for the volume flow.

## 2026-08-15 — The 2% margin floor ignores how fast an item sells
Retro-driven. min_net_margin gates on per-unit margin only, so it drops liquid
low-margin items with large edge-flow. Helm of neitiznot: 1.6% margin × 324/hr = high
edge per hour, dropped. The edge-flow gate already exists; lower the per-unit floor so
it blocks only margins too thin to survive the sell window.

## 2026-08-15 — The prefilter hard-drops every item with no buy limit
Retro-driven. prefilter skips any item where the mapping has no limit (511 items,
11%). Some flip consistently. Ardeaglais teleport was the highest-gp/slot-hr missed
item, dropped only for a missing limit. Treat a missing limit as unknown, not as
untradeable: use a small named default. Land after change 3 so the conservative
volume caps the quantity.

## 2026-09-08 — A single `/latest` trade should not veto historical levels
Not tied to one item. The divergence gate rejects a quote when the most recent buy
or sell trade lies outside the historical Q05/Q95 band. That last trade can itself
be an outlier or anomaly, while the tool already has hours of cleaned history for
estimating the actionable buy and sell levels. Remove the divergence rejection and
continue to use `/latest` only for staleness timestamps and informational prices.

## 2026-09-09 — One-gp commodity queues make basic runes, feathers, and ancient essence unusable
Air rune, Water rune, Fire rune, Earth rune, Feather, and Ancient essence are
regularly recommended at non-improvable one-gp spreads such as 5→6 and 18→19,
but the operator reports that both legs can take extremely long because many
players are queued at the same integer price. Do not recommend these six items.
Prefer the operator blocklist unless Wiki price/volume data can identify this queue
failure reliably without excluding otherwise useful items.
