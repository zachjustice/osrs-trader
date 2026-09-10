# Shipped-tier diagonal sweep evidence

The four measurement prerequisites in `plans/done/2026_08_30-sweep-pinned-span.md`,
`plans/done/2026_08_30-sweep-slot-accounting.md`, `plans/done/2026_08_30-sweep-admission.md`, and
`plans/done/2026_08_30-sweep-recency-half-life.md` were complete before this measurement. This
log records the preliminary shipped-tier diagonal sweep over every shipped
tier, where the production surface enforces `H=S`. It is not the completed
independent buy/sell sweep. No strategy constant, estimator, tier, or default
changed.

## Method

The binary was built from `8faf97136c04380a9aedef3e7e0b9f9fb3264811` and
replayed `data/market.db`, whose derived coverage was
`1785972300..1788314700` (2026-08-05 19:25 through 2026-09-01 22:05 EDT),
99.96% complete. Every causal arm used:

```sh
bin/flip backtest --source db --universe prefilter --top-n 200 \
  --horizon TIER --start-ts START --end-ts END \
  --last-decision-ts LAST --json
```

The two decision spans are equal-length and disjoint. The eight-hour gap is
the widest arm's complete 4h-buy + 4h-sell outcome span. Each `--end-ts`
leaves another one hour of slack after that outcome closes.

| span | `--start-ts` | `--last-decision-ts` | `--end-ts` | decision hours | admission epochs | union | schedule SHA-256 |
|---|---:|---:|---:|---:|---:|---:|---|
| 1 | 1786591500 | 1787412300 | 1787444700 | 228 | 229 | 260 | `d196214e8db73b3dd6f3f5e97744ff9154ab3ceecdbc9d8c9404fcc0aa88e561` |
| 2 | 1787441100 | 1788261900 | 1788294300 | 228 | 229 | 265 | `9e53c7e3e10598be786026a95a4eb3dbe3de3ee9bffeccf5b695020d42bc18eb` |

Within each span all four arms emitted the exact same start, decision cap,
admission epoch range, admission hash, and union size. Every epoch admitted
exactly 200 items, so `--top-n 200` reproduced the complete shipped prefilter
cap rather than cutting it further. The grids contained 913 / 457 / 115 / 58
cycles for tiers 30 / 60 / 240 / 480. Their last grid point equalled the
pinned cap exactly, and each arm's outcome stayed inside the common
`--end-ts`.

## Causal-admission result

`gp/slot-hr` is the primary outcome. The pooled value is pooled P&L divided
by pooled realized slot-hours, not the average of the two span rates.

| tier (minutes) | span 1 gp/slot-hr | span 2 gp/slot-hr | pooled gp/slot-hr | pooled P&L | pooled slot-h |
|---:|---:|---:|---:|---:|---:|
| 30 | 1,584 | 2,258 | 1,940 | 8,644,739 | 4,456.8 |
| 60 | 4,714 | 5,190 | 4,961 | 19,226,041 | 3,875.2 |
| 240 | 16,437 | **17,923** | 17,188 | 28,080,174 | 1,633.7 |
| 480 | **18,837** | 16,633 | **17,719** | 22,662,424 | 1,279.0 |

The tier order was `480 > 240 > 60 > 30` in span 1 and
`240 > 480 > 60 > 30` in span 2. The 480 arm beat 240 by 14.6% in span 1;
240 beat 480 by 7.8% in span 2. Pooling returns
`480 > 240 > 60 > 30`, but 480's pooled lead over 240 is only 3.1%.

The short tiers were not close. The pooled 240 and 480 rates were 8.9x and
9.1x the 30-minute rate. This is consistent with the retained
window/recency-half-life coupling: the short tiers' small effective sample
and Wilson haircut remain part of what a tier means.

## Did causal admission change the ranking?

Yes in one of the two disjoint spans, but not in the pooled result. Matched
`--universe top-volume --top-n 200` controls used the identical timestamp
triples:

| tier (minutes) | control span 1 | control span 2 | control pooled | causal pooled |
|---:|---:|---:|---:|---:|
| 30 | 2,241 | 2,313 | 2,278 | 1,940 |
| 60 | 4,554 | 5,585 | 5,087 | 4,961 |
| 240 | 14,158 | 19,869 | 16,974 | 17,188 |
| 480 | 17,241 | 20,608 | 18,887 | 17,719 |

Both control spans rank `480 > 240 > 60 > 30`. Causal admission preserves
that order in span 1 and swaps 240/480 in span 2. The pooled order remains
`480 > 240 > 60 > 30` under both universes. Admission therefore can change
the top-tier conclusion for one historical regime even when a pooled number
hides the inversion; the causal schedule is not a cosmetic population fix.

## Decision and limitation

Keep `default_trade_horizon_minutes: 30` for now. This is not a positive
result for 30: it finished last in both causal spans. It is a refusal to pick
between 240 and 480 from unstable evidence. The causal spans split 1-1, and
the pooled difference is only 3.1%. A default change must be a separate
strategy commit after another disjoint span or another predeclared tie-break
settles that choice.

The replay still has no persistent portfolio. It redeploys on each tier's
decision grid even if earlier trades would still occupy slots, so summed
realized slot-hours can represent more concurrent positions than the
configured slot count. `gp/slot-hr` charges the occupancy of each deployed
trade and is the right comparative denominator available now, but it does
not make impossible cross-cycle deployment feasible. This known limitation
does not invalidate the comparative sweep and did not block the decision.
