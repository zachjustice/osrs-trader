# State-conditional probability correction — result

Companion to `plans/done/2026_08_25-state-correction.md` (the pre-registration, frozen
before fitting). **Verdict: FAILED the pre-registered criteria. The
correction was not integrated.**

All numbers below come from a panel pinned at `end_ts=1787625000`: 415
ticks (2026-08-16 .. 2026-08-25), 33,655 candidates, 31,292 of them
tradable and labelled. Code: `internal/experiment/statecorr/`, driven by
the env-gated tests there. Raw output in the session scratchpad
(`results.txt`, `segments.txt`, `exclusion.txt`).

> **Pinning matters, and an earlier unpinned run of this experiment was
> wrong because of it.** `market.db` and `journal.db` are both live: a
> collector appends 5m buckets and the web scheduler journals runs
> continuously. An unpinned panel therefore differs between builds at the
> recent end — newly arrived buckets flip still-uncovered candidates from
> unlabelled to labelled and shift the newest evaluation window. Two builds
> an hour apart moved the window-3 control by 9% and flipped the primary
> metric's sign in two of three windows. `LoadTicks`/`Build` now require an
> explicit `end_ts`, and any two numbers compared against each other must
> come from the same one.

## Scorecard

| # | criterion | window-1 | window-2 | window-3 | met? |
| --- | --- | --- | --- | --- | --- |
| 1 | gp/slot-hr at least +5% | **−8.7%** | **−3.1%** | +137.5% | **no, 1/3** |
| 2 | drawdown no worse | 0 vs 0 | **+0.6%** | **+13.9%** | **no, 1/3** |
| 3 | calibration improves, buy and sell | yes | yes | yes | yes, 3/3 |
| 4 | neither segment loses >2% | +14.1% | **−50.8%** | **−2.1%** | **no, 1/3** |
| 5 | holds in >= 2 independent windows | — | — | — | **no** |

Four of five criteria fail. The correction is not merely unproven, its
effect on realized gp/slot-hr is **negative in two of three windows**.

## What actually happened

**The calibration finding is the one real result.** It reproduced across
every window and across both panel builds:

| | control ECE | corrected ECE | control Brier | corrected Brier |
| --- | --- | --- | --- | --- |
| buy | 0.137 – 0.154 | 0.053 – 0.066 | 0.189 – 0.210 | 0.157 – 0.168 |
| sell | 0.233 – 0.327 | 0.062 – 0.129 | 0.270 – 0.337 | 0.198 – 0.202 |

The control's top sell decile predicts ~0.98 and realizes 0.64 – 0.76. That
is the largest miscalibration in the model and it is not noise.

**The trading effect is noise.** The paired block bootstrap (resampled by
ITEM, since one item recurs across hundreds of overlapping 2.5h windows)
puts zero inside the 90% CI in all three windows: [−5260, +4675],
[−7021, +6575], [−1222, +5794]. The point estimates also changed sign
between two builds of the same panel. Better-calibrated probabilities did
not translate into better selection.

**Window-3 is doing all the work, and it is a regime, not an effect.** The
control's own gp/slot-hr across the three windows is 11,926 / 18,408 /
**1,705**. Window-3 is where the control performs terribly, and *every*
intervention tested looks excellent there and mediocre-to-bad elsewhere —
the correction (+137.5%), the ablation, and the unrelated thin-segment
exclusion (+53.0%) alike. That pattern says window-3 is a regime the
control handles badly, not that any of these changes works.

**The ablation separates the two effects.** Isotonic recalibration alone,
state features removed: +3.3% / −10.4% / −107.3%. It captures most of the
ECE gain and has a consistently worse Brier than the full model, so the
state features do carry information — it just does not convert into
gp/slot-hr.

## Where the money actually goes

Attribution over the whole panel, control arm, unrestricted selection
(2,877 trades, +11.83M, 5,791 gp/slot-hr):

| status | n | share | P&L | of which sold | of which marked |
| --- | --- | --- | --- | --- | --- |
| filled | 2,184 | 75.9% | +21.09M | +24.02M | −2.93M |
| buy_only | 433 | 15.1% | **−9.26M** | 0 | −9.26M |
| no_fill | 260 | 9.0% | 0 | 0 | 0 |

**Stuck inventory is the whole loss.** `buy_only` rows are 15% of trades and
carry −9.26M, every gp of it mark-to-market. And the mark-out is
**one-sided**: the exit bid versus the buy price has median −2.33% with a
p90 of exactly +0.00%. A stuck position is essentially never marked above
cost. That is the signature of adverse selection — the buy fills precisely
when the price is on its way down, and then the sell cannot get away.

