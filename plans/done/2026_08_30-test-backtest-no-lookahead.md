# Remove future information from backtest universe selection

## Status

DONE. Implemented and validated 2026-09-09; see
`plans/done/2026_09_09-test-backtest-no-lookahead-log.md`.

## Verification status

CONFIRMED, with a source-specific distinction. `PLAN.md` requires each simulated cycle to run on data available at that time only. Evaluation inside a cycle already slices 5-minute history at `t0` and `sliceCompletedHours` rejects a straddling 1-hour bucket. Universe selection happens earlier and does not meet that contract.

DB mode calls `TopItemsByVolume(firstTS, lastTS, topN)` once in `runDBWithStart`. `lastTS` is the end of the entire requested replay, so volume occurring after an early cycle can decide whether an item is loaded and evaluated in that cycle. API mode calls `evaluate.Prefilter` once with the current `/1h` snapshot, current `market.db`, and `clock.Now`, then replays past cycles over that present-day universe. Both are selection lookahead relative to a historical strategy replay even though neither passes future buckets into `Evaluate` itself.

API mode cannot reconstruct a historical full-market prefilter from the endpoints it currently fetches. `/1h` is a current cross-section, and fetching per-item historical series only after that cross-section has selected the items cannot recover items excluded by today's market. The implementation must not pretend that an API no-lookahead test can solve this information limit.

## Intended contract

DB mode is the authoritative causal backtest. For each cycle, its `topN` universe is the highest-volume set measured only over completed buckets before that cycle. Appending or changing buckets after a cycle must not change that cycle's candidate IDs or trace.

API mode remains a shallow calibration replay over a present-day selected panel. Its note, package documentation, and CLI help must say that explicitly and must stop making an unqualified no-lookahead claim about candidate selection. Within each already-selected item, evaluation must continue to use only completed pre-cycle buckets. Making API mode a causal universe replay would require a different historical full-market data source and is not part of this change.

Use the trailing `evaluate.LookbackHours` before each cycle as the DB volume-ranking window. End it at `t0-1`, not at `t0`, because a row stamped at the decision time is not prior evidence. Break equal-volume ties by ascending item ID so repeated runs are stable. An explicit `--item-ids` experiment is already a caller-supplied panel and must bypass per-cycle volume selection unchanged.

## Implementation plan

Refactor cycle-boundary construction out of `replayWithStart` into a package helper that can be used before item loading. In `runDBWithStart`, construct the requested cycle starts from coverage and the configured windows. For a normal top-N run, query `Store.TopItemsByVolume` for each cycle over `[max(firstTS, t0-lookbackS), t0-1]`, preserve the returned order for that cycle, and take the union of those IDs only for bulk `LoadAllSeries`. Pass the per-cycle allowed-ID schedule into the replay. At each `t0`, evaluate only IDs on that cycle's schedule. The score-ranked allocation can still rank the resulting evaluations; the volume order is a universe-selection rule, not the final trade ranking.

Change `internal/store.TopItemsByVolume` to add `item_id ASC` after volume descending. Do not add a new configuration key for the ranking window. Do not use the full replay end as an input to any early-cycle universe query.

Update `internal/backtest/backtest.go`, `internal/backtest/api.go`, `internal/backtest/db.go`, and the `apiNote` text to distinguish causal evaluation history from present-panel selection. Adjust the `--source` help in `cmd/flip/backtest.go` if needed so `api` is described as shallow current-universe calibration and `db` as historical replay. Do not rename the command or remove API mode in this change.

## Tests

Add one no-lookahead regression in `internal/backtest/db_test.go` around the new per-cycle selector. Seed item 1 with enough volume before an early `t0` to rank first. Seed item 2 with less prior volume, then append a very large item-2 bucket strictly after `t0`. Run selection before and after the append and require the early cycle's ordered IDs to be identical and to begin with item 1. Also require a later cycle whose lookback includes the appended bucket to rank item 2 first. This single relational test proves both exclusion of future data and inclusion once that data becomes historical; it is stronger and smaller than a duplicated exact-volume fixture.

Keep `TestSliceCompletedHoursExcludesStraddlingBucket`. Do not add an API test that mutates the current `/1h` snapshot and expects past candidate IDs to remain fixed; the documented current-panel API contract makes that assertion false by design. A second test is warranted only if the replay integration can accidentally ignore the selector schedule after the selector unit test passes. In that case, use a small DB integration fixture and compare trace lines at or before a cutoff before and after future rows are added. Compare item ID, buy, sell, and quantity, not aggregate cycle counts from the extended dataset.

## Sequence, scope, and validation

Implement deterministic store ordering first, then cycle-boundary extraction, then the DB schedule, then replay consumption, and finally documentation. Preserve period semantics: history before `--start-ts` remains usable as lookback, but candidate schedules and reported traces begin at the requested start. Preserve `--end-ts` as a hard information boundary.

This plan does not change `Evaluate`, price estimators, fill simulation, or the operator's strategy. It fixes experimental validity and may change DB backtest populations and all aggregate baselines. Rebaseline only backtest fixtures whose candidate selection actually changed, with visible diffs and an explanation. API results remain selection-biased and must be labeled, not silently compared as if fixed.

Run `go test ./internal/store ./internal/backtest`, `go test ./internal/...`, `go vet ./...`, and the full e2e module. Run one pinned DB replay twice, append only post-cutoff data, and compare pre-cutoff JSON traces. The recommended implementer is `gpt-5.6-sol` at xhigh effort because this changes the historical sampling design and the boundary between storage and replay.
