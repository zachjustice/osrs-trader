"""Grade past `flip run` suggestions against collected 5m market data.

For each journaled suggestion whose horizon + sell window has fully elapsed,
call `simulate_flip` — the SAME canonical-event function `evaluate()`/
`backtest.py` use (Rule 2) — at `t0 = run_id` (the run's timestamp) against a
`MarketSeries.from_db` built from the rows over
`[run_id, run_id + buy_window + sell_window]`. Aggregates give a calibration
read (predicted vs realized fill rates, expected vs realized profit) that
`/tune` uses as objective evidence, grouped by `runs.semantics` (Definitions,
plans/rewrite.md) so strata whose journaled column *meaning* differs are never
averaged together.

Reads suggestions from `journal.db` (via `flip.journal`), not the market
store's old `suggestions` table (Phase 3 moved the journal there).
"""

from __future__ import annotations

import time
from dataclasses import dataclass

from .config import Config
from .estimators import PARTICIPATION, simulate_flip
from .journal import Journal
from .series import MarketSeries
from .store import BUCKET_SECONDS, MarketStore
from .tax import ge_tax


@dataclass
class GradedSuggestion:
    sug: dict
    status: str            # "filled" | "buy_only" | "no_fill" | "no_data"
    buy_touch_ts: int | None = None
    sell_touch_ts: int | None = None
    realized_profit: float = 0.0   # gp; buy_only uses end-of-horizon exit mark
    coverage: float = 0.0          # fraction of the searched span present in DB


def _sell_window_hours(sug: dict) -> float:
    """The sell window this row was scored under. Pre-Phase-3 rows have no
    stored `sell_window_hours` (NULL/absent) -> fall back to horizon_hours (the
    semantics those rows were journaled under)."""
    sw = sug.get("sell_window_hours")
    return float(sw) if sw is not None else float(sug["horizon_hours"])


def _post_tax_exit(sug: dict, exit_price: float, cfg: Config) -> float:
    """Per-unit pnl of exiting at exit_price, via the real tax.py (WITH
    exemptions) -- divergence #4: main's `_post_tax_exit` ignored exemptions,
    a bug fixed here by routing through the same `ge_tax` grade/backtest/run
    all use."""
    tax = ge_tax(int(exit_price), sug["item_id"], cfg.tax_rate, cfg.tax_cap_per_item,
                 cfg.tax_min_price, frozenset(cfg.tax_exempt_item_ids))
    return exit_price - tax - sug["buy_price"]


def grade_suggestion(sug: dict, series_rows: list[dict], cfg: Config) -> GradedSuggestion:
    """Score one suggestion against its item's 5m series via `simulate_flip` —
    the canonical event (Rule 2), the SAME function `evaluate()`/backtest call.

    `series_rows` are `MarketStore.load_item_series`-shaped rows spanning at
    least `[run_id, run_id + buy_window + sell_window]`; a shorter/empty span
    still works (`MarketSeries.from_db` builds whatever grid the rows cover;
    `simulate_flip`'s censoring naturally reports "no data" via `n_present`).
    """
    run_ts = int(sug["run_ts"])
    buy_window_h = float(sug["horizon_hours"])
    sell_window_h = _sell_window_hours(sug)

    if not series_rows:
        return GradedSuggestion(sug, "no_data", coverage=0.0)

    start = min(run_ts, series_rows[0]["timestamp"])
    end = max(run_ts + int((buy_window_h + sell_window_h) * 3600),
              series_rows[-1]["timestamp"])
    s = MarketSeries.from_db(series_rows, start, end, BUCKET_SECONDS)

    outcome = simulate_flip(s, sug["buy_price"], sug["sell_price"], run_ts,
                            buy_window_h=buy_window_h, sell_window_h=sell_window_h,
                            qty=None, participation=PARTICIPATION)

    coverage = (outcome.n_present / outcome.n_expected
                if outcome.n_expected > 0 else 0.0)

    if outcome.buy_touch_ts is None:
        return GradedSuggestion(sug, "no_fill", coverage=coverage)

    if outcome.sell_touch_ts is not None:
        return GradedSuggestion(
            sug, "filled",
            buy_touch_ts=outcome.buy_touch_ts,
            sell_touch_ts=outcome.sell_touch_ts,
            realized_profit=sug["net_unit"] * sug["qty"],
            coverage=coverage,
        )

    # Buy filled, sell didn't: mark the stuck position to the last observed
    # raw bid in the sell window (approximate exit, not a realized trade),
    # via the REAL tax.py (divergence #4 -- fixes main's exemption-blind mark).
    mark = ((_post_tax_exit(sug, outcome.exit_bid, cfg) * sug["qty"])
            if outcome.exit_bid is not None else 0.0)
    return GradedSuggestion(
        sug, "buy_only",
        buy_touch_ts=outcome.buy_touch_ts,
        realized_profit=mark,
        coverage=coverage,
    )


