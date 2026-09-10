# Charging for the mark-out — pre-registration

Status: **frozen before fitting.** Written 2026-08-25, before any arm was
run. Nothing below may be edited once the first result exists; results go
in `plans/done/2026_08_25-markout-charge-log.md`.

## The defect

`evaluate.Quote.EProfit` is:

    net_unit * qty * p_buy_lcb * p_sell_lcb

Read the branches. With probability `p_sell_lcb` the flip completes and
earns `net_unit`. With probability `(1 - p_sell_lcb)` the buy filled, the
sell did not, and the term contributes **zero**.

Zero is wrong. A stuck position is not worth nothing, it is worth *less
than you paid*. `SlotHours` charges that branch for its time — the
`(1 - p_sell_lcb) * sell_window` term — but nothing anywhere charges it for
money.

The panel says how much money, over 2,877 control-selected trades:

| status | n | share | P&L |
| --- | --- | --- | --- |
| filled | 2,184 | 75.9% | +21.09M |
| **buy_only** | 433 | **15.1%** | **−9.26M** |
| no_fill | 260 | 9.0% | 0 |

And the loss is one-sided. Exit bid versus buy price on stuck rows: median
**−2.33%**, p10 −4.85%, **p90 exactly +0.00%**. A stuck position is
essentially never marked above cost.

That one-sidedness is the real finding. If stuck positions were marked
symmetrically — sometimes up, sometimes down — this would be noise worth
ignoring. Instead it is adverse selection: the passive buy fills precisely
when the price is on its way down, and the sell then cannot get away at the
quoted level. A model that prices the buy fill as good news is
systematically wrong about the cases where it fills for a bad reason.

## Hypothesis

Adding the missing branch to `EProfit` improves realized gp/slot-hr, by
demoting candidates whose expected profit is currently overstated by an
uncharged loss.

This is a correction to an omitted term, not a new model. Nothing about
`cleanLevel`, the q-grid, sizing, or the probability estimates changes.

## The change under test

    E[profit] = qty * p_buy_lcb * [ p_sell_lcb * net_unit
                                  + (1 - p_sell_lcb) * mark_per_unit ]

where `mark_per_unit` is negative. The existing expression is the first
term alone.

`p_sell_lcb`, not `p_sell`, deliberately: `quoteAt` already uses the LCB in
both the numerator and the slot cost so "a leg is never charged at one
probability and paid at another". Using the LCB here also makes the charge
*larger* when evidence is thin, which is the conservative direction.

## Arms

Every arm is scored, ranked and settled by the same simulator as the
control, under the same slots and gold.

- **control** — unmodified `BaselineScore`.
- **A, flat** — one `mark_per_unit` fraction for every item, the median
  stuck mark-out estimated on the training split.
- **B, by liquidity** — `mark_per_unit` per `full_flow` quintile, quintile
  edges and values both estimated on the training split. Tests whether the
  mark-out is worse for thin items, as the segment attribution suggests.
- **C, thin-exclusion** — not a mark-out arm at all: the already-measured
  "drop low-flow, high-margin candidates" rule.

C is the honest falsification check. The mark-out charge will demote thin,
low-`p_sell` items, which is roughly what C does bluntly. If A and B do no
better than C, then the finding is "avoid thin items", which was already
tested and did **not** reliably help — and the mark-out framing adds
nothing. Reporting C beside A and B is what keeps this experiment from
claiming credit for a result it did not earn.

## Estimating mark_per_unit without leakage

On training rows only, and only rows whose status is `buy_only`:

    mark_frac = mark_pnl / bought / buy_price

Take the median. Arm B takes the median within each `full_flow` quintile,
with edges from the training split. Any quintile with fewer than 20 stuck
rows falls back to the global training median rather than fitting a value
on almost nothing.

## Validation protocol

Identical to `plans/done/2026_08_25-state-correction.md`, so the two experiments are
directly comparable and neither is graded more leniently:

- Panel pinned at `end_ts = 1787625000`. Both databases are live; an
  unpinned panel is not reproducible.
- Expanding origins at extents 0.6 / 0.8 / 1.0, each split 60/20/20 into
  train / tune / evaluation, producing three **disjoint** evaluation
  windows.
- A 2.5h embargo (`horizon + sell_window`) between splits, because every
  label spans 2.5h forward while ticks are 5–60 minutes apart.
- At each evaluation tick: score the whole candidate set, rank, take the
  top 8, settle against the shared gold budget.

## Metrics

**Report the ABSOLUTE gp/slot-hr difference first, and the percentage
second.** This is a rule learned from the previous experiment, where
averaging the three windows' percentages said +42% and averaging their
absolute differences said +2.3%. The disagreement was entirely a small
denominator in one window. Percentages alone are not a safe summary when
the control's own level swings from 1,705 to 18,408 across windows.

Primary: realized gp/slot-hr, absolute and percentage.

Also: total P&L, maximum drawdown, paired block bootstrap by item, trade
count, and the buy/sell fill rates.

## Mechanism checks

These are the reason this experiment is worth more than the last one. A
ranking change can improve gp/slot-hr by luck; it cannot fake its own
mechanism. If the charge works *for the stated reason*, then versus the
control:

1. The **buy_only share of selected trades falls** (from 15.1%).
2. The **total mark-to-market loss on selected trades falls** (from
   −9.26M).
3. Candidates whose predicted mark-out is worst are **demoted** — mean rank
   change is negative for the highest-charge quintile.

A gp/slot-hr gain with none of these three moving is not this mechanism
working. It would be a coincidence, and it is reported as one.

## Success criteria — frozen

Ship the charge only if **all** hold:

1. Realized gp/slot-hr is higher than control in **at least 2 of the 3**
   evaluation windows, measured on the **absolute** difference.
2. The mean absolute gp/slot-hr difference across the three windows is
   **positive**, and positive with window-3 excluded — so a single
   small-denominator window cannot carry the verdict on its own.
3. Maximum drawdown is **no worse** in at least 2 of 3 windows.
4. Mechanism checks 1 and 2 both hold in **at least 2 of 3** windows.
5. Arms A or B beat **arm C** on mean absolute gp/slot-hr. If the blunt
   thin-exclusion rule does as well, the mark-out framing has earned
   nothing.

The bootstrap CI is reported as context, not as a gate — with three
windows and ~200 recurring items it will be wide, and the previous
experiment established that it will usually contain zero.

## Decision rule

**Pass** — implement the charge in `evaluate.Quote.EProfit` (and
`CycleProfit`, which shares the expression), with `mark_per_unit` as a
named constant in `internal/evaluate` per the "Config surface" rule, never
an operator knob. Surface the term in `flip explain` so the check table
shows expected profit split into its completed and stuck branches. Bump
`semantics`, since the meaning of a journaled `e_profit` changes.

**Fail** — leave `EProfit` alone and record the negative result. Note in
advance: a failure here is *informative*, because the −9.26M is real and
measured. If charging for it correctly does not help, then the loss is not
avoidable by ranking, and the next place to look is sizing or the sell
level rather than the objective function.