**Thin items cannot be sized.** Among *filled* rows, mean `bought/qty` is
0.940 overall but **0.324** in the low-volume/high-margin segment. `full_flow`
is overestimating fillable quantity by roughly 3x there. Those rows lose
money even when they complete (−263k over 120 trades under normal
selection), because the marked leftover swamps the sold P&L.

**The thin segment is a real drag, but removing it is not a fix.** Under
unrestricted selection it is 12.2% of trades at −4,957 gp/slot-hr. Excluding
it out-of-sample, on the same three windows and with cut points taken from
each window's training split, gives −8.5% / −3.5% / +53.0% — the same
window-3-only pattern, CIs straddling zero throughout. The segment loses
money, and dropping it does not reliably help, because the slots it frees
get filled with candidates that are not much better.

## Recommendation

Not "try a bigger model" — the pre-registration ruled that out and nothing
here argues against it. The evidence points elsewhere:

1. **Attack the mark-out, not the ranking.** −9.26M of stuck inventory
   marked at a one-sided −2.33% is the single largest loss channel, and
   neither `EProfit` nor `SlotHours` charges anything for it. A leg that
   fails to sell is currently priced as time, not as loss.
2. **`full_flow` is wrong for thin items**, by roughly 3x on the fill
   fraction. That is a measurable, self-contained bug in sizing with a clear
   test: predicted versus realized `bought/qty` by flow decile.
3. **Regime dominates everything.** The control swings 1,705 to 18,408
   gp/slot-hr across three adjacent windows. Until that is understood, any
   A/B on a nine-day panel is mostly measuring which regime the evaluation
   window landed in. This is the strongest argument for a longer panel
   before any further ranking work.
4. **The sell-side overconfidence is still worth fixing on its own terms**,
   as an estimator change rather than a re-ranking layer — but note the
   ablation: recalibrating alone made gp/slot-hr *worse* in two of three
   windows, so it cannot ship as a standalone tweak either.

## Retained artefacts

`internal/experiment/statecorr/` stayed in the tree as the evidence,
deliberately importable by nothing. Its numerics (Cholesky solve, PAV
isotonic, IRLS logistic, ridge, quantile bucketing) carried hermetic unit
tests that ran in the ordinary `go test ./internal/...` suite; the drivers
that touch the operator's real databases were gated on `STATECORR_OUT` and
required an explicit `STATECORR_END_TS`.

**Deleted 2026-08-26** (`plans/done/2026_08_26-order-size-time.md`, phase 1). The package
recovered the control's effective hold time by inverting `evaluate.quoteAt`'s
slot-hours expression algebraically, hardcoded to that expression's exact
shape. Phase 4 of the order-size work changes that shape, and the inversion
would have kept compiling while returning nonsense. Rewriting it against
`evaluate.Quote` is real work for a result nobody will revisit, so the CODE
went and this WRITING stayed — nothing above is edited, and the findings
below stand as reported.

Two things moved with it. `panel.WaitOrHorizon` was deleted (statecorr was
its only caller). The shared harness's env vars, named after this
experiment but belonging to `panel`, were renamed `STATECORR_OUT` ->
`PANEL_OUT` and `STATECORR_END_TS` -> `PANEL_END_TS`; the drivers read them
through `panel.Env()`, so any re-run of a surviving experiment needs the
new names.

## Incidental finding, FIXED: lookahead in `flip backtest --source db`

Found while building the extractor and fixed separately, in
`internal/backtest/replay.go`.

`replay` sliced the 1h series with `Timestamp < t0`, which admits the hour
bucket *containing* `t0`. Those buckets come from `aggregate1h` over the
item's entire 5m history, so that bucket is a rollup of data from both sides
of the decision point. Cycle starts advance by `horizon_hours` (1.5h) from a
5m-aligned origin and so are routinely not hour-aligned, meaning the
straddling bucket was routinely admitted. Verified with a price jumping 100
to 999 at 10:35: the 10:00 bucket visible at `t0`=10:30 carried VWAP 474.6.
It reached `ouHalfLife` and the `RoundTrip` starved-5m fallback.

Fixed by slicing on fully elapsed hours (`Timestamp + 3600 <= t0`), pinned by
`TestSliceCompletedHoursExcludesStraddlingBucket`. Live is unaffected: the
bucket containing "now" holds only data up to now, so there was never
anything to leak there — this was a replay-only defect in the evidence
pipeline.

Impact on real data (`--source db --end-ts 1787625000`): total 6,685,490 →
6,849,425, GP/cycle 10,595 → 10,854; drawdown and calibration percentages
unchanged. One fixture case (`custom_order_short_span`) re-baselined
deliberately via `TestRegenReplayCoreFixture` (gated on `REGEN=1`); the diff
is four values — two calibration percentages and one zero-P&L no-fill moving
cycle.
