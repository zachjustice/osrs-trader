"""Grade past `flip run` suggestions against collected 5m market data.

For each journaled suggestion whose horizon has fully elapsed, replay the
collected 5-minute buckets over [run_ts, run_ts + horizon] and ask the same
question the fill model tried to predict: would a passive buy at `buy_price`
have been hit, and after that, would a passive sell at `sell_price` have been
hit? Aggregates give a calibration read (predicted vs realized fill rates,
expected vs realized profit) that `/tune` uses as objective evidence.
"""

from __future__ import annotations

import time
from dataclasses import dataclass

from .config import Config
from .store import BUCKET_SECONDS, MarketStore


@dataclass
class GradedSuggestion:
    sug: dict
    status: str            # "filled" | "buy_only" | "no_fill" | "no_data"
    buy_touch_ts: int | None = None
    sell_touch_ts: int | None = None
    realized_profit: float = 0.0   # gp; buy_only uses end-of-horizon exit mark
    coverage: float = 0.0          # fraction of horizon buckets present in DB


def _post_tax_exit(sug: dict, exit_price: float, cfg: Config) -> float:
    """Approximate per-unit pnl of exiting at exit_price (simple tax model)."""
    tax = 0.0 if exit_price < cfg.tax_min_price else min(
        exit_price * cfg.tax_rate, cfg.tax_cap_per_item)
    return exit_price - tax - sug["buy_price"]


def grade_suggestion(sug: dict, series: list[dict], cfg: Config) -> GradedSuggestion:
    """Score one suggestion against its item's 5m series — the canonical event.

    Buy touch is searched in the buy window `[run_ts, run_ts + horizon]`; the
    sell touch in `(buy_touch, buy_touch + horizon]`, which may extend past
    `run_ts + horizon` (so the sell always gets a full window, matching the
    model's `round_trip_fraction`). Coverage is measured over the span actually
    searched.
    """
    horizon_s = int(sug["horizon_hours"] * 3600)
    start = sug["run_ts"]
    buy_end = start + horizon_s

    # Buy touch inside the buy window.
    buy_window = [b for b in series if start <= b["timestamp"] <= buy_end]
    if not buy_window:
        return GradedSuggestion(sug, "no_data", coverage=0.0)

    buy_touch = next(
        (b for b in buy_window
         if b["avgLowPrice"] is not None and b["lowPriceVolume"] > 0
         and b["avgLowPrice"] <= sug["buy_price"]),
        None,
    )
    if buy_touch is None:
        # Searched span is the buy window only.
        expected = max(1, (buy_end - start) // BUCKET_SECONDS)
        return GradedSuggestion(sug, "no_fill", coverage=len(buy_window) / expected)

    # Sell touch in a full horizon after the buy fill — may run past buy_end.
    sell_end = buy_touch["timestamp"] + horizon_s
    searched = [b for b in series if start <= b["timestamp"] <= sell_end]
    expected = max(1, (sell_end - start) // BUCKET_SECONDS)
    coverage = len(searched) / expected

    sell_touch = next(
        (b for b in series
         if buy_touch["timestamp"] < b["timestamp"] <= sell_end
         and b["avgHighPrice"] is not None and b["highPriceVolume"] > 0
         and b["avgHighPrice"] >= sug["sell_price"]),
        None,
    )
    if sell_touch is not None:
        return GradedSuggestion(
            sug, "filled",
            buy_touch_ts=buy_touch["timestamp"],
            sell_touch_ts=sell_touch["timestamp"],
            realized_profit=sug["net_unit"] * sug["qty"],
            coverage=coverage,
        )

    # Buy filled, sell didn't: mark the stuck position to the last observed
    # ask-side print in the searched span (approximate exit, not a realized trade).
    last_ask = next(
        (b["avgHighPrice"] for b in reversed(searched) if b["avgHighPrice"] is not None),
        None,
    )
    mark = (_post_tax_exit(sug, last_ask, cfg) * sug["qty"]) if last_ask else 0.0
    return GradedSuggestion(
        sug, "buy_only",
        buy_touch_ts=buy_touch["timestamp"],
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

    A suggestion is gradeable once `run_ts + 2 × horizon` has elapsed — the buy
    may fill anywhere in the buy window and the sell then gets a full horizon
    after that, so the worst-case searched span is two horizons. Suggestions
    whose DB coverage over the searched span is below `min_coverage` come back
    with status "no_data" rather than being scored on holes.
    """
    now = now if now is not None else time.time()
    with MarketStore(cfg.db_path) as store:
        start_ts = int(now - since_hours * 3600) if since_hours else None
        sugs = store.load_suggestions(start_ts=start_ts)
        pending = [s for s in sugs
                   if s["run_ts"] + 2 * s["horizon_hours"] * 3600 > now]
        ready = [s for s in sugs
                 if s["run_ts"] + 2 * s["horizon_hours"] * 3600 <= now]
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


def calibration_summary(graded: list[GradedSuggestion]) -> dict:
    """Predicted vs realized fill rates and profit over scored suggestions."""
    scored = [g for g in graded if g.status != "no_data"]
    n = len(scored)
    if n == 0:
        return {"n": 0}
    buy_filled = [g for g in scored if g.status in ("filled", "buy_only")]
    round_trips = [g for g in scored if g.status == "filled"]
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
    }
