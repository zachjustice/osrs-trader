# Plan: Clean-slate rewrite of the flip engine

A ground-up rewrite of the suggestion engine on a branch, merged to main
when parity gates pass. The design comes from three independent greenfield
reviews (architecture, data structures, DB schema) run 2026-08-08 after the
calibration overhaul; the decision record is `tuning/CHANGELOG.md`
2026-08-08 (d). The overhaul's lesson drives everything here: the canonical
flip event was a *convention* enforced by review, and it cost a five-phase
plan to re-align three implementations of it. In the rewrite the event is a
*function*, and everything else is a caller.

Out of scope: the `web/` frontend (proof-of-concept, untouched),
`flip collect`'s launchd setup (already fixed), and the statistics
themselves (censor-safety, overlap-capped ESS, Wilson LCB, gp/slot-hour —
they were just validated; port them verbatim).

## Rules (all phases)

1. All work happens on branch `rewrite`. Never commit to main. Each phase
   ends with the branch green (`uv run pytest`) and one commit.
2. **One canonical event, one implementation.** `simulate_flip` is the only
   code that answers "does this flip fill — and how much, when a quantity
   is given." Grade and backtest call it directly; the predict estimators
   (`touch_within`, `round_trip`) are its vectorized equivalents, proven
   equal by brute-force parity tests (Phase 1). No phase may add another
   fill walker, ever.
3. **Cleaned for choosing, raw for scoring.** Hampel/outlier cleaning
   applies only to *estimating levels and dynamics* (quantiles, OU, drift).
   Fill outcomes — predicted, graded, or simulated — are measured on raw
   buckets with volume ≥ 1: a trade is a trade. This deliberately resolves
   the old model/grader/backtest divergences in the grader's favor.
4. **No new knobs.** The operator config is the fixed list in this plan.
   Everything else is a code constant, changed via `/tune` with a
   `tuning/CHANGELOG.md` entry. (Amended 2026-08-12: the prefilter margin
   floor is re-promoted to the operator key `min_net_margin` — after-tax
   take-home / buy price — so a low-margin profile is operator-tunable; see the
   CHANGELOG.)
5. Behavior parity is gated, not assumed: Phase 0 captures golden masters
   from main; Phase 5 must reproduce them except where this plan names an
   intentional divergence, each listed with its rationale in the parity
   report.
6. Operator data is sacred. `ge_offers`/`flip_overrides` rows survive
   migration byte-equivalent; `suggestions` rows survive value-equivalent
   (the single permitted change is the `run_ts` → `run_id` column rename,
   same value — every other column asserted identical). The market cache
   (`five_minute`) is re-derivable and is NOT migrated — the new code
   reads the existing table in place.
7. Every phase appends an entry to `plans/rewrite-log.md` (format at top of
   that file). Phases 1–5 read the previous entries before starting.

## Definitions

- **Canonical event**: bid touches `buy` within `(t0, t0 + buy_window]`;
  then ask touches `sell` within `(buy_touch, buy_touch + sell_window]`.
  A touch = bucket with `price` at-or-better and `volume ≥ 1`, on raw data
  (Rule 3).
- **Censor-safe**: a start point counts only if a full window of data
  exists after it; trailing points are excluded, never failures.
- **Semantics version**: an integer bumped whenever a journaled column's
  *meaning* changes. The rewrite ships `SEMANTICS = 5` (history: 1 =
  pre-overhaul, 2 = Phase 1 conditional p_sell, 3 = Phase 2 LCB columns,
  4 = Phase 3 sell window). The live journal contains strata 1, 3, and 4
  only — no run was journaled while only Phase 1 was deployed. The
  run→semantics table is in Phase 3.

## Target layout

