# Make the top-volume backtest universe independent of the horizon

## Status

COMMIT 1 DONE (2026-09-10). COMMIT 2 DONE (2026-09-10), with one validation
step outstanding — see below. Commit 3 NOT STARTED.
Found by code review of `2ed544c` on 2026-09-09.

### Commit 2 — the proof

`Result.UniverseSHA256` (nullable) now carries the identity of the ordered
per-hour candidate schedule that `UniverseSize` only counts the union of. BOTH
DB modes set it — prefilter mode from the value its `AdmissionSummary` already
computes, so the two fields cannot disagree — and compatibility mode
(`--source api`, `--item-ids`) leaves it nil, where the caller stated the panel
and there is no schedule to identify.

`admissionScheduleSHA256` is now `scheduleSHA256(keys, schedule)`: it takes an
ordered key slice instead of walking the epoch range itself, and `hourlyEpochs`
is the one place that walk lives, shared by `buildHistoricalAdmission`,
`buildTopVolumeSchedule` and the hash. The byte layout is unchanged.

`verifyHorizonMatrix` asserts `UniverseSHA256` equality for both modes, KEEPING
the `UniverseSize` check beside it; the report's "fixed top-volume universe"
line now says what the universe actually is (hourly top-N, union, SHA-256).
The CLI prints `Universe: union N items   SHA-256: ...` for a top-volume DB
replay; a prefilter replay's Admission line already carried the same hash, so
it is not printed twice.

Verification:

- The byte-layout contract holds against a value stored in an existing sweep
  log, checked rather than assumed. A throwaway test rebuilt span-1's prefilter
  admission over `data/market.db` and reproduced
  `805e4e275945532200511b78f953d091fe4c863570910812a901d20da11e244e` from
  `plans/done/2026_09_08-sweep-horizon-matrix-log.md` EXACTLY, along with its
  227 epochs, `1786597200..1787410800`, 200..200 items/epoch and 260-item
  union. Two things were needed to get there and both are worth recording.
  First, the hash only reproduces under the config that sweep recorded in its
  own `identity.json` (`blacklist_ids: []`); today's `config.yaml` blacklists
  six high-volume items, which legitimately moves the admitted order and
  produced `93f79263...`. A sweep hash identifies a schedule, and the operator
  config is one of that schedule's inputs. Second, the same throwaway ran the
  PRE-generalisation implementation verbatim against the same 227-epoch
  schedule and got the identical digest, so layout-preservation is demonstrated
  independently of whether the inputs drifted.
- `TestScheduleSHA256ByteLayoutIsFrozen` pins the layout in the committed suite
  against a byte stream written by hand in the test, not against a value this
  package produced.
- `TestScheduleSHA256IsCanonical` covers stability across repeated calls, map
  iteration order, per-epoch reordering, empty epochs, and a truncated key list.
- `TestTopVolumeUniverseSHA256TracksScheduleOrder` appends a real bucket that
  flips an epoch's volume ranking and requires the hash to move while the union
  does NOT — which is the case for keeping both checks in the sweep.
- `TestRunDBTopVolumeReportsTheScheduleItReplayed` and the prefilter two-arm
  test check `Run`'s reported field against the schedule actually built.
- e2e: `TestBacktestDBUniverseIdentityIsHorizonIndependent` is the black-box
  form of the whole plan — two CLI arms over one pinned span (30-minute tier,
  41 cycles; 120-minute tier, 11 cycles) report the identical
  `universe_sha256` `d782a6c9...` and universe size 52. Prefilter mode's
  `universe_sha256` is asserted equal to its admission hash, and the
  `--item-ids` path is asserted to omit the field.
- `go vet ./...`, `go test ./internal/...` and the full `e2e` module pass.

OUTSTANDING: "run the sweep once on real data with a reduced grid and confirm
the top-volume control arm now PASSES its comparability check" did NOT
complete. Two attempts against `data/market.db`, both one span (span-1) with
the driver temporarily reduced: `{0.25, 3}` ran ~75 minutes without finishing
either H=0.25 cell, and `{1.5, 3}` ran ~50 minutes without finishing either
H=1.5 cell. The driver was restored unmodified and nothing from those runs is
committed.

