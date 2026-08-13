# Operator feedback log

Append-only. Each entry records a real-world observation about the algorithm's
suggestions — either a rejection ("this won't work because X") or an outcome
the grader can't see (e.g. "filled instantly, price was way too conservative").
`/tune` reads this file, so be concrete: name the item, the run date, and the
reason.

Entry format:

```
## 2026-08-06 — Nature rune (run 08-06 14:00)
Won't work: the buy price is above what the item has traded at all day;
the recency weighting is chasing a spike.
```

---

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

A fresh-eyes agent reviewed `plans/model-calibration.md` and independently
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
resulting plan (`plans/model-calibration.md`) stays auditable.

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
