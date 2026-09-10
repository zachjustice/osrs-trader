# State-conditional probability correction — pre-registration

Status: **frozen before fitting.** Written 2026-08-24, before any model was
fit. Nothing below may be edited once the first fit runs; results go in
`plans/done/2026_08_25-state-correction-log.md`, not here.

## Hypothesis

The current model prices a quote at a VWAP-style cleaned level (`cleanLevel`
over the q-grid) and estimates fill probability from how often that level was
historically touched. It does not condition on **where the market is standing
at the moment the quote is made**. Two quotes with the same historical touch
rate can face very different odds if one is placed into a market that has just
run away from the level and the other into a market sitting on top of it.

The claim under test: a small, state-conditional correction applied on top of
the existing probabilities improves realized `gp/slot-hr`, without replacing
the level model.

This is a **correction, not a replacement.** `cleanLevel` and the q-grid stay
exactly as they are. Only the probabilities that feed `EProfit` and
`SlotHours` are adjusted.

### Why there is reason to think there is headroom

`flip grade` over the current semantics (8), 19,446 scored suggestions:

| quantity | predicted | realized |
| --- | --- | --- |
| P(buy) | 88% | 77% |
| P(sell \| buy) | 81% | 56% |
| expected vs realized profit | +1,141M | −5,077M |

The conditional sell probability is overestimated by 25 points. That is the
largest single miscalibration in the model and the primary target here.

Note the realized-profit line: the control is not merely miscalibrated, it is
**losing money in replay**. A 5% relative improvement over a negative baseline
is a weak bar in absolute terms, so absolute P&L is reported alongside the
relative primary metric and is part of the written conclusion even though the
user's pass/fail criteria are relative.

## Control

Unmodified `evaluate.Evaluate` at the current commit, called on exactly the
same reconstructed market state as the experiment arm. The control is
recomputed, never read from the journal's stored `p_buy`/`p_sell` columns —
those rows span semantics 1 through 8 and their columns do not mean the same
thing across that range (`internal/grade` doc comment).

## Data and candidate set

**Candidates.** The journaled `(run_id, item_id)` pairs in `data/journal.db`.
This is the set the strategy actually proposed, so re-ranking within it is the
honest question. It is a *post-prefilter* set: this experiment can reorder
admitted items, it cannot admit new ones. That limit is acknowledged, not
worked around.

**Window.** Runs with semantics >= 6 and at least 8 candidates, i.e.
2026-08-16 through 2026-08-25 — 437 ticks. Earlier runs average 5–10
candidates per tick, too thin to support a top-8 selection, and are excluded.

**Market data.** `data/market.db` `five_minute`, which covers 2026-07-15
onward — a full 24h `LookbackHours` is available for every tick in the window.

**Leakage rule.** Every feature is computed from buckets with `ts <= run_id`
only. Labels come from `ts > run_id`. This is enforced in the extractor by
slicing the series before it is ever handed to a feature function, not by
convention.

## Features

All computed at `run_id` from the reconstructed 5m series. `bidVol_t` /
`askVol_t` are the low/high-price volumes.

1. **Quote distance (buy).** `(buy − VWAP_bid_60m) / σ_bid_6h`.
   **Quote distance (sell).** `(VWAP_ask_60m − sell) / σ_ask_6h` — the mirror
   form, so a positive value means "inside the market" on both sides.
2. **Recent price change.** Log change in mid over 15m, 30m, 60m.
3. **Realized volatility, 6h.** Standard deviation of 5m log returns of the
   bid and of the ask, separately, over the trailing 6h.
4. **Volume and imbalance.** Trailing-60m summed `bidVol`, summed `askVol`,
   and `(bidVol − askVol) / (bidVol + askVol)`.
5. **Touch behaviour.** `TouchStats` touch rate at the quoted level and its
   median time-to-touch, both already computed by the baseline.
6. **Baseline and identity.** Baseline `p_buy`, baseline `p_sell|buy`, buy
   price, `net_unit / buy` (margin as a fraction), `full_flow`, `item_id`.

`item_id` enters only as a grouping key for segment reporting and for the
block bootstrap. It is **not** a model input — with ~200 items and 437 ticks
an item-level effect would memorise the panel.

## Labels

Derived by `estimators.SimulateFlip` over `[run_id, run_id + horizon +
sell_window]`, the same canonical fill event `evaluate`, `backtest` and
`grade` all use. A candidate whose 5m coverage over that span is below
`grade.MinCoverage` (0.5) is dropped, not scored on holes.

