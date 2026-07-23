# Code Review — osrs-trader (2026-07-19)

Scope: the `data/market.db` SQLite database contains only price data (tables `five_minute` and
`collected_windows` — no stored code), so this review covers the codebase that produces and
consumes it: the `flip/` package (`store`, `api`, `pipeline`, `model`, `backtest`, `cli`,
`config`) plus `config.yaml`.

Each finding lists the issue, the problem/failure scenario, and the recommended Claude model +
`output_config.effort` setting for a session that fixes it. Model IDs are current as of this
review: `claude-fable-5`, `claude-opus-4-8`, `claude-sonnet-5`, `claude-haiku-4-5`. Note the
effort parameter is unsupported on Haiku 4.5.

---

## Bugs

### 1. Partial current-window data is frozen forever
- **Where:** `flip/cli.py:249-256`, `flip/store.py:63`
- **Problem:** `_collect` fetches the latest window un-timestamped and inserts it under the
  timestamp the API reports. If the API returns the *still-open* bucket (the boundary case the
  `latest_completed_window` docstring itself warns about), partial-window rows are written and
  the window is marked collected in `collected_windows`. Because `insert_window` uses
  `INSERT OR IGNORE`, a later re-collect of that same window never replaces the partial rows —
  the truncated prices/volumes are permanent, silently biasing every downstream level, fill,
  and volume estimate for that bucket.
- **Fix shape:** either only ever insert timestamped, fully-closed windows, or switch to
  `INSERT OR REPLACE` (or upsert) so re-collection heals partial data.
- **Model / effort:** `claude-opus-4-8` / `high` — subtle time-boundary semantics; the fix must
  be reasoned against the API's echo behavior documented in `api.five_minute`.

### 2. Empty or degraded windows permanently mask real gaps
- **Where:** `flip/store.py:69-73`
- **Problem:** `insert_window` records a window in `collected_windows` unconditionally — even if
  the payload was `data: {}` (e.g. a transient API hiccup that returned 200 with no data). Since
  `missing_windows` only consults `collected_windows`, that window is never offered for
  backfill again. `row_count` is stored but never used for any quality check.
- **Failure scenario:** one bad fetch during an outage → a permanent 5-minute hole in every
  item's series that `collect --status` reports as *covered*.
- **Model / effort:** `claude-opus-4-8` / `high` — same collector-semantics cluster as #1; fix
  them together (e.g. don't mark suspiciously empty recent windows as collected, or add a
  re-collect path keyed on `row_count`).

