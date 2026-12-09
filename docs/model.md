# Flip model

The scarce resource is a Grand Exchange Slot, so the shortlist is ranked by
expected gp/slot-hr, not ROI or gross profit. This file maps how a
Recommendation is made and records reasoning code cannot show; formulas,
constants and check order live in `internal/evaluate`, `internal/estimators`
and `internal/taxes`, pinned by tests.

## Market data

The OSRS Wiki Real-Time Prices API supplies mapping, latest prices, a
market-wide `/1h` snapshot, and per-item 5-minute and hourly histories.
`avgLowPrice` is the bid side (what a resting buy competes against),
`avgHighPrice` the ask side. A missing price is evidence of illiquidity, never
forward-filled. `data/market.db` caches five-minute observations; the
prefilter reads only mapping and `/1h`, so full histories are fetched only for
admitted items.

## Evaluation pipeline

1. **Prefilter** admits *persistent* opportunities from hourly history, not one
   good hour; too little history falls back to the live `/1h` snapshot rather
   than rejecting. [ADR-0006](adr/0006-prefilter-persistent-opportunities.md).
2. **`evaluate.Evaluate`** cleans price levels but measures fills on raw
   buckets, since cleaning erases fills. It computes every fact before its
   named check table, so `flip explain` audits rejected items.
   [ADR-0005](adr/0005-clean-levels-but-measure-raw-fills.md).
3. **Quote prices** are scored candidates, not an aggressiveness setting.
4. **Fill estimates** measure sequential buy-then-sell events over the trade
   horizon, with distinct fill curves and queue shares per leg.
   [ADR-0002](adr/0002-split-buy-sell-queue-share.md),
   [ADR-0007](adr/0007-estimate-sequential-windowed-fill-events.md).
5. **Order size** is a geometric search over the same `Quote.Score()` that
   ranks, so sizing and ranking agree. Profit is paid only on units expected
   to be bought and sold, with mark-outs for leftovers.
   [ADR-0001](adr/0001-pay-profit-on-filled-units.md),
   [ADR-0003](adr/0003-order-size-by-grid-search.md).
6. **`full_flow`**, a low-quantile capturable volume on the thinner side, gates
   liquidity and bounds the size search; it is not the size formula.
   [ADR-0008](adr/0008-measure-liquidity-independently-from-order-size.md).
7. **Named risk checks** reject on profit floor, whole-unit expected fill,
   liquidity, data quality, staleness, concentration or drift. Membership,
   blacklist and margin floor act earlier, in the prefilter.

Tax (`internal/taxes`) comes off the sell side before margin and profit.
`flip explain` is the required audit path for any scoring or filtering change.

**Research variants** (`--experiment name:key=value,...` on `flip explain` and
`flip backtest`, recorded in both reports) never run in production. The
`evaluate` package doc records what each changes and which ADRs it reopens
(`joint-paths`: ADR-0001; `feasible-alternatives`: extends ADR-0003, preserves
0008 and 0009). `pinned-windows:buy_window_h=B,sell_window_h=S` replaces a
tier's equal window split; the `half_life` check, drift scaling and replay
deadlines read the same pins.

## Configuration classes

Every non-constant input to prefilter, evaluation, sizing or allocation belongs
to exactly one class, which decides who may change it:

- **Fixed strategy policy**: identical for every Account and tier, mostly
  named constants. No Personal profile can relax it.
- **Shared tier policy**: the deployment's trade-horizon tiers, each fixing the
  buy and sell windows a Snapshot is scored at.
- **Personal preference** (`preferences.Preferences`: `blacklist_ids`,
  `min_net_margin`, `min_profit_per_slot`, a default tier) **only filters**. It
  never changes a measurement, Quote or size, which is what lets one shared
  Snapshot serve every Account.
- **Live Portfolio input**: membership, world restriction, spendable gold, free
  Slots, active Offers, recent buys and holdings when the Recommendation is built.

`config.OperatorKeys` and `config.RemovedKeys` define the configuration
surface; infrastructure keys (`user_agent`, paths, cache, concurrency) are
never read by the model.

## Personal filtering

- The global admission profile must stay the *least* restrictive profile a
  Personal preference can express, so no Account can remove a candidate another
  would keep.
- Truncation to `MaxPrefilterItems` happens after an Account's profile, since a
  narrower profile frees ranks and moves the ranking medians.
- Only `min_profit` shows in `flip explain`'s check table; membership,
  blacklist and `min_net_margin` act in the prefilter.

## Allocation and live recommendations

- **Browse vs live** ([ADR-0009](adr/0009-separate-browse-and-live-allocation.md)).
  Browse sizes every row against the full gold so alternatives compare; live
  Plugin Recommendations allocate real remaining gold and Slots jointly.
- **The client is authoritative for what it sees.** Spendable gold, free Slots
  and the complete `active_offers` are used directly; journal occupancy never
  adds exclusions, since stale server Offers would suppress good trades. Free
  Slots plus active Offers never exceed the Character's Slots (uncollected
  terminal Offers fill the gap).
- **Held units come from shared Offer evidence** (`journal.HoldingQuantities`),
  so a new device, collection, cancellation, logout or a missing file never
  erases bought units. The remaining buy limit (trailing four-hour purchases)
  stays an estimate: the game's counter is unobservable.
- **Held and active items keep their market proposal but get zero new-buy
  capacity.** `capacity_reasons` (`held_item`, `open_offer`, `slots`, `gold`,
  `buy_limit_estimate`) explain it, apart from the market `rejected` check. A
  null plan means no proposal; non-null `full_qty` with zero `qty` means no
  personal capacity. A cap that pushes a plan below `min_profit` is reported as
  the reason. Manual `skip`/`holding` sets add exclusions; the Plugin never
  sends `holding`, which is not an authoritative inventory.
- **Replays are byte-identical.** Served Recommendations save applied
  preferences and personal context as JSON metadata (absence tolerated, no
  schema bump). The idempotency hash covers normalized client inputs but not
  server history, so a retry replays the stored response bytes.

Delivery cadence belongs to the Plugin (`offers/EvidenceDelivery.java`);
request and response contracts to the Swagger.

## Feedback and replay

Every Recommendation is journaled. `flip grade` compares predicted touch
probabilities, waits and holds with what the market did; its
`touch_imputed_profit` credits the whole quantity on a touch, so it is a
diagnostic, never realized profit. Portfolio economics, including experiment
arm comparisons, come only from replay
([ADR-0010](adr/0010-replay-causally-with-canonical-simulation.md)): it uses
only information available at each decision, carries gold, inventory and
physical Slots across decisions, allocates through `evaluate.AllocatePersonal`,
and shares the estimators' canonical fill walker.

The `backtest` package doc owns replay semantics (decision clocks, revisit
policies, Holdings, economics, causal population, shadow audit), `compare.go`
paired comparison and its pins, and `temporal.go` blocked validation; flags
are in `flip backtest --help`. Invariants that keep results honest:

- Cross-Horizon comparisons use the controlled clock; an unsupportable
  schedule is refused, never moved.
- Unsold units stay Holdings, never turned into gold except by declared
  liquidation; realized figures count sold units only, and every rate is an
  aggregate over the period, never a mean of per-Quote rates.
- A paired comparison's arms differ only in the declared treatment and report
  absolute differences, no percentages; API replay is diagnostic only.
- The staged ablation smoke (`e2e`, `TestBacktestStagedSmoke`) runs on
  synthetic fixtures and supports no claim that a variant beats the control.
