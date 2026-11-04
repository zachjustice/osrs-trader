# Flip model

`flip` is decision support for manual OSRS Grand Exchange flipping.
The scarce resource is a Grand Exchange slot, so the shortlist is
ranked by expected gp/slot-hr rather than ROI or gross profit.

This file is the map of how a Recommendation is made and where each step's
rules live. Formulas, constants and check order are in `internal/evaluate`,
`internal/estimators` and `internal/taxes`, and tests pin them; this file
records the reasoning that code cannot show.

## Market data

The OSRS Wiki Real-Time Prices API supplies item mapping, latest prices, a
market-wide one-hour snapshot, and per-item 5-minute and hourly histories.
`avgLowPrice` is the bid side (the price a resting buy competes against) and
`avgHighPrice` is the ask side (the price a resting sell competes against).
A missing price is evidence of illiquidity, not a value to forward-fill.

`data/market.db` is a re-derivable cache of five-minute observations. The
prefilter reads only mapping and `/1h`, so full histories are fetched just for
the items it admits.

## Evaluation pipeline

1. **Prefilter** (`internal/evaluate`) rejects structurally unsuitable items
   and admits *persistent* opportunities from hourly history, not one good
   hour. With too little local history it falls back to the live one-hour
   snapshot, so a short history is not itself a rejection.
   [ADR-0006](adr/0006-prefilter-persistent-opportunities.md).
2. **`evaluate.Evaluate`** cleans price levels for robust estimates but keeps
   raw traded buckets for fill events, because cleaning would erase the fills
   the model needs to measure. It evaluates every fact before applying its
   named check table, so `flip explain` can audit a rejected item.
   [ADR-0005](adr/0005-clean-levels-but-measure-raw-fills.md).
3. **Quote prices** are scored candidates, not a fixed aggressiveness setting.
4. **Fill estimates** measure sequential buy-then-sell events over the trade
   horizon, with censor-safe, recency-weighted start populations and
   conservative bounds. Buy and sell legs have distinct fill curves and queue
   shares. [ADR-0002](adr/0002-split-buy-sell-queue-share.md),
   [ADR-0007](adr/0007-estimate-sequential-windowed-fill-events.md).
5. **Order size** is a geometric search over the same `Quote.Score()` that
   ranks the shortlist, so sizing and ranking cannot disagree. Profit is paid
   only on units expected to be acquired and cleared, with mark-outs for
   inventory left over. [ADR-0001](adr/0001-pay-profit-on-filled-units.md),
   [ADR-0003](adr/0003-order-size-by-grid-search.md).
6. **`full_flow`** is a conservative low-quantile measure of capturable volume
   on the thinner side. It gates liquidity and bounds the sizing search; it is
   not the size formula. [ADR-0008](adr/0008-measure-liquidity-independently-from-order-size.md).
7. **Named risk checks** reject candidates on profit floor, whole-unit expected
   fill, liquidity, data quality, staleness, concentration or drift.
   Membership, blacklist and margin floor are applied earlier, by the
   prefilter.

Tax (`internal/taxes`) is applied to the sell side before margin and profit.
`flip explain` is the required audit path for any scoring or filtering change.
Research variants run only under a named experiment identity
(`--experiment name:key=value,...` on `flip explain` and `flip backtest`, recorded
in both reports); production never selects one. `joint-paths` prices each plan
on paired historical buy-then-sell paths instead of marginal legs, reopening
ADR-0001's sell-time asymmetry; the `evaluate` package doc records what it
changes and the hourly sell fallback it inherits. `live-rerank` keeps the
control's prices and proposals but, after each live allocation, re-sizes every
remaining candidate to the gold and remaining Buy limit left, re-reads its fill
time and profit at that size and reranks before the next pick; replay rows and
explain's `live_allocation` name each Capacity reason (`slots`, `gold`,
`buy_limit`) that shrank or excluded a plan, apart from market rejections.
`feasible-alternatives` runs the Quote checks on every priced plan, at its
searched size and at the Buy limit, before choosing; it keeps the feasible
plans no other dominates on profit, capital, Slot time and residual Holding,
and live allocation places at most one of them per item through
`live-rerank`'s walk. Explain's `alternatives` and replay rows' `plan.alternative`
name the chosen and placed plans; the `evaluate` package doc records how it
extends ADR-0003, preserves ADR-0008 and ADR-0009, and where it approximates.
`pinned-windows:buy_window_h=B,sell_window_h=S` prices under explicitly pinned
buy and sell windows instead of a tier's equal split; the `half_life` check,
drift's per-horizon scale and a replay's Offer deadlines read the same pins.

## Configuration dependencies

