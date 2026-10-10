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
7. Named risk checks reject candidates that fail the profit floor, whole-unit
   expected fill, liquidity, data-quality, staleness, concentration, or drift
   constraints. Membership, the blacklist, and the margin floor are applied
   earlier, by the prefilter.

The tax calculation is owned by `internal/taxes` and is applied to the sell
side before margin and profit are calculated. `flip explain` is the required
audit path for scoring or filtering changes.

## Configuration dependencies

Every value outside a package's own constants that the prefilter, evaluator,
sizing, or allocation reads falls into one of four classes:

- **Fixed strategy policy** is the same for every Account and every tier.
  Most of it is named code constants. A Personal profile cannot relax it.
- **Shared tier policy** is the deployment's trade-horizon tiers. A tier
  fixes the buy window and sell window that a Market Snapshot is scored at.
- **Personal preference** is one Account's `preferences.Preferences`. It only
  filters. It never changes a measurement, a Quote, or a size.
- **Live Portfolio input** is the Account's current gold, slots, open offers,
  recent buys, and holdings at the moment its Recommendations are built.

| Dependency | Read by | Class |
| --- | --- | --- |
| `MinHourlyVolume`, `MinHourlyEdgeGP`, `PrefilterPassFraction`, `PrefilterMinHistoryHours`, `PrefilterWindowHours`, `PrefilterBidQuantile`, `MaxPrefilterItems` | prefilter hour gate, persistence rule, ranking | fixed strategy policy |
| Buy limit `<= 0` (structural `limit`), `DefaultBuyLimit` | prefilter | fixed strategy policy |
| Tax (`internal/taxes`) | prefilter edge and margin, quote `net_unit` | fixed strategy policy |
| `coverage`, `staleness`, `volume_concentration`, `mean_reversion`, `positive_net`, `liquidity`, `min_qty`, `expected_fill` checks and their constants | `Evaluate` | fixed strategy policy |
| `QGrid`, estimator windows' recency, queue shares, mark-outs, sizing search constants | quotes and `SizeQty` | fixed strategy policy |
| `shortlist_size` | browse shortlist truncation | fixed strategy policy (one deployment value) |
| `trade_horizon_minutes` -> `HorizonHours`, `SellWindowHours` | quote windows, `half_life` check, drift scaling for `drift_guard`, replay | shared tier policy |
| `default_trade_horizon_minutes` | tier when a caller names none | shared tier policy, which seeds the Personal `default_horizon_minutes` (a tier selection, not a filter) |
| `members` | prefilter `members` check | Personal preference |
| `blacklist_ids` | prefilter `blacklist` check | Personal preference |
| `min_net_margin` | prefilter per-hour gate inside the persistence count (`min_net_margin` check) | Personal preference |
| `min_profit_per_slot` | `Evaluate`'s `min_profit` check, and the same check rerun by `CapQuoteToBudget` after a cap | Personal preference |
| `available_gold`, net-free `n_slots`, client active Offers, recent buys (4-hour buy-limit window) | `Snapshot.Recommend`, `AllocateLive`, `CapQuoteToBudget` | live Portfolio input |
| reconciled unsold purchases and manual request `holding` exclusions | new-buy exclusion in `Snapshot.Recommend` | live Portfolio input |
| configured `holdings` | sell advice (`AdviseHolding`) | live Portfolio input |

`user_agent`, `db_path`, `journal_path`, and the cache and concurrency
settings are infrastructure. The model never reads them.

## Personal filtering

Each Personal preference is one named check in `internal/evaluate`
(`profile.go`): `MembersCheck`, `BlacklistCheck`, `MinNetMarginCheck`, and
`MinProfitCheck`. Each check has exactly one predicate. The prefilter,
`Evaluate`'s check table, `CapQuoteToBudget`'s recheck, and the per-Account
re-application all call that predicate. `flip explain` prints `Evaluate`'s
table, so its `min_profit` row comes from the same function. The other three
checks act before an item is evaluated, and `flip explain` evaluates one
named item directly. It therefore does not show them, as before this change.

Filtering uses a `Profile`. There are three ways to build one:

- `GlobalAdmissionProfile` is the permissive profile for a shared Market
  Snapshot: all members items, no blacklist, margin floor 0, profit floor 0.
- `PersonalProfile` is built from one validated `preferences.Preferences`.
  Its floors are non-negative and its blacklist only removes items, so it is
  never less restrictive than the global profile on any check.
- `ConfigProfile` is built from the operator configuration's own values,
  which is what the CLI and scheduler use today. It is the same profile as
  `PersonalProfile(preferences.Template(cfg))`.

To filter one snapshot per Account without refetching or refitting:

1. `MeasurePrefilter` measures every item under the global profile and keeps
   each hour's facts without truncating to `MaxPrefilterItems`.