The per-epoch schedule SQL is NOT the cause, measured rather than assumed: one
`TopItemsByVolume` query over a 24h window on this store is 0.34s wall
including process start, so 227 epochs is about 77 seconds of a cell. The cost
is in the replay itself. Note the 90s/cell in the horizon-matrix log is not a
comparable baseline — that control ran at `60b4dd36`, before per-cycle
selection, the persistent portfolio and sequential buy-then-sell. Anyone
picking this up should either budget hours for the confirmation or land commit
3 first.

### Commit 1 — H-independent schedule

`buildTopVolumeSchedule` now takes an hourly epoch range instead of
`cycleStarts` and ranks over `[max(firstTS, epoch-lookback), epoch-1]`;
`scheduleEpochRange` derives that range from the caller's pins (falling back
to the grid only when a pin is missing) and is shared by BOTH universe
modes, so `runDBPrefilter` and `runDBWithStart` cannot drift apart;
`replayOnGrid`'s `scheduleKey` is `floorToHour`; `exactCycleKey` is deleted.

Verification, on `data/market.db` over the sweep's own span-1
(`start_ts=1786598700`, `last_decision_ts=1787412300`, `--top-n 200`) and
its own six horizons — the same measurement the table below reports as
BEFORE:

| H | cycles | epochs | universe_size | schedule sha256 (first 8B) |
|---|---|---|---|---|
| 0.25 | 905 | 227 | 256 | e8e83ab1e3543b7a |
| 0.5 | 453 | 227 | 256 | e8e83ab1e3543b7a |
| 1.5 | 151 | 227 | 256 | e8e83ab1e3543b7a |
| 2 | 114 | 227 | 256 | e8e83ab1e3543b7a |
| 2.5 | 91 | 227 | 256 | e8e83ab1e3543b7a |
| 3 | 76 | 227 | 256 | e8e83ab1e3543b7a |

