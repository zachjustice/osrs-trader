# Plan: Model calibration overhaul — sequential fills, uncertainty, slot-hours

The model predicts fills too confidently, and ranking by expected profit
puts the most-wrong estimates at the top (top half of suggestions realized
52% of predicted profit; bottom half 92%). Three structural fixes: measure
the sequential round-trip event directly instead of multiplying independent
probabilities (Phase 1); rank on a lower confidence bound so noise can't
win (Phase 2); split the horizon into a buy window and a longer sell
window, ranked by profit per slot-hour (Phase 3). Phase 4 validates, Phase
5 fixes the data collector the whole loop depends on.

Full evidence and decision history: `tuning/feedback.md` and
`tuning/CHANGELOG.md`, entries 2026-08-08 through 2026-08-08 (c). Baseline
numbers to beat: `plans/done/2026_08_08-model-calibration-log.md`.

## Rules (all phases)

1. **One canonical event.** Model, grader, and backtest all score exactly:
   *bid touches the buy price within the buy window; then ask touches the
   sell price within the sell window after that touch.* If you change the
   definition in one place, change it in all three in the same phase.
2. **No new config knobs** except `sell_window_hours` (Phase 3).
3. **Journal schema changes are additive**: idempotent
   `ALTER TABLE ... ADD COLUMN` migration in `flip/store.py`, run at
   connect. Old rows must keep working.
4. **Validation gate per phase**: `uv run pytest` green, and
   `uv run flip backtest --source db` calibration not regressed vs the
   number the previous phase recorded in the log. Record your numbers.
5. **Frozen while this plan is in flight**: `rho`,
   `recency_half_life_hours`, `min_edge`, the q grid values. (`rho` stops
   being *used* in Phase 1; do not delete or retune it.)
6. **Log every phase**: append an entry to
   `plans/done/2026_08_08-model-calibration-log.md` (format at top of that file) and a
   validation entry to `tuning/CHANGELOG.md`.

## Definitions used throughout

- `horizon_hours` — the buy window: how long a buy offer sits before the
  operator revisits and reprices. Phases 1–2 leave it at 12; Phase 3 sets
  it to 4.
- `sell_window_hours` — how long the sell may take after the buy fills.
  Does not exist until Phase 3; Phases 1–2 use `horizon_hours` in its
  place.
- "Censor-safe": a lookback bucket may only be a measurement start point
  if a full window of data exists after it. Buckets too close to the end
  of the lookback are excluded, never counted as failures.

## Phases

Phases 1 → 2 → 3 → 4 run in order. Phase 5 is independent; run it first or
in parallel.

| Phase | Title | Model |
|---|---|---|
| 1 | Windowed fill estimators + grader alignment | opus |
| 2 | Lower-confidence-bound ranking | opus |
| 3 | Sell window + gp/slot-hour ranking | opus |
| 4 | Backtest alignment + before/after validation | sonnet |
| 5 | Collection reliability | haiku |

---

## Phase 1 — Windowed fill estimators + grader alignment (opus)

**Files**: `flip/model.py`, `flip/pipeline.py`, `flip/grade.py`, `tests/`.

Add two pure functions to `flip/model.py`. Both are granularity-agnostic
(`bucket_seconds` parameter), both use censor-safe start populations, and
both weight start points with `decay_weights` using a **half-life equal to
the window length** — not `recency_half_life_hours`, which weights levels
only.

1. `window_touch_fraction(prices, ts, level, side, window_buckets,
   bucket_seconds, weights=None) -> (p_hat, n_starts)`
   - Start population: every grid position `t` in the lookback that is
     censor-safe (`t` itself need not have traded).
   - Outcome for `t`: 1 if any bucket in `(t, t + window]` has
     `price <= level` (side="buy") or `price >= level` (side="sell").
   - Returns the weighted mean of outcomes and the raw start count.
2. `round_trip_fraction(bid_prices, bid_ts, ask_prices, ask_ts, buy, sell,
   window_buckets, bucket_seconds, weights=None) -> (p_sell_given_buy,
   n_conditioning)`
   - Conditioning set: censor-safe bid buckets with `bid_price <= buy`.
   - Outcome: 1 if any ask bucket in `(t, t + window]` has
     `ask_price >= sell`.
   - Empty conditioning set → `(0.0, 0)`.
   - If fewer than 8 conditioning buckets survive on the 5m series, refit
     on the 1h series (already fetched and passed to `evaluate_item`).
     Clean the 1h sides first, same as 5m: non-null price, volume ≥ 1,
     Hampel with `hampel_window`/`hampel_k`. Never feed raw buckets.

Wire into `evaluate_item` (`flip/pipeline.py`), inside the q grid loop:

- `p_buy = window_touch_fraction(bid…, buy, "buy",
  window_buckets=buckets_in_horizon)`