Anything a prefilter, evaluator, sizing or allocation step reads that is not a
package constant belongs to exactly one class. When adding a setting, decide
its class first; the class decides who may change it and what it may affect.

- **Fixed strategy policy**: identical for every Account and tier, mostly named
  code constants. A Personal profile cannot relax it.
- **Shared tier policy**: the deployment's trade-horizon tiers. A tier fixes
  the buy and sell windows a Market Snapshot is scored at.
- **Personal preference** (`preferences.Preferences`): one Account's settings.
  It **only filters**. It never changes a measurement, a Quote or a size, which
  is what lets one shared Snapshot serve every Account.
- **Live Portfolio input**: the Character's membership, current world restriction,
  spendable gold, free Slots, active Offers, recent buys and holdings at the
  moment a Recommendation is built.

The personal preferences are `blacklist_ids`, `min_net_margin` and
`min_profit_per_slot`, plus a default trade-horizon tier, which selects a tier
rather than filtering. `user_agent`, `db_path`, `journal_path` and the cache and concurrency settings
are infrastructure the model never reads. `config.OperatorKeys` and
`config.RemovedKeys` define the supported configuration surface.

## Personal filtering

Three consequences are easy to break:
- The global admission profile must stay the *least* restrictive profile a
  Personal preferences record can express. Per-Account filtering is only sound
  because no Account can remove a candidate another Account would keep.
- Truncation to `MaxPrefilterItems` happens after an Account's profile is
  applied, not before. A narrower profile frees ranks and moves the medians the
  ranking sorts by.
- Only `min_profit` is visible in `flip explain`'s check table. Membership,
  blacklist and `min_net_margin` act in the prefilter, before an item is
  evaluated.

## Allocation and live recommendations

**Browse versus live.** Browse allocation treats the shortlist as a leaderboard:
each row is sized against the full available gold, and rows do not spend one another's
capital or Slots, so the operator can compare alternatives. Personal Plugin
Recommendations instead allocate real remaining gold and Slots jointly.
Mixing the two would either hide alternatives or recommend orders that cannot
coexist. [ADR-0009](adr/0009-separate-browse-and-live-allocation.md).

**The client is authoritative for what it can see; the server for history.**
The Plugin sends spendable gold, free Slots and a complete `active_offers`
snapshot, and these are used directly. Journal occupancy never adds exclusions
or caps, because stale server-side Offers would suppress good trades.
Free Slots plus active Offers never exceed the Character's Slots; uncollected
terminal Offers fill the difference.

**Held units come from shared Offer evidence, not from one device's files**
(`journal.HoldingQuantities`). A new device, collection, cancellation with
fills, logout, or an Offer missing from one device's files must not erase
units that were bought. The one number that stays an estimate is the remaining
buy limit, the trailing four-hour purchase total, because the game's real
counter is not observable.

**Held and active items keep their market proposal but get zero new-buy
capacity.** Quotes use `capacity_reasons` (`held_item`, `open_offer`, `slots`,
`gold`, `buy_limit_estimate`) to say why capacity is zero, separately from the
market/profile `rejected` check. A null plan means no market proposal; a
non-null `full_qty` with zero `qty` means a proposal with no personal capacity.
When a cap pushes a plan below `min_profit`, the reason reported is the cap that
caused it. Manual `skip` and `holding` sets are extra exclusions; the Plugin
never sends `holding` because it is not an authoritative inventory snapshot.

**Replays are byte-identical.** Served Recommendations save the applied
preferences and effective personal context as JSON metadata (historical readers
accept its absence, so no schema bump). The idempotency hash covers every
normalized client input but excludes server history, so a retry after history
advances replays the original stored response bytes instead of recomputing.

Plugin delivery and refresh cadence belong to the Plugin
(`runelite-plugin/.../offers/EvidenceDelivery.java`), and the request
and response contracts to the Swagger under `internal/tradelog/web/docs/`.

## Feedback and replay

Each Recommendation (one saved shortlist) is journaled. Once the relevant
windows have elapsed and market coverage exists, `flip grade` compares
predicted touch probabilities, waits and holds with what the market did. Its
profit is a versioned touch diagnostic (`touch_imputed_profit`): a touch
credits the whole quantity at the quoted prices, so it is not sold or realized
profit; only replay walks quantity. Portfolio economics, including the
experiment panel's arm comparisons, come only from replay. Replay may use only information available
at each decision time and carries gold, inventory and physical slots across
decisions, so a result cannot be flattered by hindsight or by reusing capital.
It uses the same canonical simulation and event definitions as the estimator
parity tests. [ADR-0010](adr/0010-replay-causally-with-canonical-simulation.md).

