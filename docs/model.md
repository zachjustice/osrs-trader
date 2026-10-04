# Flip model

`flip` is decision support for manual OSRS Grand Exchange flipping. It proposes
passive buy and sell offers; it never places them. The scarce resource is a
Grand Exchange slot, so the shortlist is ranked by expected gp/slot-hr rather
than ROI or gross profit. Domain vocabulary is defined in
[`CONTEXT.md`](../CONTEXT.md); the reasons for non-obvious choices live in
[`docs/adr/`](adr/).

## Market data

The OSRS Wiki Real-Time Prices API supplies item mapping, latest prices, a
market-wide one-hour snapshot, and per-item 5-minute and hourly histories.
`avgLowPrice` is the bid side (the price a resting buy competes against) and
`avgHighPrice` is the ask side (the price a resting sell competes against).
A missing price is evidence of illiquidity, never a value to forward-fill.

`data/market.db` retains collected five-minute observations. The current run
uses mapping and `/1h` for the inexpensive market-wide prefilter, then fetches
full histories only for admitted items.

## Evaluation pipeline

1. The prefilter rejects structurally unsuitable items and admits persistent
   opportunities from hourly market history. It applies volume, after-tax
   edge-flow, and margin gates over recent completed hours. With insufficient
   local history it falls back to the live one-hour snapshot, so a short local
   history is not itself a rejection. See
   [ADR-0006](adr/0006-prefilter-persistent-opportunities.md).
2. `evaluate.Evaluate` cleans observed price levels for robust estimates while
   retaining raw traded buckets for fill events. It evaluates every fact before
   applying its named check table, so `flip explain` can audit rejected items.
   See [ADR-0005](adr/0005-clean-levels-but-measure-raw-fills.md).
3. Cleaned series provide volume-weighted bid and ask price levels, trend, and
   mean-reversion estimates. Candidate buy/sell prices are scored rather than
   selected by a fixed aggressiveness setting.
4. Fill estimates measure sequential buy-then-sell events in the selected
   trade horizon. They use censor-safe, recency-weighted start populations and
   conservative uncertainty bounds. The buy and sell legs have distinct fill
   curves and queue shares; [ADR-0002](adr/0002-split-buy-sell-queue-share.md)
   records why the shares are split and
   [ADR-0007](adr/0007-estimate-sequential-windowed-fill-events.md) records
   the event model.
5. The selected order quantity is a geometric search over the same
   `Quote.Score()` used to rank the shortlist. Expected profit is paid on the
   units expected to be acquired and cleared, with mark-outs for inventory
   that remains; see
   [ADR-0001](adr/0001-pay-profit-on-filled-units.md) and
   [ADR-0003](adr/0003-order-size-by-grid-search.md).
6. `full_flow` is a conservative, low-quantile measurement of capturable
   volume on the thinner side. It gates liquidity and bounds the sizing search,
   but it is not the order-size formula; see
   [ADR-0008](adr/0008-measure-liquidity-independently-from-order-size.md).
7. Named risk checks reject candidates that fail the configured profit floor,
   whole-unit expected fill, liquidity, data-quality, staleness,
   concentration, drift, blacklist, or membership constraints.

The tax calculation is owned by `internal/taxes` and is applied to the sell
side before margin and profit are calculated. `flip explain` is the required
audit path for scoring or filtering changes.

## Allocation and live recommendations

The normal shortlist is a browse leaderboard. Each row is independently
capped to the operator's available gold and then ranked by its re-derived
score; rows do not spend one another's capital or slots. This deliberately
shows alternatives as though each were the only trade.

Live recommendations are different. They start with actual remaining gold,
slots, and rolling buy-limit capacity from open/recent offers, then walk the
ranking while deducting committed capital and slots. The plugin may also omit
held or skipped items. See
[ADR-0009](adr/0009-separate-browse-and-live-allocation.md).

## Feedback and replay

Each Recommendation (one saved shortlist) is journaled. Once the relevant windows have elapsed and
market coverage exists, `flip grade` compares predictions with observed market
outcomes. The database replay evaluates only information available at each
decision time and carries gold, inventory, and physical slots across decisions.
It uses the canonical simulation/event definitions shared with estimator
parity tests; see
[ADR-0010](adr/0010-replay-causally-with-canonical-simulation.md).

## Sources of truth

Current formulas, constants, and check ordering are in `internal/evaluate`,
`internal/estimators`, and `internal/taxes`; tests pin their intended behavior.
Use `config.OperatorKeys` and `config.RemovedKeys` for the supported operator
configuration surface. Historical experiments and superseded designs belong in
`plans/done/`, not in this document.
