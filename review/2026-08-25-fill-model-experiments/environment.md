# Environment and provenance

Everything needed to place these results in time and to judge whether a
re-run would be comparable.

## Code

| | |
| --- | --- |
| Repository | `github.com/zachjustice/osrs-trader` |
| Base commit | `544ddccf469018ba098a9ad974a79e11cb98bdf1` |
| Working tree | **dirty** — 24 modified or untracked paths at the time of the run |
| Go | `go1.26.7 darwin/arm64` |
| Platform | macOS (Darwin 25.5.0), arm64 |

The dirty working tree matters and is stated plainly. The experiment
harness itself (`internal/experiment/`) was uncommitted while these results
were produced, as were changes to `internal/backtest/` (the lookahead fix
described in `method.md` §2) and unrelated in-progress work in
`internal/estimators/`, `internal/evaluate/quote.go` and the RuneLite
plugin. A reviewer re-running from a clean checkout of the base commit
alone will not reproduce these numbers; the harness must be present.

**No change was made to the live scoring path for either experiment.**
`internal/evaluate`'s scoring logic is the base-commit version in both
arms' control and in the panel construction.

## Configuration

The operator config in effect, `config.yaml`:

| key | value |
| --- | --- |
| `available_gold` | 8,500,000 |
| `n_slots` | 8 |
| `members` | true |
| `horizon_hours` | 1.5 (buy window) |
| `sell_window_hours` | 1.0 |
| `min_profit_per_slot` | 0 |
| `min_net_margin` | 0 |
| `shortlist_size` | 20 |
| `blacklist_ids` | empty |

Everything else the model uses is a fixed code constant rather than a
configurable value, by project convention. The values that bear directly on
these experiments: 24-hour estimation window, buy-side quantile grid
{0.10, 0.20, 0.30, 0.40, 0.50}, Wilson lower bound for probability
haircuts, Hampel outlier filter at window 12 / k 3.0, minimum outcome
coverage 0.5.

## Data

**Pinned end timestamp: `1787625000`** (2026-08-25 02:30 UTC). Every result
in `data/` uses it. See `method.md` §5 for why this is load-bearing.

`data/market.db` — 5-minute market cache, at or before the pin:

| | |
| --- | --- |
| Rows | 11,711,953 |
| Distinct items | 4,469 |
| Coverage | 1784127300 to 1787625000 (2026-07-15 to 2026-08-25, ~40 days) |

`data/journal.db` — the operator's run record:

| | |
| --- | --- |
| Runs at `semantics >= 6` | 526 |
| Runs admitted (>= 8 candidates, outcome window closed by the pin) | 415 |

Neither database is included in this package. `market.db` is 258 MB;
`journal.db` is 6.5 MB and contains the operator's own trading history.
`data/panel.csv.gz` is the derived data set, and every published result can
be recomputed from it.

## Derived panel

| | |
| --- | --- |
| Ticks | 415 |
| First / last tick | 1786848563 / 1787615877 |
| Candidate rows | 33,655 |
| Labelled (sufficient outcome coverage) | 32,194 |
| Rejected by the control's own check table | 1,024 |
| Tradable (labelled, admitted, qty >= 1) | 31,292 |
| Distinct items | ~200 |

Panel-wide realized rates, over labelled rows: `P(buy)` 0.793,
`P(sell | buy)` 0.595.

These two figures can be cross-checked against the engine's own `flip
grade` command over the same period, which reports 77% and 56% for
semantics 8. The panel is rebuilt independently of `grade`, so agreement
between them is evidence that the reconstruction is faithful; the small
gap is the differing row populations (`grade` covers all journaled
suggestions, the panel covers admitted-and-covered ones).

## Randomness

The only stochastic component is the bootstrap, seeded at `42` with 2,000
resamples. Everything else — panel construction, model fitting, simulation
— is deterministic. Panel construction is parallel across ticks but
results are collected per tick and concatenated in tick order, so output
does not depend on completion order.

## Known limitations of the setup

Stated as facts about the design, for a reviewer to weigh:

- The candidate set is post-prefilter. These experiments can reorder what
  the engine admitted; they cannot admit what it rejected.
- Labels are simulated fills against 5-minute data, not the operator's
  real filled orders.
- 5-minute buckets are the finest resolution available, so any wait or
  hold time below 0.083h is unresolvable.
- The panel spans ~9 days and ~200 recurring items, with outcome windows
  of 2.5h that overlap between adjacent ticks.
- Three evaluation windows means three independent observations of any
  effect, not 31,292.
