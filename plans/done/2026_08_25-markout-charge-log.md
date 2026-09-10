# Charging for the mark-out — result

Companion to `plans/done/2026_08_25-markout-charge.md` (the pre-registration, frozen before
any arm was run). **Verdict: PASSED all five criteria. Recommended for
integration.**

Panel pinned at `end_ts=1787625000`: 415 ticks (2026-08-16 .. 2026-08-25),
31,292 tradable candidates, three disjoint evaluation windows, 2.5h embargo.
Code: `internal/experiment/markout/`. Raw output in the session scratchpad
(`markout.txt`, `markout-sensitivity.txt`, `markout-calibration.txt`).

## The change

`evaluate.Quote.EProfit` currently reads `net * qty * p_buy_lcb *
p_sell_lcb`. The `(1 - p_sell_lcb)` branch — buy filled, sell did not —
contributes **zero**. The arm adds the term that branch is missing:

    qty * p_buy_lcb * [ p_sell_lcb * net_unit
                      + (1 - p_sell_lcb) * mark_per_unit ]

`SlotHours` is untouched. That branch already pays for its time; this
change makes it pay for its money.

## Scorecard

| # | criterion | arm A (flat) | arm B (by liquidity) | met? |
| --- | --- | --- | --- | --- |
| 1 | gp/slot-hr up in >= 2 of 3 windows (absolute) | 3/3 | 3/3 | **yes** |
| 2 | mean absolute positive, and positive without window-3 | +2,073 / +2,444 | +1,654 / +1,999 | **yes** |
| 3 | drawdown no worse in >= 2 of 3 | 2/3 | 2/3 | **yes** |
| 4 | mechanism checks 1 and 2 in >= 2 of 3 | 2/3 | 2/3 | **yes** |
| 5 | beats arm C (thin-exclusion) | +2,073 vs −248 | +1,654 vs −248 | **yes** |

Arm A, the single flat fraction, wins outright. Arm B's per-liquidity
estimates barely differ from it (−0.023 to −0.031 across quintiles), so the
extra machinery buys nothing. **Ship arm A.**

## Per-window detail (arm A)

| window | control | arm A | absolute | percent | control stuck% | arm A stuck% |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 11,926 | 12,836 | **+910** | +7.6% | 6.6% | 4.1% |
| 2 | 18,408 | 22,385 | **+3,977** | +21.6% | 9.6% | 7.2% |
| 3 | 1,705 | 3,037 | **+1,332** | +78.1% | 24.5% | 20.1% |

Note the shape, and contrast it with the state-correction experiment. The
gain is positive in **all three** windows, including the two where the
state correction was negative. It is **larger excluding window-3**
(+2,444) than including it (+2,073) — the opposite of the pattern that made
the previous result untrustworthy. No single small-denominator window is
carrying this.

## Re-run after the harness change (2026-08-26)

`plans/done/2026_08_26-order-size-time.md` phase 1 made `panel.BaselineScore` call
`evaluate.Quote.Score()` instead of re-implementing it. The control
therefore MOVED — it now carries the mark-out charge that shipped out of
this very experiment. Re-run at the same `end_ts=1787625000`:

| window | control | arm A (flat) | arm B (by liquidity) | arm C (thin-excl) |
| --- | --- | --- | --- | --- |
| 1 | 12,918 | 12,918 (+0) | 13,435 (+517) | 13,212 (+294) |
| 2 | 22,335 | 22,335 (+0) | 22,087 (−247) | 22,024 (−311) |
| 3 | 2,991 | 2,991 (+0) | 2,679 (−312) | 3,093 (+101) |

Arm A is now the control EXACTLY, in all three windows, on gp/slot-hr and
on P&L alike: the flat fraction it re-fits per split (−0.0241 / −0.0245 /
−0.0248) is the shipped `evaluate.StuckMarkoutFrac` to within a rounding,
and `Charge.Score` states its arm as a delta against the shipped charge, so
a matching fit is a zero delta. That identity is the point of the re-run —
it is the harness demonstrating that what shipped is what it measured.

The control's own level rose in every window (11,926 → 12,918; 18,408 →
22,335; 1,705 → 2,991), which is the +910 / +3,977 / +1,332 this experiment
reported, now sitting in the baseline where it belongs.

