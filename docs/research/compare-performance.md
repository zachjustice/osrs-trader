# Paired comparison performance

The generated [paired-compare-v1 workload](../../e2e/README.md) exercises both
DB replay types, resource stress, reset blocks, concentration exclusions and
arm exports. Three cold processes per build on a 24 GiB Apple M4, Darwin
25.6.0 arm64, Go 1.26.12, `GOMEMLIMIT=5GiB GOMAXPROCS=4`, built with
`go build -tags pprof`. Times and allocations are medians. RSS is the
largest observed peak. Each step passed `comparebench diff` against the
baseline for the report and all exports.

| Step | Binary SHA-256 prefix | Wall seconds (range) | CPU seconds | Peak RSS MiB | Allocated MiB | Allocations |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Baseline (#900 + #905 on 90a3e3ec) | df8b6c34e82c | 7.31 (7.06–7.79) | 9.00 | 78.9 | 12684.6 | 36482236 |
| Shared history (#901) | a913fd594374 | 7.17 (7.13–9.10) | 8.92 | 68.9 | 12204.4 | 22701551 |
| Shared admission schedules (#902) | e50c89703193 | 5.39 (5.39–5.84) | 6.44 | 67.3 | 12040.8 | 17004300 |

For work counts, separately build with `-cover -covermode=count` and
`-coverpkg` including cmd/flip, internal/backtest, internal/store and
internal/evaluate. Run `comparebench -bin ... -cold 1 -warm 0 -profile=false`
with an empty GOCOVERDIR and read function entry counts with
`go tool covdata textfmt`. Exclude this run from timings.

Sharing the coverage summary and immutable item histories reduced
DerivedCoverageSummary calls from 132 to 1, LoadAllSeries from 132 to 11
and toSeriesRows conversions from 396 to 13. The timing ranges overlap.
This small market still spends most of its allocations elsewhere.
A comparison retains at most 25 million five-minute and hourly rows combined
(roughly 2 GiB of rows at capacity). Larger loads are usable without being
retained. The limit excludes transient allocations and other replay inputs.

Sharing admission schedules cut top-volume rankings and historical
Prefilter schedule builds from 66 to 22 each. Hourly PrefilterFromMetrics
calls fell from 1,266 to 72. Schedules are scoped to one comparison with
a separate 384 MiB estimated budget. Full rankings and audit rows are
discarded first when only the smaller schedule fits. A replay that needs
the discarded export evidence rebuilds it.

## Scenario evaluation reuse in isolation

Measured #903 (5cd83480) against #901 (8e32881e) with the same cold
workload and settings. Neither build included #902. Median wall time fell
from 7.170 to 1.964 seconds and CPU time from 8.915 to 2.209 seconds.
Maximum RSS fell from 72,204,288 to 70,991,872 bytes and median allocated
bytes from 12,797,207,976 to 2,879,860,568. Total evaluations fell from
1,836 to 384. Scenario evaluations fell from 1,584 to 132, including
34 rejections or candidates without a Quote. Reversing scenario execution
also preserved the report and every arm export.

## Cold comparison and worker count (#906, #907)

The target was 10×. The serial implementation reached **5.32×** on
paired-compare-v1. The workload has just four items. It measures the full
command including exports but cannot predict the time or peak memory of
a top-200 archive replay. A 10× result would require at most 0.726 s.
Even after scenario reuse, reset blocks and concentration tests still
account for 252 of 384 evaluations. Input verification, allocation,
execution, bootstrap and export work also remain.

The same Mac ran on AC power with the settings above, without profiling,
durable storage or pre-existing Wiki caches. Each sample was a new process
on a fresh generated fixture. CPU is user plus system. Throughput is the
reciprocal of median wall time. All report and export fields matched the
frozen run using exact comparison apart from the two build identity fields.

| Build | Runs | Wall seconds (median and range) | CPU seconds | Comparisons/s | Largest peak RSS MiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| Frozen fea63004 | 3 | 7.259 (7.237–7.566) | 9.006 | 0.138 | 83.6 |
| Serial 19caedc2 | 5 | 1.365 (1.352–1.793) | 1.603 | 0.733 | 64.8 |
| Two-worker experiment | 5 | 0.925 (0.797–1.281) | 1.793 | 1.081 | 74.1 |

Use one serial comparison at a time on the 24 GiB Mac, with four Go
processors and a 5 GiB Go runtime memory target. Budget 8 GiB RSS for the process,
leaving 16 GiB for the OS, file cache and other applications. GOMEMLIMIT
is a soft runtime limit. Check actual peak RSS before increasing concurrency.

The two-worker probe cut median wall time by 32% on this small fixture.
It initialized SQLite and mapping once, then ran one comparison per
replay kind concurrently, joining outputs in manifest order. Starting
both against an uninitialized SQLite file could fail during WAL setup.
The probe duplicates the snapshot scan and cache budgets, including up
to roughly 4 GiB of history and 768 MiB of schedules combined before
evaluations, live simulation, SQLite or exports. The fixture never
approaches these limits. Keep this experiment out of the production
path until concurrent full-size runs can demonstrate adequate headroom.

### Reproduction

Use a fresh output directory and run from the repository root. The
[experimental patch](compare-two-workers.patch) is only for the unpinned
generated workload. Apply it to a temporary source copy via Go's overlay.
The installed binary and checkout remain unchanged.

```sh
export GOMEMLIMIT=5GiB GOMAXPROCS=4
d=$(mktemp -d)
go build -o "$d/serial" ./cmd/flip
patch -o "$d/compare.go" internal/backtest/compare.go < docs/research/compare-two-workers.patch
printf '{"Replace":{"%s/internal/backtest/compare.go":"%s/compare.go"}}\n' "$PWD" "$d" > "$d/overlay.json"
go build -overlay "$d/overlay.json" -o "$d/two" ./cmd/flip
cd e2e
for mode in serial two; do
  go run ./tools/comparebench -bin "$d/$mode" -out "$d/$mode-results" -cold 5 -warm 0 -profile=false
done
go run ./tools/comparebench diff "$d/serial-results" "$d/two-results"
```

For the frozen reference, use the same command with the archived
`code/flip`, a distinct output directory and `-cold 3`.
A separate repeat of the serial workload populated both durable stores
in 4.738 s for 132 units. Fresh processes reading just the completed
checkpoint or just the warm reuse store took 0.051 s and 0.053 s
respectively. Both matched the clean reports and exports. The latter
reused all 132 units. These single observations measure an identical
rerun, with no new variant work.
