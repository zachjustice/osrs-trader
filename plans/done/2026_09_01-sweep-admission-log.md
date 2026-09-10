# Historical admission implementation evidence

The historical-prefilter replay shipped on 2026-08-31. This log records the
validation required by `plans/done/2026_08_30-sweep-admission.md`. The design remains in that
plan; this file contains measurements only.

## Automated validation

These commands passed against the final working tree:

```sh
go test -count=1 ./...
cd e2e && go test -count=1 ./...
go vet ./...
go build -o /private/tmp/sweep-admission.QpMwde/flip-after ./cmd/flip
git diff --check
```

The suite includes randomized exact parity between `HourlyCache.Slice` and
`Store.HourlyMetrics`, live-wrapper/shared-core prefilter parity, causal
boundary and real fallback fixtures, admission hash tests, missing-tail
resolution, compatibility marshaling, a black-box CLI replay, and a full
two-arm test that invokes `backtest.Run` twice through schedule construction.

## Compatibility mode

A baseline binary was frozen before implementation. Both binaries ran this
pinned replay:

```sh
flip backtest --source db --top-n 20 \
  --end-ts 1788110100 \
  --start-ts 1787500000 \
  --last-decision-ts 1788092100
```

The pre-change and final outputs were byte-identical:

- JSON SHA-256: `9e96689029a82866dfe4122ae3166513e988c68c6319f758cb180a0980e9bfa8`
- Text SHA-256: `fb5918aeba8159178886747ed904b6f6e50a550ce44d54816b7fe99eae90a4de`
- `cmp` status: `0` for both formats

Exact JSON identity also proves identical `Items` membership and order. The
selected items were Ancient essence, Earth rune, Air rune, Revenant ether,
Fire rune, Zulrah's scales, Water rune, Mind rune, Chaos rune, Feather, Death
rune, Coal, Steel cannonball, Law rune, Nature rune, Soul rune, Gold ore,
Demon tear, and Blood rune.

## Historical admission and horizon arms

The DB held 12,185,744 rows over 7,509 observed 5-minute windows. Derived
coverage was 99.96%, with six gaps reported in the latest 24 hours. The
measurement used the pinned span above and `topN=20`.

| Universe | Buy horizon | Union | Epoch items | Schedule hash | gp/slot-hr | Profitable | Max drawdown |
|---|---:|---:|---:|---|---:|---:|---:|
| top-volume | 0.25h | 20 | fixed | n/a | 4,254.87 | 77.20% | 293,238 |
| prefilter | 0.25h | 33 | 20..20 | `65235a1706218011c015dc2e9461ccbeb8093d8e3da25ddbedad20f100727b77` | -54,355.31 | 1.98% | 810,800 |
| prefilter | 0.50h | 33 | 20..20 | `65235a1706218011c015dc2e9461ccbeb8093d8e3da25ddbedad20f100727b77` | -11,016.49 | 7.90% | 660,458 |

Both historical arms used the same 166 epochs, admission union, schedule
hash, start timestamp, and last-decision cap. Their final grid points obeyed
their own step-size landing rule. Both arms selected only Blood rune.

| Universe / buy horizon | Predicted buy touch | Realized buy touch | Mean buy fraction | Predicted sell touch | Realized sell touch | Mean sell fraction |
|---|---:|---:|---:|---:|---:|---:|
| top-volume / 0.25h | 80.69% | 77.06% | 43.48% | 95.67% | 82.79% | 74.95% |
| prefilter / 0.25h | 65.35% | 59.09% | 36.27% | 98.88% | 50.00% | 49.34% |
| prefilter / 0.50h | 80.01% | 60.81% | 50.24% | 98.33% | 68.89% | 57.85% |

The 0.50-hour arm was less negative than the 0.25-hour arm on this span. Both
were negative and selected only one item, so this is not evidence for a
default-horizon decision.

## Historical admission audit

The audit covered every epoch for named prior misses and failure cases:

| Item | Passing hours | Rank before `MaxPrefilterItems` | Result |
|---|---:|---:|---|
| Black mask | 147..160 / 168 | 276..375 | Passed persistence; lost at the 200-item cap |
| Boots of Brimstone | 156..165 / 168 | 260..407 | Passed persistence; lost at the 200-item cap |
| Toktz-ket-xil | 148..166 / 168 | 330..383 | Passed persistence; lost at the 200-item cap |
| Verac's plateskirt | 152..160 / 168 | 374..422 | Passed persistence; lost at the 200-item cap |
| Wizard boots | 145..154 / 168 | 491..558 | Passed persistence; lost at the 200-item cap |
| Topaz ring | 27..46 / 163..168 | none | Failed the persistence gate |

The seven-day `misses` audit found 25 consistent misses. All 25 passed the
current live prefilter and were lost later to full-evaluation or shortlist
competition. The historical rows above explain why the sampled items were not
in this replay's admit set. Topaz ring was never admitted or selected.

## Runtime and decision

One isolated 166-epoch historical-prefilter replay over the real DB took
24.18 seconds wall-clock (`user 28.88s`, `sys 0.59s`). This is acceptable for
an opt-in offline research command. A rolling-statistics optimization would
add substantial complexity and is deferred until a longer-span measurement
shows that runtime is operationally limiting.

The CLI default remains `top-volume`. No strategy constant or default changed,
so this implementation does not add a tuning changelog entry. A default change
requires separate evidence and its own `tuning/CHANGELOG.md` entry.

The recency-half-life experiment's measurement and decision phases are still
incomplete. Therefore the four-plan horizon sweep and any final horizon
decision are not complete.
