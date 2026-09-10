# Replay the historical shortlist universe without lookahead

Read `CLAUDE.md` first.

SHIPPED 2026-08-31. Implementation and validation evidence is in
`plans/done/2026_09_01-sweep-admission-log.md`.

This plan is one of four plans for a trustworthy buy/sell-horizon sweep.
The other plans are:

- `plans/done/2026_08_30-sweep-pinned-span.md`
- `plans/done/2026_08_30-sweep-slot-accounting.md`
- `plans/done/2026_08_30-sweep-recency-half-life.md`

The pinned-span work and the slot-accounting work are complete. The
`backtest.Options` seam is also complete. The recency-half-life experiment
seam exists, but its measurement and decision phases are not complete. This
plan can land before that measurement. Do not call the full horizon sweep
complete until all four plans are complete.

## Goal

Add a DB replay mode that runs the real prefilter with only historical data.

At each decision, the replay must consider the items that the live tool could
have admitted at that time. It must not choose items from future volume.

Keep the current volume-selected mode available. It is the compatibility mode
for old reports.

## Current problem

`runDBWithStart` selects one fixed item set with:

```go
itemIDs, err = st.TopItemsByVolume(firstTS, lastTS, topN)
```

The query reads the full replay span. It therefore uses future volume to choose
the items that earlier cycles can trade.

The DB path also skips the live prefilter. It does not apply these admission
rules:

- The blacklist.
- The account's members status.
- `DefaultBuyLimit` for a missing limit.
- `MinHourlyVolume`.
- `MinHourlyEdgeGP`.
- `MinNetMargin`.
- `PrefilterPassFraction` over `PrefilterWindowHours`.
- `MaxPrefilterItems`.
- The final `EdgeFlow` order.

The result is a valid replay of the evaluator on a chosen panel. It is not a
replay of the shortlist pipeline.

This selection can change any reported metric. It does not have a guaranteed
direction. A highly liquid panel can favor a short horizon, but the replay must
measure that result instead of assuming it.

`--source api` does not solve this problem. It runs today's prefilter at
`clock.Now()`. It cannot reconstruct admission for a historical DB span.

## Terms

An **admission epoch** is a whole-hour boundary named `h`.

An **admission window** is the half-open range
`[h - PrefilterWindowHours, h)`.

An **admission schedule** maps each admission epoch to its ordered prefilter
result.

The **historical 1h snapshot** is the stored rollup for `[h - 1h, h)`. It
supplies the real thin-history fallback.

The **admission union** is the set of all item IDs in one admission schedule.
The replay loads full 5-minute series only for this set.

## Causal time rule

Run admission once per whole hour. A cycle at `t0` uses:

```text
h = floor(t0 / 3600) * 3600
```

The schedule at `h` reads only rows with `ts < h`.

This rule prevents a replay from reading the completed value of the hour that
contains `t0`. Such a value includes trades after the decision.

This rule differs from the live path by at most one hour. The live path can use
the partial hour that exists at `clock.Now()`. The historical path uses only
completed hours. This difference can help or hurt a result. Do not describe it
as conservative.

Do not call `evaluate.Prefilter(..., now=h)` through the current `MarketStore`
interface. `Store.HourlyMetrics` uses an inclusive end bound. Such a call can
include a bucket at `ts == h`.

Do not make a historical cache pretend to implement the general
`MarketStore` contract. A cache of full-hour values cannot reconstruct a
partial boundary hour for an arbitrary query.

## Design

### Phase 1: make the prefilter accept prepared history

Keep one implementation of every admission rule.

Split `evaluate.Prefilter` into two parts:

1. The existing live wrapper loads hourly metrics from `MarketStore`.
2. A shared core evaluates prepared hourly metrics and a 1h snapshot.

Use an API with this shape:

```go
func PrefilterFromMetrics(
    mapping []MappingItem,
    oneHour map[int64]OneHourSnapshot,
    cfg *config.Config,
    hourly map[int64][]store.HourlyMetric,
    auditIDs map[int64]struct{},
) ([]PrefilterItem, []PrefilterAudit)
```

`Prefilter` must call this function after it loads the live data. The DB replay
must call the same function with historical data.

Do not copy `hourGate`, `multiHourGate`, the structural checks, the stable sort,
or the truncation rule into `internal/backtest`.

Add `evaluate.PrefilterAudit`. The shared core must create rows only for the
requested item IDs. Each row must report:

- The structural rejection, if one exists.
- The number of stored history hours.
- The prefilter path: `multi` or `1h`.
- The passing-hour count and the denominator.
- The representative `EdgeFlow`.
- The rank before `MaxPrefilterItems` truncation.
- Whether `MaxPrefilterItems` admits the item.

