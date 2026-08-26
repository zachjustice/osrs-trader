# Method

How the data set was built, split and scored. This document describes
procedure only. It states what was done and why the procedure is shaped
that way; it does not report or interpret results.

## 1. What a "candidate" is

The engine runs on a schedule. Each run scores every tradeable item and
journals a shortlist. One **candidate** is one (run timestamp, item) pair:
a moment at which the engine considered a specific item.

The candidate set for these experiments is the set of pairs the engine
actually journaled. This is a **post-prefilter** set. The experiments can
therefore reorder items the engine admitted; they cannot admit items it
rejected. That bound is a property of the design and is not worked around.

Runs are included when they carry `semantics >= 6` and at least 8
candidates. `semantics` is the engine's version counter for what a
journaled column *means*; it is bumped whenever a rewrite changes how a
stored value is computed. Runs below 6 average 5 to 10 candidates, too few
to support a top-8 selection.

## 2. Rebuilding the market as of each moment

For each candidate, the harness:

1. Loads that item's 5-minute price history from `data/market.db`.
2. Slices it to `[tick - 24h, tick - 5min]` — the engine's 24-hour
   estimation window, ending one bucket **before** the decision moment.
3. Slices the hourly rollup to hours that had **fully elapsed** by the
   tick (`bucket_start + 3600 <= tick`).
4. Calls the unmodified `evaluate.Evaluate` on those slices to recompute
   the control's quote.
5. Extracts the state features from the same slices.
6. Derives the outcome from buckets **after** the tick.

Step 3 is not the obvious rule. An hourly bucket is a rollup across its
whole hour, so the bucket containing the tick summarises prices from both
sides of it. Admitting it would let the evaluator see part of the future it
is being asked to predict. (The same defect was found and fixed in the
shipped `flip backtest --source db` during this work; see
`internal/backtest/replay.go`.)

## 3. Why the control is recomputed, not read

`journal.db` stores the `p_buy` and `p_sell` the engine recorded at the
time. Those columns are **not** used. They span semantics 1 through 8 and
do not mean the same thing across that range, so pooling them would
manufacture a miscalibration that is an artifact of version history rather
than a property of the model.

Instead the control's quote is recomputed at every tick by calling the
current `evaluate.Evaluate`. Both arms therefore see one consistent
baseline definition, and the journal supplies only the (run, item) pairs.

## 4. Labels

Outcomes come from `estimators.SimulateFlip` over
`[tick, tick + horizon + sell_window]` — the same fill simulation the
engine's own `evaluate`, `backtest` and `grade` use. Using the identical
function for scoring and for checking is what stops "what we predicted" and
"what we compare it against" from drifting apart.

Recorded per candidate:

- `y_buy` — the buy price was touched within the 1.5h buy window.
- `y_sell` — the sell price was touched within its 1h window, **given** the
  buy was touched. Undefined otherwise, and excluded from sell-side
  statistics rather than counted as a failure.
- `t_buy_h` — hours from the tick to the buy touch.
- `pnl`, split into `sold_pnl` (units actually sold at the quoted price)
  and `mark_pnl` (leftover inventory valued at the last observed bid, after
  tax). The split distinguishes a flip that completed at a bad price from
  one that never completed.

A candidate whose 5-minute coverage over the outcome span is below 0.5 is
left unlabelled rather than scored on gaps. `coverage` and `labelled` are
both in the exported data so this filter can be inspected or changed.

These are simulated fills against real 5-minute market data. They are not
the operator's actual filled orders. Both arms are judged by the same
simulation.

## 5. Pinning

`data/market.db` and `data/journal.db` are **live**. A collector appends
5-minute buckets and the web scheduler journals runs continuously, while an
analysis is running.

An unpinned panel is therefore not reproducible: newly arrived buckets flip
still-uncovered candidates from unlabelled to labelled and shift the newest
evaluation window. During this work, two builds an hour apart moved a
control result by 9% and reversed an experiment's primary metric in two of
three windows.

Both `LoadTicks` and `Build` require an explicit `end_ts`, and only ticks
whose entire outcome window closed at or before it are admitted. **Any two
numbers compared against each other must come from the same `end_ts`.**
Every result in `data/` uses `end_ts = 1787625000`.

## 6. Splits

Expanding-origin, time-ordered, never allowing a later tick into training.

For each extent in 0.6, 0.8, 1.0: take the first that fraction of ticks and
divide it 60% train / 20% tune / 20% evaluation.

The three evaluation windows produced this way are **disjoint** — they
cover the [0.48, 0.60), [0.64, 0.80) and [0.80, 1.00) fractions of the
panel — so "holds across independent windows" is a real check rather than
three looks at overlapping data.

**Embargo.** A gap of `horizon + sell_window` = 2.5h is dropped at each
split boundary. Every label spans 2.5h forward while ticks are 5 to 60
minutes apart, so adjacent ticks are labelled from overlapping market data.
Without the embargo, training rows would carry the evaluation period's
outcomes.