2. `EvaluateGlobal` scores those items once.
3. `AdmitPrefilter` applies an Account's profile to the measurements. The
   margin floor is applied per hour inside the persistence count, so it
   recounts the retained hours, recomputes the passing-hour medians, and then
   ranks and truncates exactly as the prefilter does. Truncation waits until
   this step because a narrower profile both frees ranks and moves the
   medians that the ranking sorts by.
4. `ApplyProfile` reruns `min_profit` in place on each Evaluation. Quote
   selection, sizing, and every other check are independent of the profile.
   The rejection reason, Quote, quantity, expected profit, and gp/slot-hr are
   therefore what `Evaluate` would produce under that profile.

Tests in `profile_test.go` pin this equivalence against the frozen prefilter
and evaluation fixtures and against a case that crosses `MaxPrefilterItems`.

The web scheduler performs steps 1 and 2 once per tick and keeps the result as
one Market Snapshot per tier (`internal/snapshot`). `Snapshot.ForProfile`
performs steps 3 and 4 for one Account's stored Personal preferences when a
Recommendation is requested. The scheduler reads no Portfolio and saves no
Recommendation.

## Allocation and live recommendations

The normal shortlist is a browse leaderboard. Each row is independently
capped to the operator's available gold and then ranked by its re-derived
score; rows do not spend one another's capital or slots. This deliberately
shows alternatives as though each were the only trade.

Personal Plugin recommendations and quotes use the same live context. The
Plugin supplies spendable gold, free Slots, and a complete `active_offers`
snapshot with one entry per active buy or sell Slot (`slot`, `item_id`,
`is_buy`). An explicit empty array means none; missing or malformed state is
invalid. The Plugin waits for a complete GE and inventory read after login.
Terminal or cancelled Offers awaiting collection occupy Slots but are inactive.
Gold and free Slots are used directly, without journal occupancy or commitment
caps. Two Offers for one item count twice and exclude that item once.

Unsold tracked purchases come from this Account's shared, monotonic Offer
history and trusted cumulative fill observations. Paired UUIDs refer to one
physical Offer. Progress is counted once, and sales consume purchases already
observed; unrelated earlier sales do not cancel later purchases. Collection,
banking, cancellation with fills, logout, and omission from one device's files
do not erase units. The remaining buy limit is still the server's trailing
four-hour purchase **estimate**. Last prices still come from recorded history.
Activity never recorded or delivered cannot be reconstructed. "Earlier" is each
device's own observed time, as in Flip matching: a sale stamped before the
purchase it sold, by a device whose clock runs behind, counts as an unrelated
earlier sale, and those units stay held until a later sale.

The Plugin durably queues every observation immediately. Finishing, cancelling,
collecting or replacing an Offer requests prompt upload of the normal queued
batch. Posting and continuing partial fills accumulate until the next fixed UTC
five-minute boundary. Connection, game login/logout and newly discovered login
reconciliation history also request delivery, including fills found at login.
Partial fills can join an allowed delivery pass but do not start one, request
another pass or reset retries. Server fill history may lag between uploads.
Failed delivery retains evidence and retries after 2, 5 and 15 seconds, honoring
Retry-After and Account/device isolation; the five-minute cadence also supplies
recovery. Accepted evidence invalidates cached and in-flight quotes and
refreshes advice. The Plugin refreshes advice when the active Offer snapshot or
free Slots change, at most once per game tick, so a transition and its coin
change are one request; a partial fill changes neither and sends none. A coin
change alone waits for the next refresh. Live state and accepted-history
revisions also guard replies.
A new device uses the server's shared history without the old device's files.

Recommendations exclude held and active items, then jointly allocate gold and
Slots. Quotes retain the market proposal and prices but set new-buy capacity to
zero for those items. Quote `capacity_reasons` distinguishes `held_item`,
`open_offer`, `slots`, `gold`, and `buy_limit_estimate` from the market/profile
`rejected` check. A cap that drops the plan below `min_profit` is explained by
the `gold` or `buy_limit_estimate` reason that caused it. A null plan means no
market proposal; a non-null `full_qty` with zero `qty` means a proposal with
zero personal capacity.
Manual `skip` and `holding` request sets remain additional exclusions; `holding`
is never an authoritative inventory snapshot and the Plugin does not send it.
Free `slots` plus active Offers never exceeds eight; uncollected terminal Offers
fill the difference. The Browser cannot see the Grand Exchange and always sends
an empty active Offer snapshot.

Served Recommendations save the applied preferences/configuration and effective
personal context (live Offers, holdings quantities, recent-buy estimates, and
manual exclusions) as JSON metadata. Historical readers accept absent metadata;
no table or schema-version change is needed. The idempotency hash includes all
normalized client inputs, including the active Offer snapshot, but excludes
server history. An identical retry replays the original stored response bytes
when history advances. See [ADR-0009](adr/0009-separate-browse-and-live-allocation.md).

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