The normal live call does not need to keep these audit rows. The historical
validation path keeps only the requested items. The backtest adds the later
`topN` rank and final schedule result because `topN` is not an evaluate rule.

### Phase 2: add timestamps and side volumes to the hourly rollup

Extend `store.HourlyMetric`:

```go
type HourlyMetric struct {
    TS        int64
    AskVWAP   *float64
    BidVWAP   *float64
    AskQ      *float64
    BidQ      *float64
    AskVolume int64
    BidVolume int64
    Volume    int64
}
```

Set `TS` from the hour that `HourlyMetrics` already computes.

Set the side volumes from `hourAccum.askVolTotal` and
`hourAccum.bidVolTotal`. Keep `Volume` as their sum.

The side volumes let the replay build a correct `OneHourSnapshot`:

```go
evaluate.OneHourSnapshot{
    AvgHighPrice:    metric.AskVWAP,
    AvgLowPrice:     metric.BidVWAP,
    HighPriceVolume: float64(metric.AskVolume),
    LowPriceVolume:  float64(metric.BidVolume),
}
```

Keep `hourAccum.metric` as the only hourly rollup implementation.

### Phase 3: add a completed-hour cache

Add a cache in `internal/store` with an explicit half-open contract:

```go
// LoadHourlyCache reads aligned, complete hours in [startHour, endHour).
func (s *Store) LoadHourlyCache(
    startHour, endHour int64,
    bidQ float64,
) (*HourlyCache, error)

// Slice returns cached complete hours in [startHour, endHour).
func (c *HourlyCache) Slice(
    startHour, endHour int64,
    itemIDs []int64,
    bidQ float64,
) (map[int64][]HourlyMetric, error)
```

Require both bounds to be whole-hour timestamps. Return an error for an
unaligned bound.

Fix `bidQ` when the cache loads. Return an error if a caller requests another
value.

Load the raw `five_minute` rows in one ordered SQL scan. Stream them through
`hourAccum`. Keep only one `HourlyMetric` per observed item and hour.

Do not retain all raw 5-minute rows in the cache.

Use binary search on each item's timestamped slice. Preserve item order inside
each slice.

The cache does not implement `evaluate.MarketStore`. Its range contract is
narrower on purpose.

### Phase 4: build the historical 1h fallback

For each admission epoch `h`, read these cache slices:

```text
history  = [h - PrefilterWindowHours, h)
lastHour = [h - 1h, h)
```

Convert `lastHour` to `map[int64]evaluate.OneHourSnapshot`.

Pass both maps to `evaluate.PrefilterFromMetrics`.

This preserves the live thin-history rule. An item with fewer than
`PrefilterMinHistoryHours` stored hours uses the historical 1h snapshot. An
item with no last-hour snapshot fails that fallback.

Do not pass `nil` for `oneHour`. A full market span does not imply that each
item has 24 stored hours. Sparse and newly traded items routinely have less
history.

### Phase 5: build one deterministic admission schedule

Add these types in `internal/backtest`:

```go
type UniverseMode uint8

const (
    UniverseTopVolume UniverseMode = iota
    UniversePrefilter
)

type AdmissionSummary struct {
    FirstEpoch int64  `json:"first_epoch"`
    LastEpoch  int64  `json:"last_epoch"`
    Epochs     int    `json:"epochs"`
    MinItems   int    `json:"min_items"`
    MaxItems   int    `json:"max_items"`
    SHA256     string `json:"sha256"`
}
```

Add `Universe UniverseMode` to `backtest.Options`.

Keep `UniverseTopVolume` as the zero value. Existing package callers must keep
their current behavior.

Break the item-load cycle before building the schedule. The schedule defines
the admission union, but the current replay derives its decision grid from the
loaded item series.

Factor the decision-grid arithmetic into one helper. In prefilter mode, feed it
the first and last timestamps from `DerivedCoverageSummary`. Apply `EndTS`,
`StartTS`, and `LastDecisionTS` before building admission. Then use the returned
cycle starts unchanged inside replay.

In top-volume mode, keep deriving the grid from the selected item series. This
preserves compatibility output.

A prefilter cycle with no admitted item still exists and contributes zero P&L.
This matches the current treatment of a cycle with no accepted evaluation.

Build the schedule for every whole-hour epoch in the pinned decision span. Do
not build it only for the epochs one horizon arm happens to visit.

For a pinned sweep, use these schedule bounds:

```text
first schedule epoch = floor(S0 / 1h)
last schedule epoch  = floor(LastDecisionTS / 1h)
```

Here, `S0` is the common requested `--start-ts`.