```
flip/
  series.py      MarketSeries + cleaning                     (new)
  estimators.py  simulate_flip, touch/round-trip, stats      (new; absorbs model.py)
  evaluate.py    Evaluation, checks, quote, q-grid, sizing,
                 allocate, holdings sell advice               (new; absorbs pipeline.py)
  tax.py         ALL tax data + arithmetic                    (absorbs model.ge_tax, matching.TaxRules math)
  api.py         wiki fetch + cache                           (kept, small tweaks)
  store.py       market cache DB (five_minute only)           (slimmed)
  journal.py     journal DB: runs, suggestions                (new)
  grade.py       simulate_flip at run_ts + calibration        (rewritten thin)
  backtest.py    cycle loop over evaluate + simulate_flip     (rewritten thin)
  config.py      operator YAML (small) + code constants       (slimmed)
  cli.py         run / explain / collect / grade / backtest / web
  tradelog/
    offers.py    ge_offers import                             (moved; opens journal.db)
    matching.py  FIFO flip matching                           (moved, unchanged — it is the template)
    web.py       POC server                                   (moved; opens journal.db)
```

## Core types (`series.py`, `estimators.py`)

```python
@dataclass(frozen=True)
class MarketSeries:                  # DENSE regular grid; NaN = no trades
    start: int                       # unix ts of bucket 0
    bucket_s: int                    # 300 or 3600; the series knows its granularity
    bid: np.ndarray;  ask: np.ndarray        # float, NaN-filled
    bid_vol: np.ndarray;  ask_vol: np.ndarray  # float, 0-filled

    @classmethod
    def from_api(cls, buckets: list[dict], bucket_s: int) -> "MarketSeries"
        # the ONLY place "avgHighPrice"/"avgLowPrice" is spelled for series data
    @classmethod
    def from_db(cls, rows, start, end) -> "MarketSeries"
        # start/end: unix seconds bounding the grid. Callers pass the
        # item's own first/last observed ts — the grid is per-item, never
        # the global collection span (most items are sparse; a global grid
        # would change censoring vs main).
    def clean(self) -> "MarketSeries"        # Hampel → NaN; for ESTIMATION only (Rule 3)
    def slice(self, t0: int, t1: int) -> "MarketSeries"
    def to_1h(self) -> "MarketSeries"        # VWAP rollup, NO cleaning (replaces _aggregate_1h);
                                             # compose .to_1h().clean() where Rule 3 wants cleaned 1h
                                             # (replaces _clean_1h_side)
    def mid(self) -> np.ndarray
    def coverage(self, side: Side) -> float
    def recency_weights(self, half_life_h: float, now: float) -> np.ndarray
    def index_of(self, ts: float) -> int     # censor-safety is index arithmetic on a dense grid

@dataclass(frozen=True)
class Estimate:
    p: float          # point estimate — calibration is judged on this
    n_eff: float      # overlap-capped ESS of the population that produced it
    @property
    def lcb(self) -> float: ...   # wilson_lower_bound(p, n_eff), z=1.0 code constant

@dataclass(frozen=True)
class RoundTrip:
    est: Estimate
    hold_h: float | None          # recency-weighted median buy→sell among successes
    n_conditioning: int

@dataclass(frozen=True)
class Outcome:                    # simulate_flip's result — the canonical event, reified
    buy_touch_ts: int | None
    sell_touch_ts: int | None
    hold_h: float | None
    censored: bool                # window extended past available data
    n_present: int                # buckets with any trade across the event span
    n_expected: int               # bucket slots the event span covers
    bought: int                   # 0 unless qty was given
    sold: int
    exit_bid: float | None        # last raw bid in the sell window, for marking leftovers

def simulate_flip(s: MarketSeries, buy: int, sell: int, t0: float,
                  buy_window_h: float, sell_window_h: float,
                  qty: int | None = None,
                  participation: float = PARTICIPATION) -> Outcome
    # THE event. t0 snaps to the grid via index_of; windows convert to
    # whole buckets in bucket_s integer arithmetic (no float-second seams).
    # qty=None → touch-only (grade: one call at run_ts). With qty, it also
    # owns the quantity fill: accumulate participation·volume per touched
    # bucket on each side until filled (backtest: one call per cycle
    # candidate). buy_touch_ts is the FIRST touched bucket, and the sell
    # window opens there even if the qty fill completes in a later bucket
    # (matches main). Tax and P&L stay with the caller (tax.py on the
    # returned trajectory); exit_bid is how the backtest marks unsold
    # inventory. n_present/n_expected count buckets over the event span
    # (t0, t0+buy_window] ∪ (buy_touch, buy_touch+sell_window], with span
    # past the grid counted as expected-but-absent — grade's no_data
    # coverage gate needs these, and the grid never has to extend past
    # the data to provide them. predict does NOT call this in a loop —
    # it uses touch_within / round_trip (Rule 2).

def touch_within(s: MarketSeries, side: Side, level: float,
                 window_h: float, now: float) -> Estimate
def round_trip(s: MarketSeries, buy: int, sell: int, buy_window_h: float,
               sell_window_h: float, now: float) -> RoundTrip
    # Both implemented via one precomputed rolling-extreme pass:
    #   win_min_bid = sliding_window_view(s.bid, w).min(axis=1)   (NaN-aware)
    #   win_max_ask = sliding_window_view(s.ask, w).max(axis=1)
    # so the q-grid queries five levels against ONE O(n) computation.
    # Weights: recency half-life = window length (internal; no weights params
    # in the signature). n_eff = min(kish_ess, span_h / window_h).
    # Series choice (5m vs cleaned 1h) belongs to the caller and is
    # result-dependent — that is why RoundTrip carries n_conditioning.
    # The policy lives in evaluate.py (see Evaluation layer).
```