### 3. `allocate` mutates shared `Candidate` objects
- **Where:** `flip/pipeline.py:330-338`
- **Problem:** when a candidate doesn't fit the remaining budget, `allocate` scales `qty` and
  `e_profit` *in place*. The same objects live in the `evaluated` list, so the CSV export and
  any later inspection show the scaled values instead of the fitted ones, and calling
  `allocate` twice gives different results. The linear `e_profit *= scale` is also only an
  approximation (fill probabilities don't rescale linearly with qty), which is fine as a
  heuristic but deserves a comment.
- **Model / effort:** `claude-sonnet-5` / `medium` — a contained fix (copy-on-scale or
  dataclass `replace`), plus a regression test.

### 4. Backtest allocation diverges from the live policy
- **Where:** `flip/backtest.py:186-190` vs `flip/pipeline.py:318-344`
- **Problem:** the backtest's greedy loop skips any plan whose full cost exceeds remaining
  budget (no qty scale-down) and applies no category caps. The live `allocate` does both. The
  backtest is explicitly a *calibration check* for the live policy, but it is calibrating a
  different policy — realized GP/cycle and drawdown are not comparable to what `flip run`
  would actually trade, especially with small budgets where scale-down matters most.
- **Model / effort:** `claude-opus-4-8` / `high` — best fixed by extracting/reusing the real
  `allocate` in the backtest so the two can't drift again.

### 5. API client retries non-retryable 4xx errors; non-atomic cache writes
- **Where:** `flip/api.py:49-59`, `flip/api.py:99-107`
- **Problem:** the retry loop catches all `httpx.HTTPError`, so a 400/404 (e.g. a malformed
  timestamp) is retried three times with backoff before failing — pure wasted time and API
  load. Separately, `_cache_path(url).write_text(...)` is not atomic; a crash mid-write leaves
  a truncated JSON file (the read path tolerates it via `JSONDecodeError`, but the entry is
  then permanently poisoned until TTL expiry).
- **Fix shape:** retry only on 5xx/429/transport errors; write cache via temp file + rename.
- **Model / effort:** `claude-sonnet-5` / `low` — well-understood patterns, small diff.

### 6. Dead code
- **Where:** `flip/cli.py:38-43` (`_gather_market` is never called; `_run_pipeline` duplicates
  its body), `flip/cli.py:270-272` (gap count computed for the empty-DB branch, then the
  function returns before using it).
- **Problem:** maintenance noise; the duplicated gather logic invites the two copies drifting.
- **Model / effort:** `claude-haiku-4-5` (effort n/a — unsupported on Haiku) — mechanical
  deletion/deduplication.

---

## Inefficiencies

### 7. No index for item-keyed queries
- **Where:** `flip/store.py` schema (`five_minute` PK is `(ts, item_id) WITHOUT ROWID`)
- **Problem:** the table is physically ordered by `ts` first, so `load_item_series`,
  `load_all_series(item_ids=...)`, and `top_items_by_volume` all scan the full table when
  filtering by item. With ~3,000–4,000 items per 5-minute window this grows by tens of
  millions of rows per year of collection; per-item reads degrade linearly.
- **Fix shape:** add `CREATE INDEX idx_item_ts ON five_minute(item_id, ts)` (idempotently in
  `SCHEMA`), or flip the PK order if `ts`-first access isn't needed.
- **Model / effort:** `claude-sonnet-5` / `medium` — small change but should include a
  `EXPLAIN QUERY PLAN` check and consideration of the existing DB file.

### 8. `hampel_mask` is an O(n·window) pure-Python loop, recomputed per backtest cycle
- **Where:** `flip/model.py:16-36`; amplified by `flip/backtest.py:171-177`, which re-slices
  and re-cleans each item's full history for every cycle
- **Problem:** two `np.median` calls per point inside a Python loop, run per item × side ×
  cycle. On a DB-sourced backtest with 5m buckets (288/day) and 75 items this is the dominant
  cost and grows quadratically with history length.
- **Fix shape:** vectorize with `numpy.lib.stride_tricks.sliding_window_view` (or
  `scipy.ndimage.median_filter`), and/or clean each item once and slice cleaned arrays per
  cycle.
- **Model / effort:** `claude-opus-4-8` / `high` — numerically sensitive; the vectorized
  version must be verified mask-identical on edge cases (window edges, MAD == 0).

### 9. Unbounded `.cache/` growth
- **Where:** `flip/api.py` (`_cache_path` / `_get`)
- **Problem:** TTLs govern *reads*, but nothing ever deletes files. The directory already holds
  ~2,000 JSON files; every timeseries URL (per item × timestep) adds one per fetch cycle.
- **Fix shape:** prune files older than the largest TTL at `ApiClient` init, or on a
  probabilistic trigger.
- **Model / effort:** `claude-sonnet-5` / `low`.

---

## Strategic gaps

### 10. The EV score ignores the one-sided-fill downside
- **Where:** `flip/pipeline.py:265` (`ev = net * qty * p_buy * p_sell`)
- **Problem:** expected profit counts only the branch where *both* legs fill. The branch where
  the buy fills but the sell doesn't — stuck inventory dumped at the bid, the exact scenario
  the backtest's `_simulate` penalizes with its pessimistic exit — contributes zero cost to
  the ranking. Consequence: wide-spread, low-`p_sell` items look systematically better than
  they are, which is precisely the class of item the `min_hourly_edge_gp` gate lets through.
  This is the largest gap between the model that ranks trades and the P&L the backtest
  measures.
- **Fix shape:** add an expected-loss term, e.g.
  `EV ≈ p_buy·p_sell·net·qty − p_buy·(1−p_sell)·expected_exit_loss·qty`, with the exit loss
  estimated from the bid-side distribution (mirroring `_simulate`'s exit logic).
- **Model / effort:** `claude-fable-5` / `xhigh` — a quant-modeling change that must stay
  consistent across `evaluate_item`, `advise_sell`, and the backtest, and be re-calibrated
  against backtest output.

### 11. `ou_half_life` assumes evenly spaced buckets
- **Where:** `flip/model.py:49-65` (used at `flip/pipeline.py:219` and `flip/backtest.py:64`)
- **Problem:** the AR(1) fit treats consecutive *observed* mid prices as one-bucket-apart, but
  the cleaned 5m series has holes (config allows coverage as low as 0.10). A gap of k buckets
  makes Δp span k·5min while the regression counts it as one step, biasing β and therefore the
  half-life and the `mean_reversion`/`half_life` gates that key off it.
- **Fix shape:** fit on time-aware differences (regress Δp against p·Δt, or resample/interpolate
  to a regular grid before fitting), and decide gate semantics for very gappy series.
- **Model / effort:** `claude-fable-5` / `xhigh` — same modeling cluster as #10; the statistics
  need care, and both live and backtest call sites must change together.

### 12. Holdings are not integrated into the capital budget
- **Where:** `flip/pipeline.py:318-344`, `flip/config.py` (`available_gold`, `holdings`)
- **Problem:** `allocate` budgets from `available_gold` alone. Capital tied up in
  `cfg.holdings` (positions the SELL table is advising on) isn't subtracted, so with open
  positions the shortlist plans to deploy gold the user doesn't have liquid.
- **Fix shape:** define `available_gold` semantics explicitly (liquid vs total) and subtract
  `Σ qty·avg_cost` of holdings (or add a config flag) before allocation.
- **Model / effort:** `claude-opus-4-8` / `high` — small code change but a product-semantics
  decision that ripples into CLI docs and config.

### 13. Silent data-loss paths hide failures from the user
- **Where:** `flip/api.py:109-124` (`fetch_all_timeseries` drops errored items with no
  warning), `flip/cli.py:72-75` (a holding whose fetch failed silently disappears from the
  SELL table)
- **Problem:** a transient per-item HTTP failure looks identical to "item filtered out". For
  holdings this is worst: the user gets no sell advice and no indication anything failed.
- **Fix shape:** return/log the failed IDs; render holdings with failed fetches as a
  `NO DATA`-style row instead of omitting them.
- **Model / effort:** `claude-sonnet-5` / `medium`.

### 14. Config-vs-code risk drift, and unverified tax constants
- **Where:** `config.yaml` vs `flip/config.py` defaults
- **Problem:** the live `config.yaml` sets `max_position_frac: 1`, `cash_reserve_frac: 0`, and
  `min_coverage: 0.10` — effectively disabling the position-sizing cap, the cash reserve, and
  most of the data-quality gate that the pipeline carefully implements. That may be a
  deliberate small-account choice, but nothing records it, and the defaults in `config.py`
  tell a different story. Separately, the GE tax parameters (`tax_rate: 0.02`, cap 5M,
  min-price 50, bond exemption) carry a "verify against the wiki" comment with no verification
  step — a tax-rule change would silently corrupt every net-profit figure.
- **Fix shape:** document the intended risk posture (comments or a README section), and do a
  one-off verification of current GE tax rules against the OSRS wiki, updating constants and
  the exemption list as needed.
- **Model / effort:** `claude-opus-4-8` / `medium` — mostly judgment and external
  verification (web search) rather than code.

---

## Summary table

| # | Type | Finding | File | Model | Effort |
|---|------|---------|------|-------|--------|
| 1 | Bug | Partial current window frozen by `INSERT OR IGNORE` | `flip/cli.py:249` | `claude-opus-4-8` | high |
| 2 | Bug | Empty windows permanently mask gaps | `flip/store.py:69` | `claude-opus-4-8` | high |
| 3 | Bug | `allocate` mutates shared candidates | `flip/pipeline.py:330` | `claude-sonnet-5` | medium |
| 4 | Bug | Backtest allocation ≠ live `allocate` | `flip/backtest.py:186` | `claude-opus-4-8` | high |
| 5 | Bug | 4xx retried; non-atomic cache writes | `flip/api.py:49` | `claude-sonnet-5` | low |
| 6 | Bug | Dead code (`_gather_market`, unused gap count) | `flip/cli.py:38` | `claude-haiku-4-5` | n/a |
| 7 | Inefficiency | No `(item_id, ts)` index → full scans | `flip/store.py:11` | `claude-sonnet-5` | medium |
| 8 | Inefficiency | Python-loop Hampel filter, recomputed per cycle | `flip/model.py:16` | `claude-opus-4-8` | high |
| 9 | Inefficiency | Unbounded `.cache/` growth | `flip/api.py:32` | `claude-sonnet-5` | low |
| 10 | Strategic | EV has no one-sided-fill downside term | `flip/pipeline.py:265` | `claude-fable-5` | xhigh |
| 11 | Strategic | OU half-life ignores series gaps | `flip/model.py:49` | `claude-fable-5` | xhigh |
| 12 | Strategic | Holdings capital not budgeted | `flip/pipeline.py:318` | `claude-opus-4-8` | high |
| 13 | Strategic | Silent per-item fetch failures | `flip/api.py:109` | `claude-sonnet-5` | medium |
| 14 | Strategic | Risk config drift + unverified GE tax rules | `config.yaml` | `claude-opus-4-8` | medium |