For an unpinned run, derive the bounds from the first cycle start and the final
decision cap.

Load one cache for:

```text
[first schedule epoch - PrefilterWindowHours, last schedule epoch)
```

The end is correct even though the last schedule epoch is included. Admission
at that epoch reads only rows before the epoch.

At each epoch:

1. Read the 168-hour history slice.
2. Build the historical 1h snapshot.
3. Run `PrefilterFromMetrics`.
4. Keep the prefilter's stable `EdgeFlow` order.
5. Truncate the result to `topN`, as `runAPI` does.
6. Store the ordered item IDs.

Hash the full schedule in a canonical format. Hash each epoch, the item count,
and each ordered item ID. Use SHA-256.

The hash must cover epochs with an empty admit set.

Build the admission union after the schedule is complete. Load full 5-minute
series only for that union.

Keep an `ItemMeta` map for the union. Fill it from each admitted
`PrefilterItem`. This preserves the resolved limit and the members flag after
the schedule stores only ordered IDs.

Set `Result.UniverseSize` to the admission-union size in this mode.

Add this optional field to `Result`:

```go
Admission *AdmissionSummary `json:"admission,omitempty"`
```

Leave it nil in `UniverseTopVolume`. This keeps the old JSON byte-identical.

Two sweep arms are comparable only if their `AdmissionSummary` values match.
`UniverseSize` alone is not enough for a time-varying universe.

### Phase 6: apply the schedule inside replay

Let `replayWithStart` accept an optional admission schedule.

With no schedule, iterate the static item slice exactly as today.

With a schedule:

1. Compute `h = floor(t0 / 1h)`.
2. Read the ordered IDs for `h`.
3. Resolve each ID through an `itemSeries` map.
4. Run the existing history slicing and `evaluate.Evaluate` path.
5. Run the existing score sort and `AllocateLive` path.

Do not change the fill simulation, the buy-limit ledger, the resource walk, or
the P&L calculation.

Keep an item's old buy fills when it leaves the schedule. Use those fills if
the item returns within `BuyLimitWindowHours`.

`PrefilterItem.Limit` supplies the item metadata in this mode. A missing mapping
limit therefore becomes `DefaultBuyLimit`. A zero or negative limit still
fails the structural gate.

### Phase 7: expose the mode at the CLI boundary

Add this flag:

```text
--universe top-volume|prefilter
```

Use `top-volume` as the initial default.

Allow `--universe` only with `--source db`.

Reject `--universe prefilter` with `--item-ids`. An explicit item list and a
historical prefilter are different universe definitions.

Reject an unknown `UniverseMode` inside `backtest.Run`. Do not rely only on CLI
validation.

Add an experiment-only audit flag:

```text
--admission-audit <comma-separated-item-ids>
```

Thread the IDs through:

```go
Options.AdmissionAuditIDs []int64
Result.AdmissionAudit     []AdmissionAuditRow `json:"admission_audit,omitempty"`
```

`AdmissionAuditRow` adds the epoch, the `topN` rank, and the final admitted
value to `evaluate.PrefilterAudit`.

Allow the flag only with `--source db --universe prefilter`. Do not add a
config key.

Print the admission epoch range, item-count range, union size, and schedule
hash in text mode.

Keep the existing `dbNote` unchanged in `top-volume` mode. Add a separate note
for `prefilter` mode. The new note must say:

- Admission uses completed historical hours.
- The replay still omits staleness and divergence checks.
- The 1h evaluation series is still synthesized from 5-minute data.

### Phase 8: enforce the warm-up rule

The first collected timestamp can occur inside an hour. Do not count that
partial hour as the start of a full 168-hour admission window.

Compute:

```text
firstWholeHour       = ceilToHour(firstTS)
firstAdmissionEpoch  = firstWholeHour + PrefilterWindowHours
firstEvaluationStart = firstTS + LookbackHours
minimumCycleStart    = max(firstAdmissionEpoch, firstEvaluationStart)
```

If `firstTS` is already hour-aligned, `ceilToHour(firstTS)` returns `firstTS`.

For a sweep, choose `S0` from the common decision grid at or after
`minimumCycleStart`. Use a point on the widest arm's grid when the shorter arm
grids divide it.

Reject a prefilter replay whose requested `--start-ts` precedes this bound.
Name the first valid timestamp in the error.

Update the sweep protocol in `plans/done/2026_08_30-sweep-pinned-span.md`. The warm-up is the
maximum of the evaluation and admission lookbacks. It is not their sum.
Hour alignment and decision-grid alignment still apply.

## Validation

### Shared prefilter

1. Run all current prefilter fixtures without changes to their expected
   results.