Pure stats ported verbatim into `estimators.py`: `hampel_mask`,
`vw_quantile`, `ou_half_life`, `theil_sen_drift`, `effective_sample_size`,
`wilson_lower_bound`, `capturable_volume` (feeds sizing in evaluate.py).
Deleted, no replacement: `fill_probability`, `touch_fraction`, `rho`,
`censor_safe_grid`, `round_trip_conditioning` (made unnecessary by the
dense grid / internal weighting). `grid_decay_total` is absorbed into
`size_qty`'s weight normalization (see Evaluation layer).

## Evaluation layer (`evaluate.py`)

```python
@dataclass(frozen=True)
class ItemMeta:  id: int; name: str; limit: int; members: bool
@dataclass(frozen=True)
class Latest:    high: int | None; low: int | None
                 high_ts: int | None; low_ts: int | None
# latest=None means "no /latest snapshot exists" (backtest) → staleness
# check SKIPS. An item missing from a live snapshot is Latest(None, None,
# None, None) → staleness check FAILS. These are different situations and
# must stay distinguishable (main distinguishes them today).

@dataclass(frozen=True)
class Quote:                       # one priced plan at one q
    q: float; buy: int; sell: int; net_unit: float; qty: int
    p_buy: Estimate; rt: RoundTrip
    slot_hours: float              # horizon/2 + p_sell_lcb·hold + (1−p_sell_lcb)·sell_window
    @property
    def e_profit(self) -> float    # net · qty · p_buy.lcb · rt.est.lcb
    @property
    def score(self) -> float       # e_profit / slot_hours

@dataclass(frozen=True)
class Check:     name: str; passed: bool; detail: str

@dataclass(frozen=True)
class Evaluation:                  # ALL facts, computed unconditionally
    item: ItemMeta
    half_life_h: float | None; ou_source: str
    drift_per_horizon: float | None
    coverage_bid: float; coverage_ask: float
    best: Quote | None             # argmax score over the q grid
    checks: list[Check]            # full audit, never truncated
    @property
    def rejected(self) -> str | None   # first failed check's name

def evaluate(item: ItemMeta, s5m: MarketSeries, s1h: MarketSeries,
             latest: Latest | None, cfg: Config, now: float) -> Evaluation
    # s1h is the raw to_1h() rollup; evaluate composes .clean() where
    # Rule 3 calls for cleaned data.
def size_qty(s: MarketSeries, buy: int, sell: int, window_h: float,
             now: float, cfg: Config) -> int
    # ports main's sizing exactly: capturable_volume per side →
    # min(cap_buy, cap_sell) normalized over the horizon (recency-weight
    # normalization on the dense grid — this absorbs grid_decay_total),
    # participation fraction, impact_free_units floor, then GE buy-limit
    # and gold caps. The only producer of Quote.qty.
def advise_holding(item: ItemMeta, s5m: MarketSeries, s1h: MarketSeries,
                   holding, cfg: Config, now: float) -> SellAdvice
    # holdings SELL advice for `flip run`; sell-side probability via
    # touch_within on the ask. SellAdvice is a frozen dataclass carrying
    # the same fields main's SellAdvice renders today.
def allocate(evals: list[Evaluation], cfg: Config) -> list[Quote]
    # returns scaled COPIES (dataclasses.replace); never mutates
```