One universe across all six arms, byte-identical schedules, and `Cycles`
still differing as it legitimately should. (That hash was computed by a
throwaway test, not by shipped code — the reported `UniverseSHA256` is
commit 2's job.)

Tests: `TestBuildTopVolumeScheduleExcludesFutureVolume` moved to hour-aligned
timestamps and `[lo, epoch-1]`, asserting the same three properties (no
lookahead, exclusive right edge, admitted once historical).
`TestTopVolumeScheduleIsIndependentOfHorizon` is new and is the invariant the
sweep rests on: it walks `buildDecisionGrid` → `scheduleEpochRange` →
`buildTopVolumeSchedule` at H=0.25 and H=3 over one pinned span and requires
the schedules to be deeply equal. It is not vacuous — the seeded volume
ranking turns over mid-span (asserted), and emulating the old exact-cycle
keying on the same seed produces 81 entries against 7.

`go vet ./...`, `go test ./internal/...` and the full `e2e` module all pass
with NO fixture re-baseline, which this plan expected to need one. The
reason, checked rather than assumed: `replay_core_parity.json` drives
`replay`, which takes a caller-stated panel and never builds a schedule at
all, and the e2e DB replay seeds 52 distinct items against a default
`--top-n 75`, so every epoch's top-N is the same full set and the replay is
score-ranked, leaving per-epoch ORDER unable to move allocation. A real
store with more items than `--top-n` would move; this fixture cannot.

An earlier draft of this plan proposed adding a schedule hash and pinning
that instead of `universe_size`. That was wrong, and the reason is worth
recording: a hash only DETECTS a difference. The universes genuinely differ
between arms, so a correct hash check would make the sweep fail honestly
rather than make it work. The fix has to remove the difference. The hash is
worth adding afterwards, as proof, but it is the second step and not the
point.

## The problem

Read this part first. The rest of the file assumes you already have it.

A horizon sweep runs the same replay many times with different horizon (H)
and sell window (S), then compares the results. That comparison is only
meaningful if every arm scored the SAME set of items. An arm scored on a
different universe is not a comparison.

`--universe top-volume` no longer holds that property.

Commit `2ed544c` made the universe causal, which was correct and necessary.
Each cycle now ranks items over its own trailing 24h window ending at
`t0-1`. But it keyed that schedule on the EXACT CYCLE START
(`exactCycleKey`), and the cycle grid steps by H. So a different horizon
produces a different set of decision points, which produces a different
schedule, which produces a different universe.

Measured on `data/market.db`, over the sweep's own span-1, its own
`--top-n 200`, and its own six horizons:

| H | cycles | universe_size |
|---|---|---|
| 0.25 | 905 | 257 |
| 0.5 | 453 | 257 |
| 1.5 | 151 | 256 |
| 2 | 114 | 255 |
| 2.5 | 91 | 255 |
| 3 | 76 | 255 |

Six arms, three different universes. Note also that 255 is not 200:
`universe_size` reports the UNION across cycles, so it no longer reports the
input the caller asked for either.

### What the check does NOT forbid

Worth stating plainly, because the obvious objection is a good one: surely a
longer horizon SHOULD let you trade items a shorter one cannot?

Yes, and the check does not stand in the way of that. There are two layers,
and H matters in only one.

**Selection** decides which items are OFFERED to each cycle. Top-volume mode
ranks by traded volume over a fixed 24h window; prefilter mode runs the
shared prefilter over a fixed 168h window. Neither reads `HorizonHours` or
`SellWindowHours` — `internal/evaluate/prefilter.go` never mentions them, and
`buildTopVolumeSchedule` uses a fixed window and a fixed top-N. Nothing
about a 3-hour horizon makes an item more liquid over the previous 24 hours.

**Evaluation** decides which offered items are actually TRADED and at what
size. This depends on H heavily and correctly: a longer buy window raises
the fill probability, a longer sell window raises the chance the sell
clears. An item that fails the expected-fill gate at 30 minutes and passes
at 3 hours is this layer working as designed.

The check pins selection only. `Result`'s own doc comment says so:
`UniverseSize` is "how many items were offered to the selection loop, as
opposed to len(Items), which counts only the ones some cycle CHOSE", and
"EndTS, Cycles and Items all legitimately differ between arms".
`verifyHorizonMatrix` asserts nothing about `Items`, `Cycles` or `Total`.

So "the 3-hour arm traded item D and the 30-minute arm did not" is a
permitted and desirable result. It is the finding.

What the current code produces instead is: item D is never OFFERED to the
30-minute arm, because the 3-hour grid happened to sample 10:45 and the
30-minute grid did not. Now the 30-minute arm could not have traded D even
if 30 minutes were ample. That is a coin flip about grid alignment wearing
the costume of a strategy result.

### What this blocks

`sweep_horizon_matrix_test.go:191`:

    if err := verifyHorizonMatrix(setup.Universe, cells); err != nil {
        t.Fatalf("comparability invariant failed; refusing to write summary: %v", err)
    }

Be precise about what this costs, because the obvious reading is wrong.

No work is lost. `runHorizonMatrixCell` checkpoints every arm as it
finishes: it writes `result.json` and `identity.json` into a per-cell
directory, and a later run reuses any cell whose identity still matches
(`Reused: true`). Identity is written LAST, on purpose, so an interruption
can leave an orphan result but never a stale one beside a matching identity.
The 72 replays survive.

What is lost is the answer. `summary.json` and `summary.md` are never
written, so the cross-arm comparison — the only output anyone reads — does
not get produced. And re-running does not help: the cells are cached and
valid, and the check fails again on the same data.

The guard is behaving correctly. It is refusing to summarise 72 runs that
are not comparable with each other. The defect is the H-dependent universe,
not the assertion that catches it. Relaxing or deleting the check would
produce a summary that silently compares arms scored on different item
sets, which is worse than no summary.

The sweep test is gated behind `SWEEP_HORIZON_MATRIX_OUT` and skips by
default, which is why `go test ./internal/...` never caught this. `2ed544c`
landed 2026-09-09, so this blocks the NEXT sweep rather than having spoiled
a past one.

### Prefilter mode already solved it

`--universe prefilter` runs the same 6x6 matrix and does not have this
problem, because nothing in its schedule depends on H.

`buildHistoricalAdmission` walks
`for epoch := firstEpoch; epoch <= lastEpoch; epoch += bucketSeconds1h` —
an HOURLY grid, not the cycle grid. `candidateItemsForCycle` then looks a
cycle up with `floorToHour(cycleTS)`, so every cycle inside one hour shares
that hour's admit set.

And the epoch range itself is taken from the caller's pins, not from the
grid (`admission.go:208`):

    if opts.StartTS != nil && opts.LastDecisionTS != nil {
        firstEpoch = floorToHour(*opts.StartTS)
        lastEpoch  = floorToHour(*opts.LastDecisionTS)
    }

Both halves are needed. Hourly keying alone is not enough: if the union and
the hash were computed over only the hours some cycle actually lands on, a
coarse grid would touch fewer hours and the union would move with H again.
Prefilter mode computes them over the WHOLE pinned epoch range, which is why
its `AdmissionSummary` is identical across arms.

## The fix

Key the top-volume schedule the same way prefilter mode keys its admission
schedule.

1. Build the schedule on hourly epochs spanning the pinned range, not on
   cycle starts.
2. Compute the union and any hash over that whole epoch range, not over the
   cycles that consume it.
3. Look it up with `floorToHour` instead of `exactCycleKey`.

Then every arm over one span produces a byte-identical schedule and an
identical `universe_size`, and the sweep's premise is true rather than
merely checked.

Add the schedule hash after that, as the proof that it is true. It mirrors
`AdmissionSummary.SHA256` and it will now pass.

## What this changes about selection

Selection becomes slightly staler for sub-hourly horizons. A cycle at 10:45
uses the schedule built for the 10:00 epoch, whose ranking window ends at
09:59:59 — so data from 10:00 to 10:45 does not influence which items that
cycle may consider.

This is acceptable and is not a new idea:

- It is strictly MORE conservative than `[t0-24h, t0-1]`. Causality is
  strengthened, not weakened. A cycle can still never see its own future.
- It is the convention prefilter mode already uses and CLAUDE.md already
  documents ("applies that ordered admit set to cycles in the next hour").
- Selection order is a universe rule, not the trade ranking. Each cycle
  still evaluates and ranks on its own `t0`-sliced history.

It will move DB replay results. Expect
`internal/backtest/testdata/replay_core_parity.json` and the e2e backtest
goldens to need re-baselining, since a cycle can now be offered a slightly
different candidate list than it was.

(It did not, in the event. Neither fixture can see this change; see Status
for why. The prediction was right about real stores and wrong about these
two.)

## A second, separate problem in the same code

`buildTopVolumeSchedule` runs one `GROUP BY` query per cycle where the old
code ran one for the whole replay.

Measured on `data/market.db` (16.3M rows, 35 days): 0.079s per query, 3264
cycles at the default 0.25h horizon, so about **257 seconds** of added SQL
on a default full-store `backtest --source db --universe top-volume`.

Hourly keying already cuts this a lot on its own — about 814 epochs instead
of 3264 cycles, so roughly 64 seconds — because the epoch count no longer
scales with how fine the horizon is. It is still worth removing entirely:
one pass that aggregates volume per item per 5-minute bucket, then a sliding
24h sum in Go, produces the identical schedule. I measured that pass at
about 6 seconds.

Treat this as a SEPARATE, LATER commit. It changes only how fast the
schedule is computed, must be a strict no-op, and needs different
validation from the two commits above.

## Intended contract

For a DB replay with `--start-ts` and `--last-decision-ts` both pinned, the
candidate universe is a pure function of the store's contents, those two
pins, and `--top-n`. It does not depend on `horizon_hours` or
`sell_window_hours` in either universe mode.

A cycle's candidates are the top-N by volume over the 24 hours ending at the
start of the hour containing that cycle. The window's right edge stays
exclusive of the epoch itself: a row stamped at the epoch is not prior
evidence.

`UniverseSize` becomes a pinnable sweep input again, and its doc comment at
`internal/backtest/backtest.go:226` becomes true again.

Two arms claiming a shared universe can prove it with a hash over the
ordered schedule, not merely with a count of its union.

## Implementation plan

### Commit 1 — H-independent schedule

- In `internal/backtest/db.go`, change `buildTopVolumeSchedule` to take an
  hourly epoch range rather than `cycleStarts`, and to rank over
  `[max(firstTS, epoch-lookbackS), epoch-1]` for each epoch.
- Derive that range in `runDBWithStart` the way `admission.go:206-211` does:
  `floorToHour` of the grid's first and last cycle start, overridden by
  `floorToHour` of `*opts.StartTS` / `*opts.LastDecisionTS` when both are
  supplied. Do not invent a different rule — the two modes must agree, or a
  sweep cannot compare across them.
- Change the `scheduleKey` passed to `replayOnGrid` from `exactCycleKey` to
  `floorToHour`. `exactCycleKey` then has no callers; delete it and its doc
  comment.
- Build the union over every epoch in the range, as
  `buildHistoricalAdmission` does.

### Commit 2 — the proof (DONE; see Status)

- Add a hash over the ordered schedule and carry it on `Result` as a
  nullable `UniverseSHA256`, set by both DB modes. `AdmissionSummary` is
  prefilter-specific, so add a sibling field rather than widening it;
  prefilter mode fills it from the value it already computes.
- Generalise `admissionScheduleSHA256`. It currently walks
  `epoch += bucketSeconds1h` internally (`admission.go:45`). Have it take an
  ordered slice of keys plus the schedule map, and pass the hourly epoch
  list from both modes. Keep the byte layout identical so prefilter hashes
  recorded in existing sweep logs still reproduce — verify that against one
  stored value rather than assuming it.
- Emit it in `cmd/flip/backtest.go` alongside the admission line and in
  `--json`.
- In `sweep_horizon_matrix_test.go`, add a `UniverseSHA256` equality check
  for both modes. KEEP the existing `UniverseSize` check — after commit 1 it
  is correct again, and two checks that must agree are cheap.
- Fix the report line reading `"fixed top-volume universe: %d items"`. The
  universe is fixed across arms again, but it is not one panel selected once
  over the whole span, which is what that wording implies.

### Commit 3 — cost

- Replace the per-epoch query with one scan aggregating
  `high_price_volume + low_price_volume` per `(ts, item_id)`, plus a sliding
  24h window in Go emitting each epoch's top-N.
- Keep the window boundary and the `ORDER BY vol DESC, item_id ASC`
  tie-break byte-identical.

## Tests

### Commit 1

- Keep `TestBuildTopVolumeScheduleExcludesFutureVolume`. It pins the causal
  property, which this change strengthens rather than alters. Its
  `[lo, t0-1]` assertions become `[lo, epoch-1]`; update the timestamps, not
  the property being asserted.
- Add the test that actually matters: build one seeded store, run the
  schedule build for two different horizons over the SAME pinned start and
  last-decision timestamps, and require the resulting schedules to be
  deeply equal. This is the invariant the sweep depends on, and nothing
  tests it today at any layer.

### Commit 2

- Assert the hash is stable across repeated calls, and that it CHANGES when
  a cycle's ordered IDs change. Prove the second half by appending a bucket
  that reorders an epoch's top-N, not by editing the hash input by hand.
- Assert the generalised `admissionScheduleSHA256` reproduces one hash value
  recorded in an existing `plans/sweep-*-log.md`, so the byte-layout
  constraint is checked rather than asserted.

### Commit 3

- Direct equivalence: build a store, compute the schedule with the old
  per-epoch SQL and with the new sliding window, and require both the
  schedules and the hash to be identical. Include a cycle whose window is
  clamped by `firstTS` and a case where two items tie on volume.

## Sequence, scope, and validation

Commit 1 changes replay results and needs a fixture re-baseline. Commit 2
adds a reported field. Commit 3 must be a strict no-op.

None of the three changes what the shipped CLI recommends: `flip run`,
`flip web` and the scheduler do not use `internal/backtest`.

`plans/done/2026_09_09-test-e2e-numeric-tolerances.md` is DONE (2026-09-09, commits
`7e7d6cf` and `c1a2217`), so commit 1's re-baseline happens against a 2 gp
band. Do not widen it to make the re-baseline easier.

`plans/2026_09_09-calibrate-queue-share-selection.md` also moves these fixtures, via
`estimators.BuyQueueShare` / `SellQueueShare` feeding `evaluate.Evaluate`. It
is BLOCKED on new observation data as of 2026-09-10. Do not let both be in
flight at once.

Run `go test ./internal/backtest ./internal/store`, `go test ./internal/...`,
`go vet ./...`, and the full `e2e` module. For commit 3, run one full
`backtest --source db --universe top-volume --json` before and after and
diff; identical apart from wall-clock time.

After commit 2, run the sweep once on real data with a reduced grid and
confirm the top-volume control arm now PASSES its comparability check. That
is the whole point of the plan, and it is the one thing the unit tests
cannot demonstrate.

Cached cells from an earlier sweep are safe to leave in place.
`horizonMatrixIdentity` carries both the git commit and `DriverSHA256`, and
a cell is only reused when its stored identity matches byte for byte, so any
of these commits invalidates every cached cell automatically. Do not delete
the output directory by hand expecting that to be necessary, and do not
trust a `Reused: true` cell that predates commit 1 — there should not be
one.