A default DB replay decides every buy window and counts outcomes through the
last decision plus both windows, so arms with different Horizons are measured
on different clocks; its report says `legacy-grid`. A cross-Horizon comparison
uses the controlled clock instead (`--decision-ts`, or `--decision-start-ts`
with `--decision-step` and `--decision-count`, plus `--cutoff-ts`). Every arm
then decides at the same times and stops counting at the same cutoff, and the
report exports both. A schedule the data cannot support is refused, never
moved.

Replay acts on Offers under a revisit policy, which every report names.
`zero-delay` acts at each event (a buy's close places its sell at once, a
deadline cancels by itself, gold is spendable as it lands) and is labelled a
sensitivity case; it is the only policy on the legacy grid. On the
controlled clock, `--revisit-policy manual --revisit-every D
[--revisit-offset D]` replays a declared revisit schedule instead: each
revisit collects (gold and units of ended Offers, which then leave their
slots), cancels Offers past their deadline, and places sells for the buys it
collected, in that order. Between revisits an ended Offer keeps its slot and
its gold, and an Offer past its deadline keeps filling. The schedule is an
input, not inferred from market data. See the `backtest` package doc.

Units a sell leaves unsold become Holdings: they keep their cost committed
across later decisions and are never turned into gold at a deadline, so
`Total` counts sold units only. The boundary lists every Offer still in a
slot and every Holding, each valued by `--holding-mark` (`bid`, `ask` or
`none`); the mark changes only the valuation-inclusive equity, and an absent
mark is null with its reason. The only way a Holding becomes gold is a
declared liquidation on the controlled clock (`--liquidate-at T
--liquidate-window D`, at a revisit under the manual policy): a sell Offer at
the item's last bid that needs a free slot, fills from its window's volume
and pays Tax. `--conservation` exports, after every decision and at the
boundary, the spendable, reserved and uncollected gold, the units bought,
sold, held and in Offers, Tax and occupied slots; the replay checks after
every event that they reconcile.

Every report carries `economics`, a versioned result over one fixed period,
the first decision to the cutoff (see `internal/backtest/economics.go`).
Sold profit is the only realized figure; valuation-inclusive profit adds the
marked units still owned and is null while any has no mark. Occupied
Slot-hours run from each Offer's placement to its Departure, or to the cutoff
for an Offer still in its slot, which the report counts as undeparted rather
than giving it a Departure; available Slot-hours are the slots times the
period. Realized gp/slot-hr is sold profit over occupied Slot-hours and null
when nothing occupied a slot. Capital-time, the terminal inventory's cost and
valuation, losses and item concentration sit alongside it. Every rate is an
aggregate over the period, never a sum or mean of per-Quote rates.

Each decision allocates through the policy a personal Recommendation uses
(`evaluate.AllocatePersonal`), against the replay's own Personal context: an
item held (a Holding, an unsold sell remainder or a buy awaiting collection)
or in an active Offer gets no new Offer, picks never outnumber the free Slots
or spend more than the spendable gold, and each order is capped by the Buy
limit the trailing four hours of fills leave. So an item with unsold units
gets no further Offer unless a liquidation sells them. `--personal-context
FILE` starts the replay from an initial Personal context (spendable gold,
free Slots, Active Offers, Holdings and recent buys) instead of the
configured gold and Slots, and every report echoes its starting context as
`personal_context`. An initial Active Offer or Holding carries no price or
deadline, so the replay never ends or sells it and its item stays ineligible
throughout. Simulated Offers share each item, side and bucket's modelled
flow: together they fill no more than the bucket's allowance, and an Offer
placed earlier draws first (see the `backtest` package doc).

On either clock, a DB replay keeps every candidate its universe admitted:
whether an item trades after a decision cannot remove it from that decision.
An Offer whose window held no trade is a `no-fill` when the collector covered
the whole window and `unknown` when it did not; any fill over a partly
uncollected window is only a lower bound (`evidence: bounded`). Collection is
read from market.db itself, so a timestamp with no rows for any item is
missing coverage whether the collector was down or nothing traded; the report
says so. `--decisions` exports each decision's admissions, rejections with
their reason, top-N truncation, evaluation, allocation and outcome, including
decisions that admitted nothing.