Structure of `evaluate` (~40 lines of orchestration): compute facts →
`quote_at(q)` over the q grid via the shared rolling-extreme pass → run the
declarative check table. Checks and computation never interleave, so
`flip explain` always shows the complete audit — including for items that
fail early.

Sell-estimation series policy (owned by `quote_at`, ported from main):
when `sell_window_h > 12`, `round_trip` runs on the cleaned 1h series
(`s1h.clean()`); otherwise it runs on 5m, and if the result comes back
with `n_conditioning < RT_MIN_CONDITIONING` (code constant, 8) it refits
on the cleaned 1h series. The choice is result-dependent by design —
sparse items routinely trigger the refit.

## DB schemas

Two files. `data/market.db` = re-derivable cache. `data/journal.db` =
irreplaceable operator record. No SQL join ever crosses the boundary (the
grade join happens in Python today and stays there).

`market.db` — table unchanged (its PK/layout was validated with query
plans and timings; insert clustering by `ts` is load-bearing):

```sql
CREATE TABLE IF NOT EXISTS five_minute (
    ts INTEGER NOT NULL, item_id INTEGER NOT NULL,
    avg_high_price INTEGER, avg_low_price INTEGER,
    high_price_volume INTEGER NOT NULL DEFAULT 0,
    low_price_volume INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (ts, item_id)
) WITHOUT ROWID;
-- collected_windows is GONE: coverage/missing-windows derive from the data:
--   SELECT ts, COUNT(*) FROM five_minute WHERE ts BETWEEN ? AND ?
--   GROUP BY ts HAVING COUNT(*) >= :min_rows
-- (preserves the degraded-window re-offer semantics with zero bookkeeping)
```

`journal.db`:

```sql
CREATE TABLE runs (
    run_id      INTEGER PRIMARY KEY,   -- unix ts of the run
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,      -- see Definitions
    config_json TEXT NOT NULL          -- full resolved operator config
);
CREATE TABLE suggestions (
    run_id INTEGER NOT NULL REFERENCES runs(run_id),
    item_id INTEGER NOT NULL, name TEXT NOT NULL,
    buy_price INTEGER NOT NULL, sell_price INTEGER NOT NULL,
    qty INTEGER NOT NULL, net_unit REAL NOT NULL, e_profit REAL NOT NULL,
    p_buy REAL NOT NULL, p_sell REAL NOT NULL,          -- point estimates
    p_buy_lcb REAL, p_sell_lcb REAL, ess_buy REAL, ess_sell REAL,
    q REAL NOT NULL, horizon_hours REAL NOT NULL,
    sell_window_hours REAL, expected_hold_h REAL,
    PRIMARY KEY (run_id, item_id)
) WITHOUT ROWID;
-- ge_offers and flip_overrides live here too, DDL unchanged from
-- flip/offers.py. Everything under flip/tradelog/ (OfferStore,
-- OverrideStore, the web app) opens cfg.journal_path — never cfg.db_path.
```

- `flip run` inserts its `runs` row with `ON CONFLICT(run_id) DO NOTHING`:
  a re-run in the same second reuses the row. Tests must not fabricate
  duplicate timestamps.
- No secondary indexes anywhere in `journal.db` — row counts are in the
  dozens; full scans are instant. Do not add any.
- `journal.py` sets `PRAGMA foreign_keys = ON` on every connect (SQLite
  defaults it off, which would let orphan suggestions in silently). The
  migration writes `runs` before `suggestions`.
- Calibration queries slice by `runs.semantics`, never by comparing run
  timestamps to git history. Migrations stay additive-ALTER-at-connect,
  guarded by `PRAGMA user_version` so a downgrade fails loudly.

## Config surface

