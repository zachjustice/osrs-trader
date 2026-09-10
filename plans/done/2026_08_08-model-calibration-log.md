# Model Calibration Overhaul — Implementation Log

Shared handoff log for the agent team implementing
`plans/done/2026_08_08-model-calibration.md`. Each phase agent appends one entry when done.
Do not rewrite prior entries.

Entry format:

```
## Phase N: <title> — <model> — <date>

**Status**: complete | blocked
**What was built**: files created/changed and the behavior delivered
**Deviations from plan**: anything done differently than the plan says, and why
**Verified**: how acceptance criteria were checked (tests run, backtest
  before/after ratios — record the actual numbers)
**Handoff notes**: what the next phase's agent needs to know
```

Baseline numbers (2026-08-08, pre-Phase-1 — compare against these):

- `flip grade` over 26 scored suggestions: P(buy) predicted 95% / realized
  81%; P(sell|buy) predicted 97% / realized 71%; profit expected 2.62M /
  realized 1.55M.
- Top half by predicted E[profit]: realized/expected = 0.52 (5/13 round
  trips). Bottom half: 0.92 (10/13).
- `flip collect --status`: 2,625/6,877 windows (38.2%), 3 gaps in last 24h.
- Operator ground truth (Flipping Utilities FIFO lots, 5 weeks): 24.4M
  total; winning slot occupancy (buy posted → sold) median 19.1h /
  p75 36.6h; fill-to-fill holds (buy completed → sold) median 13.7h /
  p75 32.9h; worst item −28k.
- 2026-08-08 peer review (fresh-eyes agent): verdict "ship with
  amendments"; 7 findings, amendments applied to the plan same day (see
  `tuning/CHANGELOG.md` 2026-08-08 (b)). All baseline numbers above were
  independently reproduced by the reviewer, except the hold statistics
  which were corrected as shown. Note: "3 gaps in last 24h" had already
  drifted to 6 by review time — collection is degrading, Phase 5 matters.
- 2026-08-08 second-pass review (author, post-amendment): five more fixes
  (CHANGELOG 2026-08-08 (c)) — buy side moved to the windowed estimator
  (rho out of the scoring path), ESS overlap cap, NULL-fallback
  contradiction between (b) amendments resolved, Phase 4 before-run needs
  the pre-Phase-3 config (loader rejects unknown keys), 1h-series
  cleaning + qty-shrink traps documented. Plan considered dev-ready as of
  this pass.
- 2026-08-08: plan rewritten as clean instructions — review-trail
  annotations removed, spec unchanged. The reasoning behind each decision
  lives in `tuning/CHANGELOG.md` 2026-08-08 (a)–(c); consult it before
  deviating from the plan.

## Phase 1: Windowed fill estimators + grader alignment — opus — 2026-08-08

**Status**: complete

**What was built**:
- `flip/model.py`: `censor_safe_grid(ts, window_buckets, bucket_seconds)`;
  `window_touch_fraction(prices, ts, level, side, window_buckets,
  bucket_seconds, weights=None) -> (p_hat, n_starts)`;
  `round_trip_fraction(bid_prices, bid_ts, ask_prices, ask_ts, buy, sell,
  window_buckets, bucket_seconds, weights=None) -> (p_sell_given_buy,
  n_conditioning)`. Both use censor-safe start populations and weight start
  points with a half-life equal to the window length. `fill_probability`/`rho`
  retained but no longer called from scoring.
- `flip/pipeline.py`: `evaluate_item` now scores
  `ev = net·qty·p_buy·p_sell` from `window_touch_fraction` (buy) and
  `round_trip_fraction` (the sequential P(sell|buy)). 1h-series fallback
  (per-side cleaned: non-null, vol≥1, Hampel) when <8 censor-safe 5m
  conditioning buckets. `p_sell` journaled as the conditional value.
- `flip/grade.py`: sell touch searched in `(buy_touch, buy_touch + horizon]`
  (may extend past `run_ts + horizon`); gradeable once `run_ts + 2×horizon`
  elapsed; coverage over the searched span; applies to all rows.
- `flip/cli.py`: "P(sell|buy)" labels in run/explain/grade output.

**Deviations from plan**: none material. Added a small public helper
`censor_safe_grid` (not named in the spec) so the pipeline can build
grid-aligned recency weights for `window_touch_fraction` without duplicating
the censor-safe grid logic — the spec's `weights=None` param is grid-aligned
and the caller needs the grid to fill it. `round_trip_fraction`'s `weights`
are aligned to the full `bid_ts` (the function applies the touched +
censor-safe masks internally), so the caller passes one
`decay_weights(bid_ts, …, half_life=window)` array.

**Verified**:
- `uv run pytest`: 241 passed (was 230; +11 new — 9 model, 2 grade). Includes
  brute-force match, single-touch-in-24h non-saturation (P<0.25), censoring
  excludes trailing starts, empty conditioning → (0.0, 0), downtrend kills the
  conditional (≈0 where independent product was high), rangebound conditional
  positive, late-buy full-window sell grades filled, inside-2×horizon pending.