- `y_buy` — the buy touched within the 1.5h horizon.
- `y_sell` — the sell touched within its 1h window, **conditional on the buy
  having touched**; undefined and excluded otherwise.
- `t_buy` — hours from `run_id` to the buy touch, on buy-filled rows.
- `pnl` — realized round-trip P&L via `backtest.applyPnL`, including the
  mark-to-market exit on a stuck `buy_only` leg.

These labels are simulated fills on real 5-minute data, not the operator's
actual filled orders. That is the same standard `grade` and `backtest` already
hold themselves to, and both arms are judged by it identically.

## Models

Four heads, each deliberately small:

| head | target | form |
| --- | --- | --- |
| buy fill | `y_buy` | isotonic on baseline `p_buy`, then L2 logistic on (isotonic output, bucketed state features) |
| sell fill | `y_sell` | same shape, on baseline `p_sell` |
| buy wait | `t_buy` | bucketed-feature linear model with L2 |
| outcome | `pnl` | bucketed-feature linear model with L2 |

Continuous features are bucketed into quintiles computed **on the training
split only**, then one-hot encoded. Logistic regression is fit by IRLS with a
ridge penalty; isotonic by pool-adjacent-violators. All hand-written in Go —
`CLAUDE.md` forbids adding a dependency to avoid writing numerics, and Python
here has no numpy/sklearn regardless. Fitting in the language that will ship
the correction also removes the port-drift risk.

No price-direction forecast. No model larger than this is fit at any stage; if
the small model fails, the answer is "it fails", not "try a bigger one".

## Validation protocol

Expanding time-series validation, never allowing a future tick into training:

1. Train on the earliest 60% of ticks.
2. Tune hyperparameters (ridge strength, bucket count) on the next 20%.
3. **Freeze.** No further fitting or selection.
4. Evaluate on the newest 20%.
5. Repeat with rolling origins, so at least two **disjoint** evaluation
   windows are produced.

**Embargo.** A gap of `horizon + sell_window` = 2.5h is dropped between each
split boundary. Ticks are 5–60 minutes apart and every label spans 2.5h, so
adjacent ticks share outcome data; without the embargo the training set would
contain the evaluation set's future.

**Simulation at each evaluation tick.** Score the entire journaled candidate
set for that tick, rank by predicted `gp/slot-hr`, take the top 8, and settle
them under the identical capital and slot rules the control runs under
(`n_slots: 8`, `available_gold: 8,500,000`, iterated in the same order,
skipping any candidate whose cost exceeds the remaining budget). Both arms see
the same candidates, the same budget, and the same simulator.

## Metrics

- **Realized `gp/slot-hr`** — primary.
- Total P&L and maximum drawdown over the cumulative per-tick P&L.
- Calibration by probability decile, for buy and for conditional sell.
- Partial-fill rate and time-to-fill.
- Candidate overlap and rank change between arms.

**Segments** (both required, split at the training-set median):

- **High-volume / low-margin** — `full_flow` above median, margin below.
- **Low-volume / high-margin** — `full_flow` below median, margin above.

## Success criteria — frozen

The correction ships only if **all five** hold:

1. Out-of-sample realized `gp/slot-hr` is at least **5% higher** than control.
2. Maximum drawdown is **no worse** than control.
3. Calibration error improves on **both** the buy and the conditional sell
   probability. Measured as expected calibration error over the ten
   probability deciles, and cross-checked with the Brier score; both must move
   the right way for the criterion to count as met.
4. Neither liquidity segment loses more than **2%** `gp/slot-hr`.
5. Every one of the above holds in **at least two independent (disjoint) time
   windows**.

A paired block bootstrap, resampling by item, is reported alongside the
primary metric so the size of the noise is visible. It is **context, not a
sixth gate** — the criteria above are exactly the five that were requested,
and the decision is made on them.

## Decision rule

**Pass** — integrate the correction inside `Evaluate`, behind the seam idiom
this codebase already uses for experiments (`EvaluateRelativeTouch` /
`--relative-touch`), and make `flip explain` show, for each side: the baseline
probability, the state feature values, the correction factor, and the final
corrected probability. Bump `semantics`, since the meaning of a journaled
`p_buy`/`p_sell` column would change.

**Fail** — keep the current VWAP-level model, discard the correction, and
record the negative result in `tuning/CHANGELOG.md`. A negative result that
closes off a plausible direction is a real outcome and is written up as one.