Operator YAML — the complete list; `load_config` keeps unknown-key
rejection:

```yaml
available_gold: …      n_slots: 8         members: true
horizon_hours: 4       sell_window_hours: 36
min_profit_per_slot: 5_000                shortlist_size: 20
blacklist_ids: []      holdings: []       user_agent: "…"
db_path: data/market.db        journal_path: data/journal.db
```

Everything else becomes a named code constant (in the module that uses
it): lookback, Hampel window/k, q grid, participation, impact_free_units,
prefilter thresholds (`min_hourly_volume`, `min_hourly_edge_gp`; the former
`min_edge` gross-spread floor is now the operator key `min_net_margin`),
coverage/staleness/divergence/volume-concentration
thresholds, drift window, OU sparse threshold, Wilson z, tax rules.
Deleted with no replacement: `rho`, `recency_half_life_hours` (estimators
own their weighting; levels use a LEVEL_HALF_LIFE_H constant),
`ou_sparse_min_mids` as a knob (constant), `min_window_rows` (constant),
`max_position_frac`, `cash_reserve_frac` (both neutralized in practice;
allocation uses available gold directly).

## Intentional divergences from main (the complete list for Phase 5)

1. Grading/prediction/backtest all score raw-bucket touches (Rule 3).
   Effect: model predictions shift slightly vs main (main predicts on
   cleaned buckets); grader behavior unchanged (it was already raw).
2. Backtest fills gain the volume ≥ 1 gate (main's `_simulate` checks
   price only).
3. Long-window (>12h) sell estimation still uses the cleaned 1h series,
   but via `to_1h().clean()`; minor numeric differences vs main's
   `_clean_1h_side` (and vs `_aggregate_1h` on the backtest side) are
   acceptable if calibration holds (Phase 5 gate).
4. `grade`'s buy-only exit mark uses the real `tax.py` (main's
   `_post_tax_exit` ignores exemptions — a bug, fixed by unification).
5. `explain` renders from the same `evaluate()` call as `run` (main has a
   parallel fetch path); output content may reorder but must contain the
   full check audit.
6. `advise_sell` re-expressed as `touch_within` on the ask side.
7. `flip run` ends with a one-line calibration summary from the latest
   graded window (new).
8. Derived coverage counts only windows with data. Main's
   `coverage_summary` counted every `collected_windows` row including 3
   phantom rows with `row_count = 0`; the derived window_count is exactly
   3 lower on the baseline snapshot.

Anything else that differs at Phase 5 is a defect, not a divergence.

## Phases

Sequential; one agent at a time on the `rewrite` branch.

| Phase | Title | Model |
|---|---|---|
| 0 | Branch, golden masters, fixtures | sonnet |
| 1 | Core: MarketSeries + estimators + simulate_flip | opus |
| 2 | Evaluation layer + config/tax consolidation | opus |
| 3 | Persistence: journal.db, store slimming, tradelog move | sonnet |
| 4 | Consumers: grade, backtest, CLI | sonnet |
| 5 | Parity report, calibration gate, merge | opus |

### Phase 0 — Branch, golden masters, fixtures (sonnet)

- Create branch `rewrite` from main.
- On MAIN (before switching), capture golden masters into
  `tests/golden/` (committed on the branch):
  - `flip backtest --source db --end-ts <pinned>` full output INCLUDING
    a per-cycle trace (cycle ts, item, buy/sell prices, bought/sold,
    pnl). Aggregates alone cannot localize a difference to a divergence;
    the trace is what makes the Phase 5 gate decidable. If main's
    backtest can't emit it, add a `--trace` flag to main first (output
    only — no behavior change) and note the commit.
  - `flip grade --csv` output.
  - `flip explain` for 3 items: one dense commodity, one thin gear item
    (Mind shield if it has cached buckets — verify in the snapshot and
    pick another thin item if not; the thin case must be deliberate, not
    accidentally empty), one rejected item.
  - The DB coverage summary numbers.
- Snapshot `data/market.db` to `data/snapshots/rewrite-baseline.db`
  (gitignored; tests that need it skip when absent — this is a
  single-user repo, no CI). The snapshot is the authoritative baseline:
  collection keeps running, so the live DB drifts past any recorded
  count. Every later reconciliation and golden asserts against the
  snapshot, never live `market.db`.