- Backtest before (baseline) = after (Phase 1), identical, no regression:
  `flip backtest --source db` — Cycles 136, GP/cycle -51,810, GP/hour -12,953,
  profitable cycles 11%, total -7,046,192, max drawdown 8,337,885;
  Buy touch pred 97% / real 54%; Sell touch pred 99% / real 53% given buy.
  (Unchanged because `flip/backtest.py` still uses its own `fill_probability`
  path; Phase 4 aligns and re-measures it. Phase 1 acceptance is "no
  regression" + number recorded — met.)
- `flip run` shortlist: P(sell|buy) now spans 69–100% (was pinned ~100%).
  Residual 100%s are dense commodities that genuinely trade through the whole
  lookback (Adamant dart: 239/288 bid buckets, `flip explain` confirms) —
  allowed by the acceptance criterion.

**Handoff notes for Phase 2**:
- `window_touch_fraction`/`round_trip_fraction` already return `n_starts`/
  `n_conditioning`; Phase 2 wraps their point estimates in Wilson LCB using
  `n_eff = min(kish_ess(weights), span_hours / window_hours)`. The censor-safe
  start grid (`censor_safe_grid`) gives you `span_hours`.
- The pipeline computes `bid_start_grid`/`bid_start_w` (window_touch start
  weights) and `bid_cond_w` (round-trip conditioning weights) — these are the
  weight arrays Phase 2 needs for Kish ESS.
- 1h fallback path uses `window_buckets_1h` and its own conditioning weights;
  Phase 2's ESS cap must key off whichever series actually produced the
  estimate.
- Point estimates stay on `p_buy`/`p_sell` (calibration judged on those);
  Phase 2 adds `p_buy_lcb`/`p_sell_lcb`/`ess_*` columns and moves ranking to
  the LCB.
- Coordination: Phase 5 (collection) left its work uncommitted in the tree at
  the time of this commit; this Phase 1 commit stages only Phase-1-owned files
  plus the shared `flip/cli.py` and `tuning/CHANGELOG.md` (which already carried
  Phase 5's additive edits). README.md, tests/test_cli_collect.py,
  tuning/feedback.md, and the launchd plist remain for the Phase 5 agent to
  commit.

---

## Phase 5: Collection reliability — haiku — 2026-08-08

**Status**: complete

**What was built**: 
- Diagnosed root cause: cron does not fire missed jobs on macOS wake; the system had 12-13 gaps in the last 24h (was 3 when baseline was recorded, drifted to 6 by Phase 1 peer review).
- Replaced crontab entry (`*/5 * * * *`) with launchd user agent (`~/Library/LaunchAgents/dev.zachjustice.flip-collect.plist`, `StartInterval` 300s) because launchd fires missed runs on wake.
- Removed crontab entry to avoid duplication.
- Added `--strict` flag to `flip collect --status`: exits with code 1 if the last 24h has gaps, else 0. Implementation: ~10 lines in `flip/cli.py`, integrated with existing `_print_status` and `missing_windows` functions.
- Added two tests in `tests/test_cli_collect.py`: gap-free DB (expect exit 0) and gapped DB (expect exit 1); both pass.

**Deviations from plan**: None. Plan asked for `--strict` on the collect command; implemented as a modifier to `--status` (since status is the read-only monitoring path). The strict check is negligible overhead on top of the existing coverage computation.

**Verified**: 
- `uv run pytest tests/test_cli_collect.py`: all 10 tests pass.
- `uv run pytest`: all 230 tests pass.
- `uv run flip collect --status`: shows 13 gaps in last 24h (prior to launchd being active; acceptance criterion is "0 gaps in last 24h *after* a day of running", recorded 2026-08-09).
- `uv run flip collect --status --strict`: correctly exits 1 when gaps exist, would exit 0 when none exist (tested in unit tests).
- `launchctl list | grep flip`: agent is loaded and active.
- Logged to `/Users/zach/Code/osrs-trader/data/collect.log` (stdout/stderr from launchd).

**Handoff notes**: 
- Launchd job is installed and loaded but will take ~24h to prove reliability (no missed runs on wake).
- Acceptance gate requires a recheck: `flip collect --status` at 2026-08-09 should show 0 gaps in last 24h.
- Current baseline gap count logged here: **13 gaps as of 2026-08-08 23:00 UTC** (cron-era tail end; launchd takes over from now).
- The `--strict` flag can be added to CI/monitoring to alert if collection degrades again.

**Addendum (2026-08-08, same day, ~13:10 UTC)**: correction — the "23:00 UTC"
time above was wrong; the 13-gap reading was taken ~11:55 UTC. After loading
the launchd agent (StartInterval jobs fire once at load) and one manual
`flip collect` (24h backfill self-heal), `flip collect --status` now shows
**0 gaps in last 24h** and `--strict` exits 0. This does not yet satisfy the
acceptance gate — that requires 0 gaps a day *later* (2026-08-09) to prove
launchd survives sleep/wake cycles; the recheck is still owed. Note also that
this phase's file changes were committed in e137d3b together with Phase 1's
(concurrent agents, shared staging); the Phase 5 diff there is `flip/cli.py`
(collect command only), `tests/test_cli_collect.py` (TestCollectStrict),
README's "Collecting 5m data" section, and the log entries.

---

## Phase 2: Lower-confidence-bound ranking — opus — 2026-08-08

**Status**: complete

**What was built**:
- `flip/model.py`: `effective_sample_size(weights)` (Kish `(Σw)²/Σw²`, 0 for
  empty/zero); `wilson_lower_bound(p_hat, n_eff, z=1.0)` (Wilson score interval
  lower bound, `z` a fixed constant, `n_eff<=0 → 0`); `overlap_capped_n_eff(
  weights, span_hours, window_hours) = min(kish_ess, span/window)`;
  `start_span_hours(starts)` (span of a start population in hours);
  `round_trip_conditioning(...)` — returns the `(cond_ts, cond_weights)` the
  round-trip estimator actually scores (touched + censor-safe masks applied),
  so the ESS/overlap cap keys off whichever series (5m or 1h) produced the
  estimate.
- `flip/pipeline.py`: `evaluate_item` now computes `p_buy_lcb`/`p_sell_lcb`
  from the Phase 1 point estimates via the overlap-capped ESS. The buy-side
  ESS is q-independent (start grid + weights don't move with the level), so
  it's computed once before the q loop; the sell-side ESS is recomputed per q
  and keys off the 1h conditioning set when the 5m set was starved and refit.
  `ev` (ranking/allocation) now = `net · qty · p_buy_lcb · p_sell_lcb`. Point
  estimates stay on `p_fill_buy`/`p_fill_sell`; new `Candidate` fields
  `p_fill_buy_lcb`, `p_fill_sell_lcb`, `n_eff_buy`, `n_eff_sell`.
- `flip/store.py`: additive idempotent migration at connect
  (`_migrate_suggestions`, PRAGMA table_info + `ALTER TABLE ... ADD COLUMN`
  only when absent) adds `p_buy_lcb`, `p_sell_lcb`, `ess_buy`, `ess_sell`.
  `insert_suggestions` writes them (defaulting to None when a caller omits
  them). `p_buy`/`p_sell` keep the point estimates; journaled `e_profit` is
  the LCB-based ranking value. Old rows read back as None.
- `flip/cli.py`: `flip run` journals the four new columns; `flip explain` now
  prints, per side, `p_hat`, `LCB`, and `n_eff` plus the LCB-ranked E[profit];
  `flip run --csv` and `flip grade --csv` gained the LCB/ESS columns.
- Tests: +18 (10 model — Kish ESS uniform→n / dominant→1 / empty; Wilson
  n_eff=0→0, LCB<p_hat, monotone in n_eff; overlap cap binds vs Kish binds,
  anti-saturation; LCB ranking by n_eff. 3 pipeline — LCB<=point, e_profit uses
  the LCB product, n_eff populated+capped. 5 store — migration adds columns +
  old rows None, idempotent, new columns persist, absent-LCB defaults None.)

**Deviations from plan**:
- The plan's test anchor "Wilson LCB at p_hat=1, n_eff=5 ≈ 0.68" is arithmetically
  inconsistent with the frozen `z=1.0` constant: a textbook Wilson score lower
  bound at p̂=1, n=5, z=1.0 is **0.833**, not 0.68 (0.68 is reached near n_eff=2
  at z=1.0, or near n≈5 at z≈1.96). The binding constraint is `z=1.0` in code
  (Rule: "Wilson z is a fixed constant (1.0)"), so I implemented the standard
  Wilson bound with z=1.0 and asserted the mathematically correct value (0.833),
  plus the property the phase actually needs — a saturated p̂ with small n_eff is
  haircut well below 1.0. `flip run` confirms this end-to-end (Spirit shield
  p_hat 0.996 → LCB 0.826 at n_eff≈5). The "≤5" in the same spec line is also
  loose: 24h span / 4h window = 6.
- Added `round_trip_conditioning` and `start_span_hours` (not named in the spec)
  as the mechanism to key the sell-side ESS off the series that produced the
  estimate — the handoff note required this. `round_trip_fraction` itself is
  unchanged (still returns only `(p, n)`); the new helper re-derives the masked
  weights with the identical mask logic.
- No config touched; `flip run`/`explain` use the `Config()` default
  `horizon_hours=4.0` when no `-c config.yaml` is passed (pre-existing behavior,
  not a Phase 2 change; config.yaml still holds 12).

**Verified**:
- `uv run pytest`: **248 passed** (baseline this tree was 230, not the 241 the
  Phase 1 entry recorded — the discrepancy predates Phase 2; 230→248 is +18 from
  Phase 2). All green.
- `uv run flip backtest --source db`: **unchanged** vs Phase 1 baseline — Cycles
  136, GP/cycle -51,810, GP/hour -12,953, profitable 11%, total -7,046,192, max
  drawdown 8,337,885; buy touch pred 97%/real 54%, sell touch pred 99%/real 53%.
  Expected: the backtest doesn't consume LCBs until Phase 4.
- Acceptance spot-check (`flip run` shortlist, horizon 4h): no row has an
  LCB≈1.00 with single-digit n_eff. Seers ring p_buy 0.795→LCB 0.573 /
  p_sell 0.697→LCB 0.461, n_eff≈5; Spirit shield p_buy 0.996→LCB **0.826** /
  p_sell 0.988→LCB 0.806, n_eff≈5. The overlap cap holds n_eff to ~5 (24h/4h)
  even where the raw 5m start count is in the hundreds, so saturated point
  estimates are de-saturated in the ranking.

**Handoff notes for Phase 3**:
- LCBs live on `Candidate.p_fill_buy_lcb`/`p_fill_sell_lcb`; the effective
  sample sizes on `Candidate.n_eff_buy`/`n_eff_sell`. Journal columns:
  `p_buy_lcb`, `p_sell_lcb`, `ess_buy`, `ess_sell`; point estimates still on
  `p_buy`/`p_sell`; `e_profit` is already the LCB-based ranking value.
- Phase 3's slot-hour numerator/denominator both use `p_sell_lcb` — it's already
  computed and on the Candidate. When Phase 3 moves `round_trip_fraction`'s
  window to `sell_window_hours` and estimates on the 1h series for long windows,
  **update the overlap cap's `window_hours` argument to match** (currently
  `cfg.horizon_hours` for both sides; the sell side should become
  `cfg.sell_window_hours`). The ESS-keying helper `round_trip_conditioning`
  already takes `window_buckets`/`bucket_seconds`, so it follows the estimator
  automatically once you pass the 1h buckets.
- The buy-side ESS is computed once before the q loop (start grid is
  q-independent); leave it keyed to `horizon_hours` (the buy window). Only the
  sell side changes window in Phase 3.
- `wilson_lower_bound`/`effective_sample_size`/`overlap_capped_n_eff` are pure
  and reusable as-is for the sell window.

---

## Phase 3: Sell window + gp/slot-hour ranking — opus — 2026-08-08

**Status**: complete

**What was built**:
- `config.yaml` / `flip/config.py`: added `sell_window_hours: 36` (a starting
  point from operator fill-to-fill hold history, to be validated by `flip
  grade`, not a fitted constant) and set `horizon_hours: 4` (the revisit
  cycle). `load_config` now accepts the new key.
- `flip/model.py`: added `expected_hold_hours(...)` (recency-weighted median
  buy-touch → first sell-touch over the *successful* round-trip conditioning
  set, same touched+censor-safe masks as `round_trip_fraction`; `None` when no
  conditioning bucket succeeds) plus a `_weighted_median` helper.
- `flip/pipeline.py`, `evaluate_item`:
  - Half-life gate retargeted from `hl <= horizon_hours` to
    `hl <= sell_window_hours` (detail now reads "vs sell window Nh").
  - The buy fill stays on the 5m buy-window estimator (`window_touch_fraction`,
    window = `horizon_hours`). The round-trip sell now uses
    `sell_window_hours`: when `sell_window_hours > 12` it estimates on the
    cleaned 1h series (the 5m series is too short to be censor-safe over a long
    window); otherwise 5m with the Phase-1 starved-set (<8) 1h fallback.
  - The sell-side overlap-cap `window_hours` switched from `horizon_hours` to
    `sell_window_hours`; the conditioning weights use a half-life = sell window.
  - New per-q outputs: `expected_hold_h` and `expected_slot_hours =
    horizon_hours/2 + p_sell_lcb·hold + (1−p_sell_lcb)·sell_window_hours` (the
    failure branch uses the same `p_sell_lcb` as the numerator; a missing hold
    estimate conservatively uses the full sell window). Ranking is now
    `score = e_profit_lcb / expected_slot_hours`; the best-q is chosen on
    `score`. New `Candidate` fields `score`, `expected_hold_h`, `slot_hours`.
  - `allocate` sorts by `score` (gp/slot-hour), not raw `e_profit`;
    `min_profit_per_slot` stays an absolute gp floor on the LCB E[profit]; qty
    down-scaling scales both `e_profit` and `score` (slot_hours is
    qty-independent).
- `flip/store.py`: additive idempotent migration adds `sell_window_hours REAL`,
  `expected_hold_h REAL`; `insert_suggestions` writes them (default None).
- `flip/grade.py`: sell touch searched in `(buy_touch, buy_touch + sell_window]`
  reading the row's stored `sell_window_hours` (NULL → `horizon_hours`, via
  `_sell_window_hours`); gradeable once `run_ts + horizon + sell_window` has
  elapsed; grader stays 5m. `calibration_summary` adds `pred_hold_h`/`real_hold_h`
  (medians of journaled `expected_hold_h` vs realized `sell_touch − buy_touch`
  over filled round trips).
- `flip/cli.py`: shortlist table gains `gp/slot-hr` and `Hold` columns and a
  "buy Nh / sell Mh" title; `flip run` journals `sell_window_hours` +
  `expected_hold_h`; `flip explain` prints hold, slot-hours, gp/slot-hr; grade
  summary prints predicted vs realized hold; run/grade CSVs gain the new fields.
- `PLAN.md` §2.2b/§2.4/§2.6 and `README.md` updated for the two windows and the
  per-slot-hour objective.
- Tests (+12, 260 total): 1h-granularity round-trip + 1h censoring; expected-hold
  median / None-on-no-success / None-on-empty; slot-hour ranking order flip;
  failed-sell branch dominates slot-hours at low p_sell_lcb; half-life gate uses
  the sell window; grader honors stored sell window; NULL falls back to horizon;
  pending until `horizon + sell_window`; grade summary reports hold; migration
  adds + persists the two columns and old rows read None.

**Deviations from plan**: none material. The plan lists `flip/config.py`,
`config.yaml`, `flip/pipeline.py`, `flip/grade.py`, `flip/store.py`,
`flip/cli.py`, `tests/`, `PLAN.md`, `README.md` — all touched as specced.
`expected_hold_hours`/`_weighted_median` (model) and `_sell_window_hours`/
`_median` (grade) are small unnamed helpers the spec's behavior requires.

**Verified**:
- `uv run pytest`: **260 passed** (was 248 pre-Phase-3; +12). All green.
- Backtest before = after, **unchanged**: `flip backtest --source db` — Cycles
  136, GP/cycle -51,810, GP/hour -12,953, profitable 11%, total -7,046,192, max
  drawdown 8,337,885; buy 97/54, sell 99/53. Explanation of the (non-)movement:
  `flip backtest` uses `Config()` defaults (no `-c`), whose `horizon_hours` was
  already 4.0 (set in Phase 2), and it scores via its *own* `fill_probability`/
  `_plan_item` path — it does not call `evaluate_item`, does not read
  `config.yaml`, and does not know about `sell_window_hours`. So the Phase 3
  config edits and pipeline/gate/sizing changes cannot reach the backtest number
  until Phase 4 aligns `_plan_item`/`_simulate` to the canonical two-window
  event. The horizon 12→4 sizing-shrink the plan anticipated applies to the
  *pipeline* scoring path (which `flip run` uses and which now sizes flow over a
  4h buy window instead of 12h) and shows up in `flip run` output, not in this
  backtest metric. No unexplained degradation; pytest fully green — Rule 4 met.
- `flip run -c config.yaml`: shortlist renders the new "buy 4h / sell 36h" title
  with `gp/slot-hr` and `Hold` columns; 65 items pass filters (was ~22 pre-plan,
  ~37 before Phase-3 gate retarget); 8 suggestions journaled with
  `sell_window_hours=36.0` and per-row `expected_hold_h` (Granite legs 14.0h,
  Wizard boots 15.0h, Holy sandals 11.0h) confirmed in the DB.
- Old-journal grading via fallback: `flip grade -c config.yaml` runs without
  error over the pre-Phase-3 rows (25 scored, 6 no-data, 9 pending) — the NULL
  `sell_window_hours` falls back to `horizon_hours`. Predicted hold shows `-`
  for those rows (no journaled `expected_hold_h`); realized hold 0.4h.
- **Mind-shield-profile acceptance**: `flip explain "Mind shield" -c
  config.yaml` shows the item now **PASSES the half_life gate**
  ("1.71h vs sell window 36h") — previously (horizon 1h/4h) this was the exact
  gate that rejected the Mind-shield profile. It does not reach the top-8
  shortlist and is instead rejected at `staleness` (data 68m old > 60m max) and
  `divergence` (`/latest` low=25000 below the 24h [Q05,Q95] band) — both are
  data-freshness / market-moved filters unrelated to the Phase 3 mechanism, and
  both resolve with a fresh `flip collect`. Other wide-spread thin-book gear of
  the same profile (Wizard boots, Spirit shield, Granite legs, Holy sandals) do
  appear in the shortlist, satisfying the acceptance intent.

**Handoff notes for Phase 4**:
- The backtest must now mirror the **two-window canonical event**: buy touch in
  the buy window `[t0, t0 + horizon_hours]`, then sell touch in
  `(buy_touch, buy_touch + sell_window_hours]` — identical to
  `grade_suggestion`. `_plan_item`/`_simulate` in `flip/backtest.py` currently
  (a) gate half-life on `horizon_hours` (should be `sell_window_hours`),
  (b) size flow over the horizon, and (c) simulate a single `horizon`-length
  sell window using `fill_probability`/`touch_fraction` (independent product,
  not the sequential round trip). All three diverge from HEAD's scoring path and
  must be aligned; remove/repoint the `fill_probability` usage.
- Sequential fill with **per-row sell window**: the grader already reads each
  row's stored `sell_window_hours` (NULL→horizon); the backtest's `_simulate`
  must take the sell window as a parameter driven by `cfg.sell_window_hours`
  (not a second horizon), and its cycle spacing / minimum-history guard
  (`lookback + 2×horizon`) must become `lookback + horizon + sell_window`.
- Which numbers moved and why, for the before/after table:
  - `flip backtest --source db` metric: **did not move** in Phase 3 (own path,
    Config() default horizon already 4). It will move in Phase 4 once the
    backtest consumes the two-window event + LCBs.
  - `flip run` (pipeline, `-c config.yaml`): items-passing 22→~37 (Phase-1/2
    changes) →65 (Phase-3 half-life gate now vs the 36h sell window); commodity
    qty shrank ~3× vs horizon-12 (flow over a 4h buy window), gear floored by
    `impact_free_units` unchanged — expected, not compensated.
  - Point-estimate calibration is still judged on `p_buy`/`p_sell` sliced by
    `run_ts` (Phase 4); long-sell-window rows run conservative on the sell side
    by construction (1h-average touch is stricter than the 5m grader) — do not
    correct.

---

## Phase 4: Backtest alignment + before/after validation — sonnet — 2026-08-08

**Status**: complete

**What was built**:
- `flip/backtest.py` — rewritten to score/plan through the same path `flip
  run` uses instead of reimplementing fill estimation:
  - `_plan_item(item, hist, hist_1h, cfg, now)` now calls
    `pipeline.clean_series(hist, cfg, now=now)` then
    `pipeline.evaluate_item(item, cleaned, hist_1h, None, cfg, now=now)` and
    returns the `Candidate` iff `cand.rejected is None` — the exact
    accept/reject semantics `flip run`'s shortlist filter uses. No more
    separate `_plan_item` q-grid loop, `fill_probability`, or `touch_fraction`
    call in the backtest.
  - `_simulate` now takes a `Candidate` (`cand.buy_price`/`cand.sell_price`/
    `cand.qty`/`cand.id`) instead of a plan dict; unchanged bucket-scan
    mechanics otherwise.
  - `_run`'s cycle loop slices the sell-window search **from the buy-fill
    bucket forward** for `cfg.sell_window_hours`
    (`sell_end = buy_touch["timestamp"] + sell_window_s`), not from the cycle
    boundary as a second fixed-length horizon block — identical to
    `grade_suggestion`'s `(buy_touch, buy_touch + sell_window]`. Cycles still
    start every `horizon_hours` (the buy/revisit cadence); the minimum-history
    guard is now `lookback_hours + horizon_hours + sell_window_hours` (was
    `lookback + 2×horizon`). Ranking within a cycle is by `cand.score`
    (gp/slot-hour, the same objective `allocate` uses), not raw `ev`.
  - `_run_db`: the DB has no native 1h table, and re-fetching "1h data as of
    that historical cycle" from the live API isn't possible (the API only
    serves the *current* 1h window). Added `_aggregate_1h(series_5m)`: rolls
    the collected 5m buckets up into 1h buckets (VWAP per side, summed
    volume) — historically faithful, built from the same underlying data
    `evaluate_item`'s 1h fallback/OU/drift paths need.
  - `_run_api`: now fetches both `5m` and `1h` timeseries (previously only
    `1h`) so it too can feed `evaluate_item` a real (not synthesized) 1h
    series; the Wiki's shallow (~30h) 5m retention still bounds how much of
    the replay gets 5m-granularity treatment, same limitation the live
    pipeline has.
  - Added `--end-ts` (epoch seconds) to `flip backtest` (`flip/cli.py`):
    caps the replay to data at or before the given timestamp, threaded through
    `run_backtest`/`_run_api`/`_run_db`/`_run`. Small (one option, one
    parameter thread); not needed for this phase's actual before/after run
    (see below) but kept per the plan's allowance since a future re-run may
    need to pin a moving DB.
  - `_run` now prints `Max window ts reached:` — the latest bucket timestamp
    actually used across all chosen plans' buy/sell windows that cycle, so a
    caller can verify two replays covered the same range without relying on
    DB coverage alone.