def grade_all(
    cfg: Config,
    since_hours: float | None = None,
    now: float | None = None,
    min_coverage: float = 0.5,
) -> tuple[list[GradedSuggestion], list[dict]]:
    """Grade every gradeable suggestion; return (graded, skipped_pending).

    A suggestion is gradeable once `run_id + horizon + sell_window` has
    elapsed -- the buy may fill anywhere in the buy window and the sell then
    gets a full sell window after that, so the worst-case searched span is
    `horizon + sell_window`. Suggestions whose DB coverage over the searched
    span is below `min_coverage` come back with status "no_data" rather than
    being scored on holes.
    """
    now = now if now is not None else time.time()

    def _ready_ts(s: dict) -> float:
        return s["run_ts"] + (s["horizon_hours"] + _sell_window_hours(s)) * 3600

    with Journal(cfg.journal_path) as journal:
        start_run_id = int(now - since_hours * 3600) if since_hours else None
        rows = journal.load_suggestions(start_run_id=start_run_id)
        # journal.py's `suggestions` rows key the run timestamp as `run_id`;
        # grade.py (and the calibration/CSV rendering) keeps the `run_ts` name
        # its own logic and the CLI table use throughout.
        sugs = [{**r, "run_ts": r["run_id"]} for r in rows]

    pending = [s for s in sugs if _ready_ts(s) > now]
    ready = [s for s in sugs if _ready_ts(s) <= now]

    with MarketStore(cfg.db_path) as store:
        series_by_item = store.load_all_series(
            item_ids=sorted({s["item_id"] for s in ready}),
            start_ts=min((s["run_ts"] for s in ready), default=None),
        ) if ready else {}

    graded = []
    for s in ready:
        g = grade_suggestion(s, series_by_item.get(s["item_id"], []), cfg)
        if g.status != "no_data" and g.coverage < min_coverage:
            g = GradedSuggestion(s, "no_data", coverage=g.coverage)
        graded.append(g)
    return graded, pending


def _median(xs: list[float]) -> float | None:
    if not xs:
        return None
    s = sorted(xs)
    m = len(s) // 2
    return s[m] if len(s) % 2 else (s[m - 1] + s[m]) / 2


def calibration_summary(graded: list[GradedSuggestion]) -> dict:
    """Predicted vs realized fill rates, profit, and hold over scored
    suggestions. Callers slice `graded` by `runs.semantics` BEFORE calling
    this (Definitions, plans/rewrite.md) -- this function itself is
    semantics-agnostic, just an aggregate over whatever list it's given."""
    scored = [g for g in graded if g.status != "no_data"]
    n = len(scored)
    if n == 0:
        return {"n": 0}
    buy_filled = [g for g in scored if g.status in ("filled", "buy_only")]
    round_trips = [g for g in scored if g.status == "filled"]
    # Realized hold (buy-touch -> sell-touch, hours) over completed round trips
    # vs the journaled prediction; both medians over the same set of filled rows.
    realized_holds = [
        (g.sell_touch_ts - g.buy_touch_ts) / 3600.0
        for g in round_trips
        if g.buy_touch_ts is not None and g.sell_touch_ts is not None
    ]
    predicted_holds = [
        g.sug["expected_hold_h"] for g in round_trips
        if g.sug.get("expected_hold_h") is not None
    ]
    return {
        "n": n,
        "no_data": len(graded) - n,
        "pred_p_buy": sum(g.sug["p_buy"] for g in scored) / n,
        "real_p_buy": len(buy_filled) / n,
        # Sell calibration is conditional on the buy having filled, matching
        # how P(sell) is consumed in E[profit].
        "pred_p_sell": (sum(g.sug["p_sell"] for g in buy_filled) / len(buy_filled))
        if buy_filled else 0.0,
        "real_p_sell": (len(round_trips) / len(buy_filled)) if buy_filled else 0.0,
        "expected_profit": sum(g.sug["e_profit"] for g in scored),
        "realized_profit": sum(g.realized_profit for g in scored),
        "pred_hold_h": _median(predicted_holds),
        "real_hold_h": _median(realized_holds),
    }


def calibration_by_semantics(graded: list[GradedSuggestion], cfg: Config) -> dict[int, dict]:
    """Calibration summaries grouped by `runs.semantics` (Definitions). Reads
    `runs.semantics` from journal.db keyed by `run_ts`/`run_id`, so a grade
    call over multiple strata (e.g. semantics 1, 3, 4 in the live journal)
    never blends rows whose journaled columns mean different things."""
    with Journal(cfg.journal_path) as journal:
        run_semantics = {r["run_id"]: r["semantics"] for r in journal.all_runs()}
    by_sem: dict[int, list[GradedSuggestion]] = {}
    for g in graded:
        sem = run_semantics.get(int(g.sug["run_ts"]))
        if sem is None:
            continue
        by_sem.setdefault(sem, []).append(g)
    return {sem: calibration_summary(rows) for sem, rows in by_sem.items()}