- `p_sell = round_trip_fraction(…, window_buckets=buckets_in_horizon)`
- `ev = net * qty * p_buy * p_sell`
- `fill_probability` and `rho` are no longer called here. Leave both in
  place (backtest still uses `fill_probability` until Phase 4).
- Journal the conditional value in the existing `p_sell` column. Label it
  "P(sell|buy)" in `flip explain` and the shortlist table.

Align the grader (`flip/grade.py`) to the canonical event:

- Search the sell touch in `(buy_touch, buy_touch + horizon]` — it may
  extend past `run_ts + horizon`.
- A suggestion is gradeable once `run_ts + 2 × horizon` has elapsed;
  update the pending split in `grade_all` and the series load span.
- Compute coverage over the span actually searched.
- Apply to all journal rows, old and new. (Phase 4 compares eras by
  `run_ts`; do not build dual grading paths.)

**Tests**:
- Downtrending series (bid touches late, ask touches early):
  `round_trip_fraction` ≈ 0 where the old independent product was high.
- Rangebound series: sequential ≈ product.
- Censoring: trailing buckets are excluded, not failures.
- Empty conditioning → `(0.0, 0)`; starved 5m set (<8) falls back to 1h.
- `window_touch_fraction` matches a brute-force count on synthetic data;
  a level touched once in 24h no longer yields P ≈ 1.
- Grader: sell touch after `run_ts + horizon` but within
  `buy_touch + horizon` grades `filled`; suggestion inside
  `run_ts + 2 × horizon` is pending.

**Acceptance**: pytest green; `flip run` shortlist no longer shows
saturated ~1.00 probabilities unless the level genuinely traded through
the whole lookback; backtest number recorded in the log.

---

## Phase 2 — Lower-confidence-bound ranking (opus)

**Files**: `flip/model.py`, `flip/pipeline.py`, `flip/store.py`,
`flip/cli.py`, `tests/`.

Helpers in `flip/model.py`:

- `effective_sample_size(weights) -> float` — Kish: `(Σw)² / Σw²`; 0 for
  empty.
- `wilson_lower_bound(p_hat, n_eff, z=1.0) -> float` — Wilson score
  interval lower bound. `z` is a fixed constant, not config. `n_eff=0 → 0`.
- Overlapping windows share outcomes, so cap the sample size at one
  independent observation per non-overlapping window:
  `n_eff = min(effective_sample_size(weights), span_hours / window_hours)`
  where `span_hours` is the time spanned by the censor-safe start
  population. Use this `n_eff` for both Phase 1 estimators.

In `evaluate_item`:

- Compute `p_buy_lcb` and `p_sell_lcb` from the Phase 1 point estimates.
- `e_profit` (ranking, allocation, `min_profit`) uses the LCB values.
- Keep point estimates on the `Candidate`; `flip explain` shows both plus
  `n_eff`.

Journal (`flip/store.py` migration + `insert_suggestions` +
`flip grade --csv`):

- New columns: `p_buy_lcb REAL`, `p_sell_lcb REAL`, `ess_buy REAL`,
  `ess_sell REAL`.
- `p_buy`/`p_sell` keep the point estimates — calibration is judged on
  those. Journaled `e_profit` is the LCB-based ranking value.

**Tests**:
- Kish ESS: uniform weights → n; one dominant weight → ≈1.
- Overlap cap: 24h span, 4h window → n_eff ≤ 5; Wilson LCB at p_hat=1,
  n_eff=5 ≈ 0.68.
- Same p_hat, different n_eff → higher-n_eff item ranks first.
- Migration: old-schema DB opens, gains columns, old rows read as None.

**Acceptance**: pytest green; no shortlisted row has an LCB ≈ 1.00 with
single-digit `n_eff`; backtest (point estimates) not regressed vs Phase 1.

---

## Phase 3 — Sell window + gp/slot-hour ranking (opus)

**Files**: `flip/config.py`, `config.yaml`, `flip/pipeline.py`,
`flip/grade.py`, `flip/store.py`, `flip/cli.py`, `tests/`, `PLAN.md`,
`README.md`.

Config:

- Add `sell_window_hours: 36` with a comment marking it a starting point
  from operator history, to be validated by `flip grade` — not a fitted
  constant.
- Set `horizon_hours: 4` (the revisit cycle).
- Change the half-life gate in `evaluate_item` from
  `hl <= cfg.horizon_hours` to `hl <= cfg.sell_window_hours`.

Estimation:

- `round_trip_fraction` now gets `window = sell_window_hours`. When
  `sell_window_hours > 12`, estimate on the cleaned 1h series (the 5m
  series is too short to be censor-safe); otherwise keep 5m. Note: a 1h
  *average* touching the level is a stricter event than the grader's 5m
  average, so long-window predictions run conservative — expected, do not
  correct for it.
- `expected_hold_h` = recency-weighted median time from buy-touch to first
  sell-touch among successful conditioning outcomes. Store on `Candidate`
  and in the journal.