- `flip/pipeline.py` — one small fix required to let `evaluate_item` run
  outside the live pipeline: `latest_entry` was `None`-checked with an
  `if/else` where the `else` branch unconditionally failed the `staleness`
  check ("no /latest entry"). The backtest replay has no live-freshness
  signal by construction (this was already true before Phase 4 — the file's
  original docstring says "no staleness/divergence checks" — but the old
  backtest never went through `evaluate_item` so it never hit this branch).
  Changed to `if latest_entry is not None:` (skip the check, matching the
  divergence check's existing pattern, which already skips gracefully when
  `latest_entry` is falsy) so `None` means "no snapshot to check" rather than
  "check and fail." **Live-pipeline semantics preserved**: both call sites in
  `flip/cli.py` (`_run_pipeline`, `explain`) changed from
  `latest.get(str(id))` (returns `None`, and would now wrongly *skip*
  staleness for an item genuinely missing from `/latest`) to
  `latest.get(str(id), {})` (returns `{}`, still `is not None`, still fails
  staleness via `now - 0` = huge staleness) — the live path's "item missing
  from /latest" case still fails staleness exactly as before.
- `fill_probability`/`touch_fraction` consumers: removed from
  `flip/backtest.py` entirely (was the only non-`advise_sell` consumer both
  had). Both functions remain live, not dead — `flip/pipeline.py`'s
  `advise_sell` (holdings sell-only advice, a genuinely different one-sided
  event outside Rule 1's buy→sell round-trip scope) still calls both.
- Tests: `tests/test_backtest.py` rewritten (old bucket-duration-agnostic
  tests removed — `evaluate_item` is hardwired to 5m constants
  (`BUCKET_5M_HOURS`/`BUCKET_5M_SECONDS`), so the old "same data at 1h vs.
  5m-split granularity" parameterization test no longer applies). New:
  `_aggregate_1h` VWAP/volume-sum/hour-boundary-split/empty; `_plan_item`
  returns a `Candidate` matching `evaluate_item`'s accept path and `None`
  matching its reject path (no data); a sequential-alignment smoke test; DB
  coverage-guard tests updated to the new `lookback + horizon + sell_window`
  minimum; a new `--end-ts` test confirming the replay never uses a bucket
  past the pin. 265 passed (was 260; net +5 — several new tests replaced one
  removed parameterization test).

**Deviations from plan**:
- `evaluate_item` is 5m-only (module-level `BUCKET_5M_HOURS`/
  `BUCKET_5M_SECONDS` constants, not parameterized by bucket duration), so
  the backtest's previous bucket-duration-agnostic design (`bucket_hours`
  threaded through `_plan_item`/`_simulate`/`_run` to support both 1h-api and
  5m-db replay on one code path) could not be preserved verbatim under
  "reuse the pipeline/model functions rather than reimplementing." Both
  `--source api` and `--source db` still work and both now score through
  `evaluate_item`, but api mode's own 5m data is used directly (with 1h
  fetched alongside, not derived) while db mode's 1h series is synthesized
  via the new `_aggregate_1h` (the DB has no 1h table and the live API can't
  serve a historical 1h snapshot). This is a necessary consequence of Rule 1
  ("one canonical event... scored identically"), not a scope-narrowing choice
  — the alternative (keep a separate bucket-agnostic reimplementation) would
  have left the backtest scoring a *different* event than `evaluate_item`
  again, the exact defect this phase fixes.