- Record the pinned `--end-ts`, item ids, and the snapshot's row counts
  in the log entry; note current suite size (265) and the backtest
  calibration numbers.
- Copy the contents of `config.yaml` verbatim into the log entry. The
  file is gitignored and the goldens depend on it. It is frozen for
  Phases 0–5: goldens captured under one config cannot be reproduced
  under another.
- Acceptance: goldens reproduce twice in a row (determinism proven).

### Phase 1 — Core (opus)

- `flip/series.py` and `flip/estimators.py` per the type specs above.
  New files; old `model.py`/`pipeline.py` untouched and still passing.
- Port the pure stats verbatim with their existing tests.
- New tests: brute-force parity for `touch_within`/`round_trip` vs naive
  loops on synthetic data; `simulate_flip` vs hand-computed outcomes,
  both touch-only and with `qty` (partial fills, leftover `exit_bid`,
  `n_present`/`n_expected` when the span runs past the grid);
  dense-grid round-trips (`from_api` → arrays → `to_1h`) on real cached
  API fixtures; NaN-handling in the rolling extremes; censoring at both
  granularities; `Estimate.lcb` against the Phase-2 Wilson values
  (LCB(1.0, 5) = 0.833).
- Cross-check: `round_trip` on the same inputs must reproduce main's
  `round_trip_fraction` numbers (same weights policy) to ~1e-9 — write
  this test against fixtures generated from main's functions in Phase 0.
- Acceptance: pytest green (old + new side by side).

### Phase 2 — Evaluation layer (opus)

- `flip/evaluate.py` per spec; `flip/tax.py` unification (single module,
  data + arithmetic; `matching.py` re-exports or imports from it).
- `flip/config.py` slimmed to the operator list + constants relocated to
  their owning modules.
- Old `pipeline.py` remains but `evaluate_item` is no longer imported by
  anything new (deleted in Phase 4).
- Tests: check-table completeness (a failing item still has all checks),
  allocation immutability, quote math vs main's `evaluate_item` on fixture
  items (tolerances only where a listed divergence applies), `size_qty`
  vs main's sizing on the same fixtures, the sell-series policy (both
  sides of the 12h boundary; refit triggered and not triggered around
  `RT_MIN_CONDITIONING`), `advise_holding` vs main's `advise_sell`, config
  unknown-key rejection incl. all removed keys (a stale config.yaml with
  `rho:` must fail loudly with a message naming this plan).
- Acceptance: pytest green; a fixture-driven `evaluate()` matches main's
  shortlist for the golden items modulo listed divergences.

### Phase 3 — Persistence (sonnet)

- `flip/journal.py` (runs + suggestions per DDL) and slimmed
  `flip/store.py` (five_minute only; coverage/missing derived;
  `collected_windows` dropped from code — leave the table in old DBs,
  ignore it).
- One-shot migration command `flip migrate-journal`: creates
  `journal.db`; backfills `runs` for the 9 historical runs with this
  exact table, hardcoded:

  | run_ts | rows | semantics |
  |---|---|---|
  | 1786060617, 1786061156, 1786061961, 1786062536, 1786062689, 1786159808, 1786159909 | 38 | 1 |
  | 1786197182 | 2 | 3 |
  | 1786198042 | 8 | 4 |

  (48 rows total; 26 of the 38 semantics-1 rows are graded, 12 were
  no_data/never graded, the 10 semantics-3/4 rows are pending. No run
  exists at semantics 2.) The assignment is column-evidenced — 4 ⇔
  `sell_window_hours NOT NULL`, 3 ⇔ `p_buy_lcb NOT NULL`, else 1 — and
  the migration asserts the column pattern matches the table before
  writing anything. Historical runs get sentinel `git_sha =
  '(pre-migration)'` and `config_json = '{}'` (no source exists for
  either; calibration slices by `semantics`, so sentinels are safe).
  Then: copies `suggestions` value-preserving per Rule 6 (`run_ts` →
  `run_id`, same value; assert every other column identical); moves
  `ge_offers`/`flip_overrides` if present (both are absent in the live
  DB today — creating them empty in `journal.db` is correct). Idempotent;
  prints a row-count reconciliation table.