Ranking:

- `score = e_profit_lcb / expected_slot_hours` with
  `expected_slot_hours = horizon_hours / 2
                       + p_sell_lcb × expected_hold_h
                       + (1 − p_sell_lcb) × sell_window_hours`
  (a failed sell occupies the slot for the full window; use the same
  `p_sell_lcb` as the numerator).
- `allocate` sorts by `score`. `min_profit_per_slot` stays as an absolute
  gp floor.

Journal and grader:

- Migration: add `sell_window_hours REAL`, `expected_hold_h REAL`.
- Grader: buy touch in `[run_ts, run_ts + horizon]`; sell touch in
  `(buy_touch, buy_touch + sell_window]`, reading the row's stored
  `sell_window_hours`. Rows with NULL use `sell_window := horizon_hours`.
  Gradeable once `run_ts + horizon + sell_window` has elapsed. The grader
  stays at 5m granularity.
- Grade summary: add realized vs predicted hold (median
  `sell_touch − buy_touch` vs journaled `expected_hold_h`).

Output and docs:

- Shortlist table: add `Hold` and `gp/slot-hr` columns.
- Update `PLAN.md` §2.4/§2.6 and README for the two windows and the
  per-slot-hour objective.

Expected side effect, do not "fix": shrinking horizon 12 → 4 cuts
flow-based `qty` ~3× on commodities (one visit captures one visit's flow).
Gear floored by `impact_free_units` is unaffected. Do not inflate
`participation` to compensate.

**Tests**:
- 1h-granularity round-trip estimation on synthetic data.
- Grader honors stored `sell_window_hours`; NULL falls back to horizon.
- Pending: inside `horizon + sell_window` is pending.
- Ranking: slow-hold high-profit vs fast-hold modest-profit order flips
  under the slot-hour score.
- Failed-sell branch dominates `expected_slot_hours` when `p_sell_lcb` is
  low.
- Migration idempotency.

**Acceptance**: pytest green; old journal rows still grade via the
fallback; a wide-spread thin-book rangebound item (Mind shield profile)
appears in `flip run` output; backtest number recorded.

---

## Phase 4 — Backtest alignment + before/after validation (sonnet)

**Files**: `flip/backtest.py`, `tests/`, `tuning/CHANGELOG.md`.

Align:

- Audit `_plan_item`/`_simulate` against the canonical event (Rule 1):
  sequential fill, buy in the buy window, sell in `sell_window_hours`
  after the buy fill bucket — identical to `grade_suggestion`. Fix any
  divergence. Remove or repoint anything still using `fill_probability`.

Compare:

- Before run: check out the last pre-Phase-1 commit in a worktree, with
  the pre-Phase-3 `config.yaml` from git history (`load_config` rejects
  unknown keys, so the old code cannot read a config containing
  `sell_window_hours`).
- After run: HEAD with current config.
- Pin the same DB replay range (explicit end timestamp) for both runs.
- Present the result as a comparison of systems (code + config), not a
  code-only diff.
- Re-run `flip grade` and report calibration sliced by `run_ts`
  (pre-Phase-1 rows vs post: the journaled semantics differ; never
  average across the boundary).

Judge:

- Calibration is judged on the **point estimates** (`p_buy`/`p_sell`).
  The after gaps must be narrower than the before gaps (baseline:
  P(buy) 95→81, P(sell|buy) 97→71).
- The LCB-based `e_profit` is designed to be conservative:
  realized/expected ≥ the 0.59 baseline is success; ≥ 1.0 is not
  miscalibration. Long-sell-window rows run conservative on the sell side
  by construction (Phase 3).
- Write the before/after table into the plan log and the Validation
  section of the 2026-08-08 `tuning/CHANGELOG.md` entry.

**Acceptance**: the table exists with real numbers. If calibration did not
improve, write that plainly and STOP — do not tune knobs to force it; the
finding goes back to the operator.

---

## Phase 5 — Collection reliability (haiku, independent)

**Files**: as the diagnosis requires; likely `README.md`, crontab or
launchd, `flip/cli.py`.

- Diagnose recent gaps: query `collected_windows` for missing timestamps
  in the last 72h; correlate with the scheduler's logs. Determine whether
  the cron entry is installed and firing, and whether `flip collect`
  fails on sleep/network loss.
- Fix the root cause. On macOS prefer a launchd plist with
  `StartInterval` (missed-while-asleep runs fire on wake) over cron;
  document whichever is installed.
- Add `flip collect --status --strict`: exit non-zero if the last 24h has
  gaps. Keep it ~10 lines.
- Do not backfill deep history beyond existing `--backfill-hours`
  behavior; a reliable last-72h stream is what grading needs.

**Acceptance**: a day after the fix, `flip collect --status` shows 0 gaps
in the last 24h (note the date checked). `--strict` exits 1 on a DB with a
synthetic gap, 0 on a healthy one (test).