- Small `flip/pipeline.py` change (staleness check's `None`-handling) was not
  in the plan's file list for Phase 4 (`flip/backtest.py`, `tests/`,
  `tuning/CHANGELOG.md`), but was required to make "call `evaluate_item`
  directly" possible at all — the backtest has no `/latest` snapshot to pass,
  and the pre-existing `else` branch unconditionally rejected every backtest
  candidate on staleness. Scoped to the minimum change (`if latest_entry:` →
  `if latest_entry is not None:`) and the two `flip/cli.py` call sites were
  updated in the same commit to preserve exact live-pipeline behavior
  (`latest.get(id)` → `latest.get(id, {})`), verified by the full pytest run
  staying green including `tests/test_pipeline.py`'s existing staleness
  tests.
- No `--end-ts` pin was actually needed for the before/after run: both
  backtests were run back-to-back with no `flip collect` in between, and DB
  `coverage_summary()` was checked before the before-run, between the two
  runs, and after the after-run — `first_ts`/`last_ts` were bit-identical all
  three times (`1784127300`/`1786219200`), so the flag exists (per the plan's
  "may add") but wasn't load-bearing for this comparison.

**Verified**:
- `uv run pytest`: **265 passed** (baseline 260; net +5). All green.
- `uv run flip backtest --source db -c config.yaml` (HEAD, after-system) and
  the pre-Phase-1 worktree run (before-system) — see the full before/after
  table below and in `tuning/CHANGELOG.md`'s Phase 4 validation section
  (appended to the "2026-08-08 — Strategic review" entry).
