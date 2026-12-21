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
