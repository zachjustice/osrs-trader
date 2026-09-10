# Reconstruct fill curves from offer observations

Status: COMPLETE (2026-09-10). `flip calibrate-fill` now reconstructs arbitrary
horizon quantities from the append-only RuneLite observation ledger, preserves
literal intervals and visible observation gaps, retains the old wider bounds
for legacy offers, and reports the legacy completed-within cohort separately.
Commit: this task's `Reconstruct observed fill curves` commit.

All four prerequisites were complete before implementation:

1. `plans/done/2026_08_30-test-calibrate-market-coverage.md`;
2. `plans/done/2026_08_30-test-calibrate-posting-bucket.md`;
3. `plans/done/2026_09_09-calibrate-offer-observation-storage.md`;
4. `plans/done/2026_09_09-runelite-offer-observation-ledger.md`.

This task changes the calibration instrument only. It does not select or change
queue-share constants.

## Goal

Use the append-only RuneLite observation ledger to bound the cumulative filled
quantity at any requested leg horizon. Keep the current wider bounds for legacy
offers and for horizons crossed by an observation gap.

Do not materialize one row per current tier. Derive five-minute bucket totals,
arbitrary horizon outcomes, and fill curves from raw cumulative observations at
query time.

## Reconstructing a horizon

For an offer posted at `posted_at_ms`, let the requested boundary be
`posted_at_ms + horizon`.

- The greatest cumulative quantity observed at or before the boundary is the
  realized lower bound.
- The smallest cumulative quantity observed after the boundary is the realized
  upper bound.
- If the two quantities are equal, the horizon quantity is exact.
- If they differ, preserve that narrower interval. Do not choose one endpoint.
- If RuneLite observation coverage has a gap across the boundary, mark it and
  use only what the durable observations prove.
- A non-cancelled terminal state observed by the boundary has an exact final
  quantity. A terminal state first observed after login proves only that the
  offer was complete by the later observation time; it does not reveal when the
  offer completed during the offline gap.
- An offer cancelled before the boundary did not receive full exposure and
  remains excluded from rate selection.

Treat `observed_at_ms` as the time RuneLite saw the cumulative value. Do not
claim it is the exact game-server trade time. Never spread a cumulative change
uniformly across the time since the prior observation.

For a five-minute derived series, use the same half-open UTC market buckets as
the Wiki data. Record an unknown bucket when the observation ledger cannot prove
continuity. An absent observation is not automatically a zero-fill bucket.

## Calibration output

For each leg and requested horizon, report:

- offers with exact horizon quantities;
- offers with bounded horizon quantities;
- offers with observation gaps;
- early cancellations;
- item count;
- `(item_id, UTC day)` cluster count;
- the zero-bias capture-rate interval allowed by the realized quantity bounds;
- bias bounds at every candidate rate;
- an item-day block-bootstrap 95% confidence interval when exact outcomes alone
  identify a rate;
- the legacy completed-within diagnostic for historical comparison.

The bootstrap must resample whole `(item_id, UTC day)` groups. Offers for the
same item on the same day stay together in each replicate. Continue to select by
zero bias, not by minimum MAE.

Support any positive `--buy-horizon` and `--sell-horizon`. It is acceptable to
add a report mode for all current configured horizons, but derive that list from
resolved `trade_horizon_minutes`. The raw observation contract must remain
independent of that list.

## Tests

Pin these cases:

- equal observations around a boundary produce an exact partial quantity;
- different quantities around a boundary produce the literal lower and upper
  bounds;
- zero and full quantities remain valid observations;
- a terminal state observed before the boundary is exact;
- a terminal state first observed after an offline gap does not receive an
  invented completion time;
- a late terminal quantity does not become the horizon quantity;
- an observation gap remains visible and does not become zero fill;
- an early cancellation remains excluded;
- legacy offers retain the old censoring bounds;
- derived five-minute buckets use fixed UTC half-open boundaries;
- item-day bootstrap sampling keeps each cluster together;
- JSON and human output label exact, bounded, gap, and selected cohorts clearly;
- an arbitrary horizon not present in config can be evaluated from the same raw
  observations.

Update CLI e2e fixtures and Swagger only if their public contracts change.

## Validation

Run:

```sh
go test -count=1 ./internal/store ./internal/calibrate ./internal/tradelog/offers
go vet ./...
cd e2e && go test ./...
```

Run one frozen audit against legacy data and show that it retains bounds rather
than inventing observations. Run a fixture audit with fill-change and unchanged
snapshot rows and record its exact and bounded cohorts.

Do not change `BuyQueueShare`, `SellQueueShare`, or `CandidateRates`.

## Implementation evidence

`internal/calibrate` bulk-loads observations grouped by offer, then derives the
greatest cumulative quantity seen at or before each requested boundary and the
smallest seen after it. Equal values and non-cancelled terminal states observed
by the boundary are exact. Different values remain literal bounds. A missing
five-minute RuneLite snapshot boundary is counted as an observation gap; later
terminal rows remain upper bounds and never acquire an invented completion
time. Early cancellations remain excluded. Offers without observations take
the unchanged legacy path: completed-within quantities are exact and later/open
quantities retain `[0, latest/final]` censoring.

The same raw rows support any positive leg horizon. The derived fill series
uses fixed UTC half-open five-minute buckets. It assigns a cumulative change to
the bucket where RuneLite observed it only when continuity is known; a change
spanning missing snapshots produces unknown buckets and is never spread across
the gap.

The report now labels exact, bounded, observation-gap, early-cancellation,
selected-item, and `(item_id, UTC day)` cluster counts. It prints bias bounds at
every unchanged `CandidateRates` value, the zero-bias interval admitted by all
quantity bounds, and an item-day block-bootstrap CI only for exact outcomes.
The old completed-within sweep and linear sensitivity remain explicitly marked
as legacy diagnostics.

Frozen legacy audit (same copied database for both binaries, 1.5h per leg,
`end-ts=1788998400`) showed no change to the old censoring results:

| leg | before exact / bounded / selected | after exact / bounded / selected | pinned bias bound |
|---|---:|---:|---:|
| buy | 468 / 203 / 671 | 468 / 203 / 671 | c=0.10: -0.1651..0.0005 |
| sell | 735 / 178 / 913 | 735 / 178 / 913 | c=0.20: -0.0705..0.0345 |

The black-box raw-observation fixture includes fill-change and unchanged
snapshot rows. At 0.25h it asserts 1 exact, 2 bounded, 1 observation gap, 1
early cancellation, 3 selected items, and 3 item-day clusters. Re-running the
same raw ledger at the unconfigured 0.125h horizon succeeds without any
materialized tier row.

Verification (2026-09-10):

```sh
go test -count=1 ./internal/store ./internal/calibrate ./internal/tradelog/offers
go vet ./...
cd e2e && go test -count=1 ./...
cd e2e && go test -count=1 -run TestCalibrateFillReconstructsRawObservationCohorts -v .
git diff --check
```

All commands pass. The full e2e suite completed in 36.214s. `BuyQueueShare`,
`SellQueueShare`, and `CandidateRates` are unchanged; this commit changes the
calibration instrument only.