Anything estimated from data — quantile cut points, segment boundaries,
model coefficients, the mark-out fraction — is estimated on the **training**
split of its own window and applied unchanged thereafter. Hyperparameters
are selected on the **tune** split. The evaluation split is scored once,
after the model is frozen.

## 7. Simulating an arm

At each evaluation tick, for each arm:

1. Score every candidate at that tick with the arm's ranking function.
2. Sort descending.
3. Fill up to `n_slots` (8) in rank order against a shared gold budget
   (8,500,000), skipping any candidate whose full cost exceeds the
   remaining budget.

This mirrors the engine's own backtest selection: same slot cap, same
budget rule, same skip-and-continue behaviour. Every arm sees the same
candidates, the same budget and the same simulator; only the ranking
function differs.

**Slot-hours are measured, not predicted.** A selected candidate is charged
the time it actually occupied: the buy leg until it filled, or the whole
horizon if it never did, then the sell leg until it filled, or the whole
sell window if it never did. A buy that never fills is charged no sell leg.
Both arms are charged on identical terms.

## 8. Metrics

- **Realized gp/slot-hr** — total P&L divided by total measured slot-hours.
  Reported as an **absolute difference** from control, and as a percentage.
  The absolute figure is primary. When a control window earns little, a
  modest absolute gain becomes a large percentage: across the three windows
  here, averaging the percentages and averaging the absolute differences
  gave answers that differed by roughly eighteen-fold.
- **Total P&L** and **maximum drawdown** over the cumulative per-tick P&L.
- **Calibration** — predicted versus realized frequency across ten
  probability deciles, summarised as expected calibration error (ECE) and
  cross-checked with the Brier score. ECE alone can be satisfied by a model
  that is right on average within each bin while carrying no information;
  Brier cannot.
- **Paired block bootstrap** — 2,000 resamples **by item**, not by trade.
  One item recurs across hundreds of overlapping ticks, so trade-level
  resampling would treat a single item's good week as hundreds of
  independent successes and report an interval several times too narrow.
- **Segments** — high-volume/low-margin and low-volume/high-margin, split
  at the training-split medians of `full_flow` and margin.

## 9. Experiment 1 specifics

Four heads were fit: buy fill, conditional sell fill, buy wait, and
round-trip P&L. Each probability head is isotonic regression on the
baseline probability, then L2-penalised logistic regression on the
isotonic output plus bucketed state features. Continuous features are cut
into quantile bins with a dedicated bin for missing values, because "no
recent asks traded" is a real and distinct market state rather than an
average one.

Thirteen features were used: quote distance on each side (a z-score of the
quote against a recent VWAP, scaled by realized volatility, signed so that
positive means "inside the market" on both sides), mid-price change over
15/30/60 minutes, 6-hour realized volatility per side, 1-hour traded volume
per side and their imbalance, the baseline's own touch rate and median
time-to-touch, and the recent spread. `item_id` is used only as a grouping
key for segments and the bootstrap; with ~200 items and 415 ticks, an
item-level effect would memorise the panel.

Hyperparameters swept on the tune split: bucket count in {4, 5, 6}, ridge
strength in {0.1, 1, 10, 100}. Selection was on mean log-loss across the
two probability heads.

An **ablation** was also run: the isotonic stage alone, with all state
features removed, to separate "the baseline probability is mis-levelled"
from "the market state carries extra information".

## 10. Experiment 2 specifics

The engine's expected profit is
`net_unit * qty * p_buy_lcb * p_sell_lcb`. The branch where the buy fills
and the sell does not contributes zero. The arm adds a term for it:

```
qty * p_buy_lcb * [ p_sell_lcb * net_unit + (1 - p_sell_lcb) * mark_per_unit ]
```

`mark_per_unit` is negative and is estimated on training rows only, as the
median of `mark_pnl / bought / buy_price` over rows whose buy filled and
sell did not. The slot-hours expression is **not** changed: that branch
already pays for its time, and the experiment tests adding the missing
money only.

`p_sell_lcb` (the Wilson lower bound) rather than the point estimate,
matching the engine's own convention that a leg is never charged at one
probability and paid at another.

Arms:

- **A, flat** — one fraction for all items.
- **B, by liquidity** — one fraction per `full_flow` quintile, with edges
  and values both from the training split. A quintile with fewer than 20
  stuck training rows falls back to the global training median.
- **C, thin-exclusion** — not a mark-out arm. It is the blunt rule "do not
  trade low-flow, high-margin candidates", included as a falsification
  check: the charge demotes roughly the same population, so if the blunt
  rule performs as well, the mark-out framing explains nothing that
  simple avoidance does not.

**Mechanism checks** were declared alongside the outcome metrics, on the
reasoning that a ranking change can improve a P&L metric by chance but
cannot fake having demoted the trades it was built to demote:

1. the share of selected trades that end stuck,
2. the total mark-to-market loss on selected trades,
3. mean rank change by `full_flow` quintile.

Two checks were added after the pre-registration and are labelled as such
in the raw output: a **sensitivity sweep** over fixed charge fractions
(instead of fitted ones), and a **calibration check** comparing the total
charge the arm levies against the mark loss that actually occurred.