2. Prove that the live `Prefilter` wrapper and `PrefilterFromMetrics` return
   identical output for the same prepared inputs.
3. Cover blacklist, members status, nil limits, zero limits, stable ties,
   `MaxPrefilterItems`, and the `topN` cut.

### Hourly cache

1. Build a fixture DB with full hours, sparse items, empty sides, and boundary
   rows.
2. Compare `cache.Slice(a, b)` with
   `Store.HourlyMetrics(a, b-1, itemIDs, bidQ)`.
3. Use many random hour-aligned `(a, b, itemIDs)` inputs.
4. Require `reflect.DeepEqual`, including timestamps and side volumes.
5. Prove that unaligned bounds and a different `bidQ` return errors.

Do not test arbitrary non-hour bounds. The cache does not support them.

### Causality and fallback

1. Put an extreme row at `ts == h`.
2. Prove that it does not change admission at `h`.
3. Prove that it can change admission at `h + 1h`.
4. Give an item 1 to 23 history hours and a passing last-hour snapshot.
5. Prove that the item uses the `1h` path.
6. Remove its last-hour snapshot and prove that the fallback fails.
7. Prove that the first accepted epoch uses 168 complete clock hours.

### Compatibility mode

1. Build a baseline binary before the change.
2. Run a pinned `UniverseTopVolume` replay before and after the change.
3. Require byte-identical JSON.
4. Require identical `Items` membership and order.
5. Run the current unit, parity, and e2e suites.

### Schedule identity

1. Build the same schedule twice and require the same SHA-256 value.
2. Change one epoch's item order and require a different hash.
3. Run two horizon arms over one pinned `S0`, `EndTS`, and
   `LastDecisionTS`.
4. Require identical `AdmissionSummary` values and `UniverseSize`.
5. Keep the existing checks for `StartTS`, `LastDecisionTS`, and the right-edge
   landing rule.

### Historical admission audit

Audit several epochs, not only the current market.

For Wizard boots, Verac's items, and the current `misses` earners, report
whether each item passed admission. If one did not pass, report the historical
gate or truncation reason.

Audit Topaz ring too. Do not require it to fail the prefilter. It is acceptable
for it to enter admission and then lose in full evaluation or score ranking.
It must not become a high-ranked selected trade without evidence that its old
thin-book failure has changed.

### Before-and-after measurement

Use the `ab-compare` workflow after the new mode works.

Run both universe modes over one pinned span and one fixed horizon. Report:

- Admission union size.
- Admission count range.
- Selected item membership.
- `GPPerSlotH`.
- Buy touch and mean buy fraction.
- Sell touch and mean sell fraction.
- Profitable-cycle fraction.
- Maximum drawdown.

Then compare at least two horizon arms under `UniversePrefilter`. Report whether
the horizon ranking changes.

Do not predict the direction before this measurement.

Use disjoint time spans or a block bootstrap for the final horizon decision.
Do not reuse confidence claims from the volume-selected panel.

## Default change

Ship `UniversePrefilter` as an opt-in mode first.

Keep `UniverseTopVolume` as the `UniverseMode` zero value permanently. This
preserves old package callers and stored commands.

After validation, change only the CLI default to `prefilter` in a separate
commit if the evidence supports it. Keep `--universe top-volume` available for
old report reproduction.

Record the before-and-after table in `tuning/CHANGELOG.md` before changing the
CLI default. The entry must state that old DB backtest numbers used a different
universe.

## Risks and limits

- The replay uses the current wiki mapping. It has no historical mapping
  snapshots. Old buy limits and members flags can therefore differ from their
  historical values.
- Completed-hour admission is up to one hour stale relative to the live path.
  This effect has no fixed direction.
- Collection gaps reduce the number of observed hours. The existing prefilter
  counts observed rows, so a broad DB outage can change the persistence
  denominator. Report DB coverage with the experiment.
- A dynamic universe changes the sample and its uncertainty. Recompute all
  intervals.
- The hourly cache adds memory use. It stores one metric per observed item and
  hour, not every raw 5-minute row.
- Separate CLI runs rebuild the schedule. The schedule hash proves identity;
  it does not share memory across processes.
- This change removes lookahead from admission only. The existing replay rules
  still own evaluation history, outcome windows, fills, and P&L.

## Non-goals

- Do not change prefilter constants or operator config keys.
- Do not change the evaluator, sizing model, fill model, or allocation model.
- Do not add historical staleness or divergence checks.
- Do not make `--source api` a long historical replay.
- Do not reproduce the live partial hour. Use the causal completed-hour rule.
- Do not remove the volume-selected compatibility mode.