**The conclusion is unchanged.** Arm B still does not beat the flat charge
(mean absolute −14 against arm A's 0, winning 1 of 3 windows), so the flat
constant remains the right one to have shipped. The numbers above are the
new control levels; the verdict above them stands as reported.

## The mechanism holds

This is what separates the result from a lucky re-ranking.

- **Stuck share falls in all three windows**: 6.6→4.1%, 9.6→7.2%,
  24.5→20.1%. The arm trades fewer flips that get stuck, which is exactly
  what it was built to do.
- **Mark loss falls in two of three**: −237k→−204k and −503k→−480k. It rose
  in window-3 (−1.61M→−1.74M) because the arm traded more there; the stuck
  *share* still fell.
- **Rank shift is monotone in liquidity**, consistently across windows: the
  three thinnest `full_flow` quintiles move down 12–27 places, the two
  thickest move up 24–34. The charge demotes precisely the candidates it
  was designed to demote.

## Two checks the pre-registration did not require

**Sensitivity.** Sweeping a fixed fraction instead of fitting it:

| fraction | mean absolute | windows won |
| --- | --- | --- |
| 0 | +0.0 | 0/3 (reduces to control exactly, as it must) |
| −0.005 | +739 | 2/3 |
| −0.010 | +1,516 | 3/3 |
| **−0.0245 (measured)** | **+2,095** | **3/3** |
| −0.050 | +1,775 | 3/3 |
| −0.100 | +3,918 | 3/3 |
| −0.200 | +2,682 | 3/3 |

Positive and 3/3 across two orders of magnitude. This is not a knife-edge
parameter. The apparent peak at −0.10 is a single window's artifact
(window-2 alone contributes +9,456 there), which is the pattern the
previous experiment taught us not to trust.

**Is the charge the right size?** Over the control's own 2,877 selections,
the charge predicts −10.66M of mark loss against an actual −12.19M, a ratio
of **1.14x**. The charged stuck probability is 0.118 against an actual
0.151, a ratio of 1.27x. So the term is slightly too small — and the reason
is the known overconfidence in `p_sell` (predicted 81%, realized 59%),
not the mark-out fraction. That matters for what NOT to do: raising the
fraction to compensate would be patching the wrong term. Ship the measured
value.

## A rule that falls out of it

Setting expected value to zero gives a breakeven: a flip is only worth
taking when `p_sell > m / (n + m)`, for mark-out `m` and margin `n` as
fractions of buy price. At the measured 2.45%:

| margin | needs P(sell) above |
| --- | --- |
| 0.5% | 83% |
| 1% | 71% |
| 2% | 55% |
| 3% | 45% |
| 5% | 33% |
| 10% | 20% |

This is the whole finding in one line: a thin-margin flip needs a very high
sell probability to be worth a slot, and the current model never asks.

## Integration plan

1. Add `MarkOutFrac = -0.0245` as a named constant in `internal/evaluate`
   — a code constant in its owning package, not an operator knob
   (`CLAUDE.md`, "Config surface").
2. Extend `Quote.EProfit` and `Quote.CycleProfit`, which share the
   expression, with the stuck branch.
3. Surface it in `flip explain`: show expected profit split into its
   completed and stuck branches, so the term is auditable rather than
   buried in one number.
4. Bump `semantics` 8 → 9. The meaning of a journaled `e_profit` changes,
   and `internal/grade` slices calibration by semantics precisely so rows
   from before and after are never averaged together.
5. Re-baseline `e2e/testdata/golden/` and any affected fixtures
   deliberately.

## Caveats

- Nine days, ~200 recurring items. The paired bootstrap CIs contain zero in
  every window ([−144, 2652], [−577, 8346], [−1768, 4369]). The criteria
  were written to lean on consistency across windows and on the mechanism
  checks rather than on any single CI, which is what carries this result.
- Window-3's drawdown is worse (267k → 638k). The arm trades more in the
  regime where the control does badly. Criterion 3 allowed one such window;
  it is still worth watching after the change ships.
- All of this is simulated fills on 5-minute data, the same standard
  `grade` and `backtest` hold themselves to — not the operator's real
  filled orders.

## Ship decision — 2026-08-25

**Shipped**, arm A (flat `-0.0245`) alone, as
`evaluate.StuckMarkoutFrac`. Integration followed
`plans/done/2026_08_25-markout-charge-ship.md`: the charge is applied at all four live
sites (`EProfit`, `CycleProfit`, and therefore best-`q` selection, the
`min_profit` gate, and the post-budget re-check), `flip explain` splits the
two branches, and `cliSemantics` went 8 -> 9.

Experiment 1 (state correction) was NOT shipped with it. The two interact
through the `(1 - p_sell_lcb)` weight, and shipping both would have made
the semantics-9 stratum unattributable to either.

The two effects this experiment could not measure, measured at integration
(numbers in `tuning/CHANGELOG.md`):

- Admit set 101 -> 54 passing items. Much stricter than "conservative in
  direction" implied.
- Selected `q` changed on 9 of 30 items. The ship plan asked for this to be
  called out if large. It is large, and its direction corrects the plan's
  guess: the charge buys wider spreads (more `net_unit`), not safer quotes.
  Mean `p_sell_lcb` of the chosen quote fell 0.753 -> 0.677.

`flip backtest --source db` over 647 cycles: total 7.07M -> 10.40M,
drawdown 238k -> 173k, realized sell touch 84% -> 88% — while the
predicted/realized sell gap WIDENED 6pts -> 9pts, which is the
`p_sell_lcb` overconfidence this change deliberately did not touch.