`--shadow-audit` (with `--universe prefilter`) audits what admission loses. At
every decision it evaluates every mapping item with admission history, admitted
or not, from market.db and the mapping alone, so neither the journal nor any
decision's selection can shape the population. Each candidate's fate gets one
cause: the first cut it failed (a Prefilter check, `truncation`), or for an
admitted one its first failed evaluation check (`data-quality`,
`quote-feasibility`, `cycle-profit`, `drift`, `half-life`), or `quoted`. A
candidate the control kept out but exact Tax would have admitted is charged to
`tax-approximation`: the Prefilter's edge charges `high × 2%`, while exact Tax
rounds down per unit, exempts some items and sells under 50 coins, and is
capped, and the audit reports both at a representative ask beside the gate
under each. It also reports the persistence denominator (observed hourly rows,
not the 168-hour window) and the basis of both profit floors: the Prefilter's
per-hour edge floor on one hour's traded volume, and `min_profit`'s
hypothetical order of `min(buy limit, full_flow)` over both windows, beside
the order Evaluate actually sized. It changes no decision and selects no
winner.

`flip backtest compare --manifest FILE` compares two arms, a control and a
variant, from one JSON manifest. The arms must share every decision
timestamp, the cutoff, the initial Personal context and the execution
assumptions (revisit policy, liquidation, Holding mark and the replay's own
fill rate, stated apart from the queue shares Evaluate predicts with); a pair
that does not is refused with each mismatch named. They may differ only in
the declared treatment: experiment, Horizon, or admission. Arms that admit
different universes are compared, each on its own, only when admission is the
treatment. The report gives paired absolute differences, variant minus
control, of aggregate totals from each arm's `economics`, with no percentage.
The prefilter replay is the primary comparison and top-volume its
sensitivity control; API replay selects today's candidates, so it is
diagnostic only and cannot be an arm. Declaring stress items reruns the pair
from capacity stress scenarios (0.5M, 2M, 8.5M and 50M gold with three and
eight Slots, then depleted Buy limits, existing Offers and Holdings), each
reported alone and never totalled. The report's `manifest` is the input
pinned: exact decision timestamps, each arm's profile, and the code and
result-contract versions, market.db schema, a digest of every row through the
cutoff, the mapping, Tax rules, prediction assumptions, admission hashes and
seed. Fed back, it reruns byte-identically or names the pin that no longer
holds. See `internal/backtest/compare.go`.

`--export-dir DIR` also writes the pinned `manifest.json`, the
`comparison.json` and, for each replay and arm, the declared scenario's
`result.json`, `conservation.json` and `decisions.json` under
`<replay>/<control|variant>/`, so a gain can be traced to one arm's decisions.
Stress scenarios and temporal blocks are not exported. The directory must be
missing or empty, checked before the replay runs, so stale files from another
comparison never sit beside the new evidence.

The staged ablation smoke comparison runs the production control and each
staged variant on checked-in fixtures, a fake Wiki and a disposable market.db:

```sh
go build -o bin/flip ./cmd/flip
cd e2e && FLIP_BIN=$PWD/../bin/flip go test . -run TestBacktestStagedSmoke -count=1
```

It compares a tree of one-mechanism pairs from the revisit/timing baseline:
the control against itself as the revisit/timing stage (the shipped evaluator
under the controlled clock and manual revisits, which isolates the
instrument), then that baseline against `joint-paths` and against
`live-rerank`, then `live-rerank` against `feasible-alternatives`, which does
allocate through `live-rerank`'s walk, and separately an admission treatment
that cuts the control's top-N. Registered experiments do not compose, so
`live-rerank` reprices from the control's fill curves rather than from joint
paths, and a pair that spanned both would not attribute a difference to one
stage. Cumulative joint-paths+allocation stages need experiment composition,
which is left as follow-up. Every pair
exports its evidence, and rerunning each pinned manifest reproduces every file.
The synthetic sample supports no claim that any variant beats the control;
private-corpus measurement is a separate step.

A manifest's `temporal` declaration splits the clock into ordered blocks:
train (or calibration), then development, then held-out. An arm's
`fit_blocks` may name only train blocks, so no fitted parameter reads a label
past the validation boundary, the first block that is not a train block. A
decision's outcome label spans its buy and sell windows plus, under manual
revisits, the lags to each cancellation and collection through the sell's
Departure. The embargo defaults to the widest arm's span, refuses a narrower
declaration and applies at the end of every block. A decision inside it is
excluded and listed, so every counted label resolves inside its own block.
Earlier price history is still read as lookback and admission history. Each
block is the pair replayed from the declared Personal context to the block's
end (`state_protocol: reset`; no carry or warm-up protocol is implemented).
Each development and held-out role pools its blocks' totals into paired
absolute differences. Its sampling interval is a paired block bootstrap from
the manifest's seed that draws whole blocks, never individual Flips. With
fewer than eight blocks the role reports insufficient evidence instead. Each
role also reports an item concentration sensitivity: the item that moved the
difference most is removed from the market and every block replayed without
it. Censoring counts sit beside the interval and do not widen it, and the
stress scenarios appear only in the whole-period comparison. See
`internal/backtest/temporal.go`.