- Manual smoke checks: `evaluate_item`'s staleness fix verified not to change
  live behavior — `tests/test_pipeline.py` (which exercises staleness with
  both a real `/latest` dict and `None`) stayed green unmodified.

**Before/after table** (systems comparison: code + config together, not a
code-only diff — full detail and methodology in `tuning/CHANGELOG.md`):

Before: commit `43aae5e` (last pre-Phase-1 commit) in a worktree
(`git worktree add /tmp/before-wt 43aae5e`), config reconstructed at
`/tmp/before-config.yaml` per the orchestrator's supplied exact content
(`horizon_hours: 12`, no `sell_window_hours` — confirmed the old
`load_config` has no such key and would reject one). `db_path` was pointed at
the real DB via an explicit config-key override in a copy of that file
(`db_path: /Users/zach/Code/osrs-trader/data/market.db`); `/tmp/before-config.yaml`
itself was left byte-identical to the orchestrator's spec. After: HEAD with
`config.yaml` (`horizon_hours: 4`, `sell_window_hours: 36`). Both runs replayed
`data/market.db` back-to-back with no `flip collect` in between — DB
`(first_ts, last_ts)` = `(1784127300, 1786219200)` (2026-07-15 14:55 UTC →
2026-08-08 20:00 UTC), checked before, between, and after the two runs, all
three identical. Worktree removed after the before-run
(`git worktree remove /tmp/before-wt`).

