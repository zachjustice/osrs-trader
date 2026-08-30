# The offline replay trades a universe the tool would never have suggested

Read `CLAUDE.md` first. This is one of four documents that make a
buy/sell-horizon parameter sweep trustworthy; the others are
`plans/sweep-slot-accounting.md`, `plans/sweep-recency-half-life.md` and
`plans/sweep-pinned-span.md`. This one depends on the `Options` refactor in
the last of those.

## The problem, in one line

`--source db` picks its item universe by total volume over the period it is
about to replay, so it never runs the admission logic the operator's
shortlist is actually built from — and it picks by peeking at the answer.

## The mechanism

`runDBWithStart` (`internal/backtest/db.go:146`) selects the universe as:

    itemIDs, err = st.TopItemsByVolume(firstTS, lastTS, topN)

`[firstTS, lastTS]` is the whole collected span, which is the span being
replayed. Items are chosen because they were liquid during the period whose
outcomes are then scored. Every item that got quiet is absent from the
universe, so its bad cycles are never counted. This inflates every absolute
number the DB replay produces.

It then drops any item whose mapping entry carries a nil or zero buy limit
(`db.go:192`), where live gives it `DefaultBuyLimit` = 100
(`internal/evaluate/constants.go:149`) precisely because a missing limit
means "unknown", not "untradeable" — a 2026-08-16 changelog entry exists
for that decision, and the replay predates it.

Nothing else from the admission path runs at all: no blacklist, no
`members` filter, no `MinHourlyEdgeGP` = 25,000 edge-flow gate, no
multi-hour persistence gate over `PrefilterWindowHours` = 168h, no
`MaxPrefilterItems` = 200 cap, no `EdgeFlow` ordering. The `ab-compare`
skill already states the consequence flatly: "the `--source db` backtest
cannot see" prefilter changes.

`--source api` is not a substitute. It runs the real `evaluate.Prefilter`
(`internal/backtest/api.go:144`) — but at `clock.Now()`, on ~30h of 5m
history. It is a check on today's admission, not a historical replay, and
it cannot score a 24-day sweep.

## What this does and does not do to a horizon sweep

Be precise about it, because the honest version is narrower than it first
looks. `evaluate.Prefilter`'s gates are horizon-INDEPENDENT — per-hour
normalised, over a fixed `PrefilterWindowHours` lookback
(`cmd/flip/pipeline.go:67`, which is why one prefilter pass serves every
tier). So the admit set is the SAME for every arm, and fixing it does not
change one arm's admission relative to another's.

What it changes is the universe's COMPOSITION, and composition interacts
with the horizon. `TopItemsByVolume` yields the most-traded items in the
game — the arm that wins on a panel of ultra-liquid runes and bolts is not
necessarily the arm that wins on the panel the operator is shown, which is
edge-flow ranked and includes thin, high-margin items that need hours to
fill. A sweep on the wrong panel answers the wrong question, and it answers
it in a direction that predictably favours short horizons.

So this is not a bias-cancellation argument. It is a validity argument: the
sweep should be run over the items the tool would have recommended.

## The three candidate fixes

**(A) Cross-check the winner under `--source api`.** What the previous
answer suggested; too weak, for the reasons above.

**(B) Freeze one historical admit set at the sweep's start and use it for
every cycle and every arm.** Cheap, removes the lookahead, and captures
most of the composition benefit. Its flaw is that admission drifts — over
24 days an item's edge flow moves in and out of the gate repeatedly — and,
decisively, it needs *the same machinery* as (C): computing one historical
admit set means running `Prefilter` against stored history at a past
timestamp. Once that exists, doing it repeatedly is nearly free.

**(C) Run the real prefilter at each replay epoch.** This is the change.

(C) is feasible because `Prefilter` is already a pure function of
`(mapping, oneHour, cfg, MarketStore, now)` (`evaluate/prefilter.go:182`),
`MarketStore` is a ONE-METHOD interface (`prefilter.go:59`), and the method
it needs — `HourlyMetrics` — reads exactly the table the replay already
depends on. Nothing needs to be re-derived or re-implemented; the shipped
admission function runs unmodified, at a historical `now`.

## The design

**Epochs are whole hours, and the window is whole hours.** Run the
prefilter at each hour boundary `h`, over `[h - 168h, h)`. A cycle starting
at `t0` uses the admit set of the last hour boundary at or before `t0`.

This is not an approximation for convenience; it is what removes a
lookahead bug. Live, `Prefilter` is called with `now` mid-hour, and the
straddling hour contains only data up to `now`. In replay, market.db holds
that whole hour, so slicing `[now - 168h, now]` on 5m timestamps would feed
the gate buckets from AFTER the decision — the identical defect
`sliceCompletedHours` (`replay.go:64`) was written to kill on the 1h
series, described there as "a real lookahead bug". Ending the window at a
completed hour boundary makes the straddling hour impossible. The cost is a
prefilter that is up to one hour stale out of a 168-hour lookback; the
direction is conservative.