- Move `offers.py`, `matching.py`, `web.py` → `flip/tradelog/`. This is
  a move **plus a DB rewire**: `OfferStore`, `OverrideStore`, and
  `create_app` open `cfg.journal_path` (their old default was
  `market.db`; leaving it would silently create empty tables in the
  wrong file and orphan the migrated rows). Matching logic itself
  unchanged; web smoke-tested only to "server starts".
- Tests: migration on a copy of the baseline snapshot (row counts match,
  spot-check rows equal per Rule 6), derived coverage matches the golden
  coverage summary modulo divergence #8, `--strict` still works against
  derived gaps, `user_version` guard.
- Acceptance: pytest green; migration reconciliation clean on the
  baseline snapshot.

### Phase 4 — Consumers (sonnet)

- Rewrite `grade.py`: one `simulate_flip` call per suggestion at
  `t0 = run_ts` against `MarketSeries.from_db` (rows loaded over
  `[run_ts, run_ts + buy_window + sell_window]`); the no_data coverage
  gate computed from `Outcome.n_present / n_expected`; calibration
  summary grouped by `runs.semantics`; realized-vs-predicted hold;
  buy-only marks via `tax.py`.
- Rewrite `backtest.py`: cycle loop → `evaluate()` → one
  `simulate_flip(qty=...)` call per cycle candidate. The quantity fill
  lives inside `simulate_flip` (Rule 2) — no backtest-local bucket
  walking; the backtest only applies `tax.py` P&L to the returned
  trajectory and marks leftovers at `exit_bid`. `--end-ts` kept.
- Rewrite `cli.py` on the new modules: `run` (journals via `journal.py`
  with git sha + SEMANTICS + config snapshot; ends with the one-line
  calibration summary), `explain` (same `evaluate()` path, verbose
  renderer), `collect` (derived gaps), `grade`, `backtest`, `web`
  (tradelog import; its `--db-path` flag becomes `--journal-path` — the
  old name would point operators at the wrong database).
- DELETE: `model.py`, `pipeline.py`, old `grade.py`/`backtest.py` bodies,
  legacy store code, dead config keys. The old test files for deleted
  modules are replaced by the new suites from Phases 1–3 — total test
  count must not drop below main's 265.
- Acceptance: pytest green; every CLI verb runs end-to-end against the
  snapshot DB.

### Phase 5 — Parity, calibration gate, merge (opus)

- Regenerate every golden master on the branch; diff against Phase 0
  captures. "Maps to a divergence" is judged per cycle/item on the
  backtest trace, not on aggregates: for each differing cycle, inspect
  that cycle's buckets and name the divergence that explains it. A
  difference no numbered divergence explains is a defect. Write the
  parity report into the log entry.
- Calibration gate (all three must hold on the pinned `--end-ts`):
  point-estimate calibration gaps ≤ main's (buy 1pp, sell −3pp);
  GP/cycle within ±20% of main's golden (50,124); every per-cycle trace
  difference attributed as above. If any part fails: STOP, report, do
  not tune — the branch does not merge until the cause is understood.
- Run `flip grade` on the branch against the real journal (all semantics
  strata) — old rows must grade identically to main's output (goldens).
  The grade golden is time-dependent: rows exit the 40h grading gate as
  time passes, so a later run grades MORE rows than the capture.
  Compare row-for-row on the rows present in the Phase 0 golden; rows
  graded for the first time are expected additions, not defects.
- Merge: `git merge --no-ff rewrite` into main; run the real
  `flip migrate-journal` against live `market.db` — it prints its
  reconciliation table for review and asserts only the invariant
  suggestions-in = suggestions-out (the live DB has grown past the
  snapshot; hardcoded totals would be wrong); append the closing entry to
  `tuning/CHANGELOG.md` with the parity table; update `PLAN.md` §2/§8 and
  README to the new layout.
- Acceptance: merged, migrated, all verbs working against live data,
  changelog updated.