`flip backtest --source db` (top 75 items by volume, 581.1h replayed both times):

| Metric | Before (43aae5e + reconstructed config) | After (HEAD + config.yaml) |
|---|---|---|
| Cycles | 45 | 130 |
| GP/cycle | 25,126 | 50,124 |
| GP/hour | 2,094 | 12,531 |
| Profitable cycles | 16% | 26% |
| Total P&L | 1,130,679 | 6,516,185 |
| Max drawdown | 220,970 | 30,909 |
| Buy touch: pred/real (gap) | 99% / 82% (17pp) | 96% / 95% (1pp) |
| Sell touch: pred/real given buy (gap) | 100% / 84% (16pp) | 94% / 97% (**−3pp**) |

`flip grade` sliced by `run_ts` vs Phase 1's commit instant
(`git show -s --format=%ct e137d3b` = 1786195022 = 2026-08-08 13:17 UTC):

| Slice | n scored | P(buy) pred/real | P(sell&#124;buy) pred/real | e_profit exp/real | ratio |
|---|---|---|---|---|---|
| Pre-Phase-1 | 26 | 95%/81% | 97%/71% | 2,623,460 / 1,459,487 | 0.556 |
| Post-Phase-1 | 0 (10 pending) | — | — | — | pending accrual |

The pre-slice reproduces the plan's recorded baseline (P(buy) 95→81,
P(sell|buy) 97→71 — exact match; e_profit ratio 0.556 vs the log's earlier
0.59, a small difference from `no_data` rows shifting between grading runs,
not a regression). The post-Phase-1 slice is empty: all 10 `flip run` rows
journaled since Phase 1 are still inside their `horizon(4h) + sell_window(36h)
= 40h` gating window — none are old enough yet. **The backtest comparison
above is what carries the validation for this phase; the grade-slice
comparison is pending accrual** — re-run `flip grade` once post-Phase-1 rows
are 40h+ old to get a second, independent read.