**Phase 1 — timestamp the hourly rollup.** Add `TS int64` to
`store.HourlyMetric` (`internal/store/store.go:138`), set from the `hour`
the accumulator already computes (`store.go:333`). Today the returned
slices carry no timestamps and silently omit hours with no rows, so a
caller cannot slice them by time — which is the only reason a replay would
be tempted to re-implement the rollup. One additive field removes that
temptation. `hourAccum`/`metric` stay the single rollup implementation.

**Phase 2 — a sliceable, preloaded hourly source.** In `internal/store`,
beside the SQL method so they share `hourAccum`:

    // HourlyCache is a preloaded HourlyMetrics source for offline replay:
    // one streaming pass over five_minute, then exact whole-hour slices.
    // It satisfies evaluate.MarketStore, so a historical prefilter runs the
    // shipped Prefilter unmodified.
    func (s *Store) LoadHourlyCache(startTS, endTS int64, bidQ float64) (*HourlyCache, error)
    func (c *HourlyCache) HourlyMetrics(startTS, endTS int64, itemIDs []int64, bidQ float64) (map[int64][]HourlyMetric, error)

Sizing, on the current 223MB market.db: ~1,619 items × ~576 hours ≈ 933k
`HourlyMetric` values, tens of megabytes. The 11.2M raw 5m rows are
streamed, never held. `bidQ` is fixed at load time
(`PrefilterBidQuantile` = 0.30); a mismatched `bidQ` at query time must
error rather than silently answer for the wrong quantile.

**Phase 3 — a prefiltered universe mode.** Add to the `Options` struct from
`plans/sweep-pinned-span.md`:

    // Universe selects how the DB replay chooses what to consider.
    //   UniverseTopVolume -- TopItemsByVolume over the replay span. The
    //     historical default. Fast, lookahead-selected, and admission-free.
    //   UniversePrefilter -- evaluate.Prefilter at each hour boundary, over
    //     stored history strictly before it. What the operator is shown.
    Universe UniverseMode

Under `UniversePrefilter`, per epoch: call `evaluate.Prefilter(mapping,
nil, cfg, cache, float64(h))`, keep the result in prefilter order, truncate
to `topN` as `runAPI` does (`api.go:148`), and cache it by `h` — the admit
set is horizon-independent, so ONE epoch pass serves every arm of a sweep.
Cycles read their epoch's list; the replay's item order becomes edge-flow
descending, matching live. `PrefilterItem.Limit` already carries
`DefaultBuyLimit`, so the `db.go:192` drop disappears with it.

Passing `nil` for the `oneHour` snapshot is deliberate: the fallback gate
only fires for items with fewer than `PrefilterMinHistoryHours` = 24 stored
hours (`prefilter.go:221`), and every epoch requires 168h of history, so an
item either has full history or has no data to replay. Assert this rather
than assume it — count fallback-path items per epoch and fail the run if it
is nonzero.

**Phase 4 — flip the default after validation, not before.** Ship
`UniverseTopVolume` as the default first. Changing it invalidates every
backtest number in `tuning/CHANGELOG.md`, and that deserves its own entry
with a before/after table rather than being a side effect of a sweep.

## Validation

1. `HourlyCache.HourlyMetrics` vs `Store.HourlyMetrics`: `reflect.DeepEqual`
   over several random `(start, end, itemIDs)` triples on a fixture DB.
   This is the load-bearing test — everything else assumes the two rollups
   are the same rollup.
2. `UniverseTopVolume` reports are byte-identical to today's, including
   `Items` membership and order.
3. The first usable epoch is `firstTS + 168h`; a `--start-ts` earlier than
   that errors (per `plans/sweep-pinned-span.md`'s fail-loud rule) rather
   than running with a short prefilter window. On 24 days collected this
   leaves ~17 days of epochs, ~15 after the widest arm's outcome span.
4. Admit-set sanity against the `ab-compare` skill's named items: the
   reference false positive (Topaz ring, 17% ask coverage) must be absent
   from a spot-checked epoch; the operator's valued thin gear must be
   present or its rejection must be explainable via `flip explain`.
5. Report both universes for one horizon over one pinned span. The
   difference is expected and is the point; what must be reported is the
   direction, and whether the ranking of two horizons changes with the
   panel.

## Risks and non-goals

- **This narrows the panel.** `MaxPrefilterItems` = 200 per epoch, further
  truncated to `topN`. Fewer items means noisier cycle P&L. That is the
  correct trade — a precise answer about the wrong universe is worthless —
  but the confidence intervals must be recomputed, not inherited.
- **It does not make the DB replay a live simulator.** Staleness and
  divergence checks still do not run (`dbNote`), the 1h series is still
  synthesized from 5m, and the prefilter is up to one hour stale. `Note`
  must be updated to say which of those changed.
- **The lookahead is removed from universe SELECTION, not from everything
  else.** `evaluate.LookbackHours` slicing and `sliceCompletedHours`
  already handle the per-cycle side; nothing here weakens them.
- Under `UniverseTopVolume` nothing changes at all, so the historical
  numbers stay reproducible from the same binary.
