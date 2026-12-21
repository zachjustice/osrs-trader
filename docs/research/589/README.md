# #589 decision for #521

**Keep the current strategy (`fea63004`).** No candidate qualified under
[the development selection rule in §5](https://github.com/zachjustice/quality-flipping-algorithm/issues/582#issuecomment-7654528709).
Both measured gains fell below the minimum. Five candidates remain untested,
so this decision leaves their relative performance open.

## Development selection

Of 42 scheduled paired runs in #585 and #586, two completed. Each covered both
replays and all 11 stress cases. The stopped queues left 18 runs without results
in #585 and 22 in #586.

| Candidate | Development evidence and decision |
|---|---|
| H1 joint paths | No result. Memory pressure forced the baseline run to stop. |
| H2 live reranking | No result. Same interruption as H1. |
| H3 feasible alternatives vs H2 | Never started before the queues stopped. |
| A1 2 h buy / 6 h sell, tier 480 | Failed gain size and capacity stress. |
| A2 6 h buy / 2 h sell, tier 480 | Baseline stopped on request before export. |
| A3a 1.5 h recency floor, tier 30 | Failed gain size. |
| A3b 1.5 h recency floor, tier 60 | Never started before the queues stopped. |

S0 is an unpaired timing diagnostic. The manual control is available in #583.
There is no completed zero-delay comparison. For all seven candidates the
queues stopped before the 5% and 20% fill, hourly, eight-hour and zero-delay
runs completed. The required low-fill and sparse-revisit signs remain unknown.

### Measured gains

Each arm starts each block with 8.5M gp and eight Slots. Rates divide total
after-tax sold profit by total occupied Slot-hours across d01–d11 (August 13
through October 25, 2026 UTC). Both pairs exceed the eight-block minimum.
The embargo excluded 56 of 444 decision times for A1 and 44 for A3a.
Intervals use 2,000 paired block resamples with seed 582.

Candidate minus same-tier control, in gp/slot-hr at four-hour revisits.
The first three columns use db-prefilter. Both cross-checks use 10% fill.

| Pair | 5% | 10% (90% interval) | 20% | db-top-volume | Excluding most influential item |
|---|---:|---:|---:|---:|---:|
| A1 | Unrun | +52 (−188 to +338) | Unrun | +669 | +144 |
| A3a | Unrun | +386 (+208 to +570) | Unrun | +399 | +246 |

The threshold is the greater of 500 and 10% of the absolute control rate.
Control rates were 1,814 and 1,410 respectively, so both needed +500.
A3a's positive interval still leaves its point estimate below that cutoff.
A1 earned 3,807,733 gp more sold profit while occupying 1,904 extra Slot-hours.
A3a earned 5,258,327 gp more over 1,236 extra Slot-hours.

### Primary baseline risks

Profits and terminal Holdings costs are in gp, summed across resets.
Valuation includes remaining Holdings marked at bid. All units had marks.

| Pair and arm | Sold profit | Valuation-inclusive profit | Holdings units | Holdings cost | Occupied / idle Slot-hours |
|---|---:|---:|---:|---:|---:|
| A1 control | 8,969,079 | 2,866,436 | 406,258 | 102,225,991 | 4,944 / 9,245 |
| A1 | 12,776,812 | 8,815,569 | 454,688 | 99,956,769 | 6,848 / 7,341 |
| A3a control | 11,114,618 | 6,996,315 | 531,367 | 91,934,335 | 7,884 / 6,305 |
| A3a | 16,372,945 | 13,376,488 | 443,900 | 68,457,983 | 9,120 / 5,069 |

| Arm | Capital (billion gp-hours) | Peak single-item spend share | Selected | No fill | Bounded | Unknown |
|---|---:|---:|---:|---:|---:|---:|
| A1 control | 16.14 | 99% | 543 | 39 | 2 | 1 |
| A1 | 16.28 | 44% | 702 | 51 | 4 | 1 |
| A3a control | 15.65 | 34% | 911 | 30 | 4 | 1 |
| A3a | 15.31 | 37% | 1,068 | 34 | 6 | 0 |

- **G1–G3** passed for both. Valuation-inclusive profit rose and terminal cost
  fell. Both candidates and their controls exceeded 2.125M gp in terminal
  Holdings cost in every block, so neither crossed that threshold alone.
  All four arms had zero losing trades, drawdown and undeparted Offers.
- **G4** compares whole-period valuation differences separately against −5%
  of starting gold. On db-prefilter, A1 passed 9/11. At 2M gp the differences
  were −583,512 with three Slots and −527,159 with eight, below −100,000.
  A3a passed 11/11. On db-top-volume A1 passed all cases, while A3a lost
  ground at 500k gp by 1,382,802 and 328,971 respectively, beyond 25,000.
- **G5** bounded evidence stayed below 1% in every primary arm (limit 25%).

## Held-out period

[Coverage](../587/README.md) passed for all eight blocks. With zero finalists,
[#582](https://github.com/zachjustice/quality-flipping-algorithm/issues/582) preserves October 26
through December 12 for a later plan. No final replay, 95% gain estimate,
Offer outcome analysis or check-in comparison was run. The player used live
control advice during that period and the candidates arose from October research.

The fill band remains unchecked on both sides. #587 counted nine eligible buys
(semantics 15, one passive and eight unknown) across nine item-days and two
weekly groups. All 19 sells lacked links. Neither side reaches ten clusters
under either scheme. These counts alone cannot validate the 5%–20% assumption.

## Audit trail

Under the private `data/research-521/` archive, consult `MANIFEST.md` for stops,
`manifests-585/` and `manifests-586/` for the schedule and logs, and
`reruns/586-{a1,a3a}-base/out/` for pinned manifests, exports and
`comparison.json`. The saved analysis Markdown predates completion.
Use the JSON directly. For each replay, inspect `temporal.replays[].summaries`
for pooled differences, sampling and concentration, `blocks[].control.economics`
and its variant counterpart for totals, and `replays[].scenarios` for stress.
