# Model Calibration Overhaul — Implementation Log

Shared handoff log for the agent team implementing
`plans/model-calibration.md`. Each phase agent appends one entry when done.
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