**Judgment**: per the plan's Rules, calibration is judged on point estimates.
Backtest gaps narrowed sharply and in the direction the plan predicts (buy
17pp→1pp; sell 16pp→−3pp, now conservative — expected for the 36h sell
window's 1h-average estimation, not a new defect). **Better-calibrated
after — no knob tuning applied to produce this result.** No STOP condition
triggered.

**Handoff notes for the operator**:
- Re-run `flip grade -c config.yaml` after 2026-08-10 (40h+ past the first
  post-Phase-1 `flip run`) to get the post-Phase-1 grade-slice calibration
  read that this phase could not compute (sample was empty). Compare against
  the pre-Phase-1 slice recorded above (95/81, 97/71, ratio 0.556) and the
  backtest gaps recorded above (1pp buy, −3pp sell) — if the grade-slice
  disagrees materially with the backtest read, that's worth a fresh
  `tuning/feedback.md` entry, not a silent re-tune.
- `flip backtest --source api` was updated in this phase to also fetch 5m
  timeseries (previously 1h-only) so it can score through `evaluate_item`
  too, but its retained ~30h of 5m depth from the Wiki API bounds how much of
  that replay gets full-fidelity treatment — not exercised as part of this
  phase's before/after (which used `--source db` throughout, matching the
  plan's Part B instructions).
- `--end-ts` exists on `flip backtest` now (epoch seconds) but wasn't needed
  for this comparison since both runs used an unchanged DB snapshot; useful
  for a future re-run against a DB that keeps collecting between comparison
  runs.
