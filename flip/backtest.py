"""Backtest: replay historical buckets, scoring/planning identically to the
live pipeline (`evaluate_item`) and simulating the same canonical event the
grader scores: buy fill within the buy window (`horizon_hours`), then sell
fill within `sell_window_hours` AFTER the buy-fill bucket.

Two data sources:
  - "api": the OSRS Wiki's ~2 weeks of 1h buckets, plus its shallow (~30h) 5m
    history, fetched on demand.
  - "db":  our collected 5m buckets from a local MarketStore, with a 1h series
    synthesized by aggregating the 5m data (VWAP per hour) — the DB has no
    native 1h table, and re-fetching "1h as of that historical cycle" from the
    live API isn't possible (the API only serves the current window).

Deliberately simpler than the live pipeline in one respect: no staleness/
divergence checks (those need /latest, which has no history). Everything else
— cleaning, level fitting, the windowed fill estimators, LCB ranking, the
gp/slot-hour score — is the identical `evaluate_item` path `flip run` uses.
Its job is to sanity-check calibration: realized vs predicted fill
probability, GP/cycle, and whether the parameter defaults are in the right
neighborhood.

No lookahead within a cycle: `evaluate_item` fits levels only on data before
the cycle start (`hist`, passed as `now=t0`).
"""

from __future__ import annotations

import asyncio

import httpx
import numpy as np

from .config import Config
from .model import ge_tax
from .pipeline import clean_series, evaluate_item, prefilter

BUCKET_SECONDS_5M = 300
BUCKET_SECONDS_1H = 3600


def _aggregate_1h(series_5m: list[dict]) -> list[dict]:
    """Roll 5m buckets up into 1h buckets (VWAP per side, summed volume).

    Historically faithful synthesis of the "1h series" `evaluate_item` wants,
    built from the same underlying collected data — not a live re-fetch (which
    would return the *current* window, not the historical one)."""
    by_hour: dict[int, list[dict]] = {}
    for b in series_5m:
        hour_ts = b["timestamp"] - (b["timestamp"] % BUCKET_SECONDS_1H)
        by_hour.setdefault(hour_ts, []).append(b)

    def vwap(rows, price_key, vol_key):
        rows = [r for r in rows if r.get(price_key) is not None and (r.get(vol_key) or 0) > 0]
        if not rows:
            return None, 0
        tot_vol = sum(r[vol_key] for r in rows)
        tot_px = sum(r[price_key] * r[vol_key] for r in rows)
        return tot_px / tot_vol, tot_vol

    out = []
    for hour_ts in sorted(by_hour):
        rows = by_hour[hour_ts]
        high, high_vol = vwap(rows, "avgHighPrice", "highPriceVolume")
        low, low_vol = vwap(rows, "avgLowPrice", "lowPriceVolume")
        out.append({
            "timestamp": hour_ts,
            "avgHighPrice": high,
            "avgLowPrice": low,
            "highPriceVolume": high_vol,
            "lowPriceVolume": low_vol,
        })
    return out


def _plan_item(item: dict, hist: list[dict], hist_1h: list[dict], cfg: Config, now: int):
    """Score/plan one item exactly as the live pipeline does: `clean_series` +
    `evaluate_item`. Returns the `Candidate` if it cleared every check
    (`rejected is None`), else `None` — identical accept/reject semantics to
    `flip run`'s shortlist filter."""
    cleaned = clean_series(hist, cfg, now=now)
    cand = evaluate_item(item, cleaned, hist_1h, None, cfg, now=now)
    if cand.rejected is not None:
        return None
    return cand


def _simulate(cand, buy_window: list[dict], sell_window: list[dict], cfg: Config, exempt):
    """Simulate one flip against the canonical sequential event: a buy fill
    somewhere in `buy_window`, then a sell fill somewhere in `sell_window`
    (already sliced to start strictly after the buy-fill bucket and run
    `sell_window_hours` from there — identical to `grade_suggestion`).
    """
    bought = 0
    buy_touch_idx = None
    for i, b in enumerate(buy_window):
        if b.get("avgLowPrice") is not None and b["avgLowPrice"] <= cand.buy_price:
            buy_touch_idx = i
            avail = int(cfg.participation * (b.get("lowPriceVolume") or 0))
            bought = min(cand.qty, bought + avail)
            if bought >= cand.qty:
                break
    if buy_touch_idx is None:
        return dict(pnl=0.0, buy_touched=False, sell_touched=False, bought=0, sold=0)
    if bought == 0:
        # Touched but zero capturable volume that bucket; still a buy touch,
        # no fill — matches the grader's touch-based definition loosely, but
        # without fills there's nothing to sell, so treat as buy-only no fill.
        return dict(pnl=0.0, buy_touched=True, sell_touched=False, bought=0, sold=0)

    tax = ge_tax(cand.sell_price, cand.id, cfg.tax_rate, cfg.tax_cap_per_item,
                 cfg.tax_min_price, exempt)
    sold = 0
    sell_touched = False
    for b in sell_window:
        if b.get("avgHighPrice") is not None and b["avgHighPrice"] >= cand.sell_price:
            sell_touched = True
            avail = int(cfg.participation * (b.get("highPriceVolume") or 0))
            sold += min(bought - sold, avail)
            if sold >= bought:
                break
    pnl = sold * (cand.sell_price - tax - cand.buy_price)
    # Unsold inventory: dump at the last instasell price of the sell window
    # (pessimistic-but-honest exit; carrying positions further isn't modeled).
    leftover = bought - sold
    if leftover > 0:
        exit_px = next((b["avgLowPrice"] for b in reversed(sell_window)
                        if b.get("avgLowPrice") is not None), cand.buy_price)
        exit_tax = ge_tax(int(exit_px), cand.id, cfg.tax_rate, cfg.tax_cap_per_item,
                          cfg.tax_min_price, exempt)
        pnl += leftover * (exit_px - exit_tax - cand.buy_price)
    return dict(pnl=pnl, buy_touched=True, sell_touched=sell_touched,
                bought=bought, sold=sold)


def _run(series, series_1h_by_id, by_id, cfg, console, end_ts=None, note="", trace=False):
    """Core replay loop, shared by api/db modes.

    `series` maps item_id -> ascending 5m bucket dicts; `series_1h_by_id` maps
    item_id -> ascending 1h bucket dicts (real for api mode, aggregated from
    the 5m series for db mode). Cycles start every `horizon_hours` (the buy/
    revisit cadence); each needs a full lookback behind it and a buy window
    plus the row's own `sell_window_hours` ahead of it — the same two-window
    canonical event `grade_suggestion` scores.

    `trace`: output-only. When set, prints one line per chosen cycle
    candidate (cycle ts, item, buy/sell prices, bought/sold, pnl) as it is
    computed. Does not alter any value fed into the aggregate stats below.
    """
    exempt = frozenset(cfg.tax_exempt_item_ids)
    horizon_s = int(cfg.horizon_hours * 3600)
    lookback_s = int(cfg.lookback_hours * 3600)
    sell_window_s = int(cfg.sell_window_hours * 3600)

    all_ts = sorted({b["timestamp"] for s in series.values() for b in s})
    if end_ts is not None:
        all_ts = [t for t in all_ts if t <= end_ts]
    if not all_ts:
        console.print("[red]Not enough history to backtest.[/red]")
        return

    # Need a full lookback, then a buy window, then a full sell window.
    needed_s = lookback_s + horizon_s + sell_window_s
    first_start = all_ts[0] + lookback_s
    last_start = all_ts[-1] - horizon_s - sell_window_s
    if last_start < first_start:
        console.print(
            f"[red]Not enough history to backtest: have {(all_ts[-1] - all_ts[0]) / 3600:.1f}h, "
            f"need >= {needed_s / 3600:.1f}h (lookback + horizon + sell_window).[/red]")
        return

    cycle_starts = []
    t = first_start
    while t <= last_start:
        cycle_starts.append(t)
        t += horizon_s
    if not cycle_starts:
        console.print("[red]Not enough history to backtest.[/red]")
        return

    cycle_pnls, pred_pb, pred_ps, real_b, real_s = [], [], [], [], []
    buy_fracs, sell_fracs = [], []
    max_window_ts = 0
    for t0 in cycle_starts:
        plans = []
        for item_id, buckets in series.items():
            hist = [b for b in buckets if t0 - lookback_s <= b["timestamp"] < t0]
            buy_win = [b for b in buckets if t0 <= b["timestamp"] < t0 + horizon_s]
            if len(hist) < 1 or not buy_win:
                continue
            hist_1h = [b for b in series_1h_by_id.get(item_id, []) if b["timestamp"] < t0]
            cand = _plan_item(by_id[item_id], hist, hist_1h, cfg, now=t0)
            if cand is None:
                continue
            plans.append((cand, buy_win, buckets))
        plans.sort(key=lambda p: p[0].score, reverse=True)
        budget = cfg.available_gold * (1 - cfg.cash_reserve_frac)
        chosen = []
        for cand, buy_win, buckets in plans:
            if len(chosen) >= cfg.n_slots:
                break
            cost = cand.buy_price * cand.qty
            if cost > budget:
                continue
            chosen.append((cand, buy_win, buckets))
            budget -= cost
        pnl = 0.0
        for cand, buy_win, buckets in chosen:
            # The sell window is sliced dynamically starting strictly after
            # the buy-fill bucket, running the row's own sell_window_hours —
            # not a second fixed-length horizon block. This mirrors
            # grade_suggestion's `(buy_touch, buy_touch + sell_window]`.
            buy_touch = next(
                (b for b in buy_win if b.get("avgLowPrice") is not None
                 and b["avgLowPrice"] <= cand.buy_price), None)
            if buy_touch is None:
                r = dict(pnl=0.0, buy_touched=False, sell_touched=False, bought=0, sold=0)
            else:
                sell_end = buy_touch["timestamp"] + sell_window_s
                sell_win = [b for b in buckets
                            if buy_touch["timestamp"] < b["timestamp"] <= sell_end]
                r = _simulate(cand, buy_win, sell_win, cfg, exempt)
                if sell_win:
                    max_window_ts = max(max_window_ts, sell_win[-1]["timestamp"])
            if trace:
                console.print(
                    f"[dim]trace[/dim] cycle={t0} item={cand.id}:{cand.name} "
                    f"buy={cand.buy_price} sell={cand.sell_price} "
                    f"bought={r['bought']} sold={r['sold']} pnl={r['pnl']:.0f}"
                )
            pnl += r["pnl"]
            max_window_ts = max(max_window_ts, buy_win[-1]["timestamp"] if buy_win else t0)
            pred_pb.append(cand.p_fill_buy); pred_ps.append(cand.p_fill_sell)
            real_b.append(r["buy_touched"])
            if r["buy_touched"]:
                real_s.append(r["sell_touched"])
            if cand.qty:
                buy_fracs.append(r["bought"] / cand.qty)
            if r["bought"]:
                sell_fracs.append(r["sold"] / r["bought"])
        cycle_pnls.append(pnl)

    if not cycle_pnls:
        console.print("[red]No cycles produced any trades.[/red]")
        return
    pnls = np.array(cycle_pnls)
    cum = np.cumsum(pnls)
    drawdown = float(np.max(np.maximum.accumulate(cum) - cum))
    console.print(f"Cycles: {len(pnls)}   GP/cycle: {pnls.mean():,.0f}   "
                  f"GP/hour: {pnls.mean() / cfg.horizon_hours:,.0f}")
    console.print(f"Profitable cycles: {np.mean(pnls > 0):.0%}   "
                  f"Total: {pnls.sum():,.0f}   Max drawdown: {drawdown:,.0f}")
    if real_b:
        console.print(f"Buy touch:  predicted {np.mean(pred_pb):.0%}  realized {np.mean(real_b):.0%}"
                      + (f"   (mean qty filled: {np.mean(buy_fracs):.0%})" if buy_fracs else ""))
    if real_s:
        console.print(f"Sell touch: predicted {np.mean(pred_ps):.0%}  realized {np.mean(real_s):.0%}"
                      f" given buy"
                      + (f"   (mean qty sold: {np.mean(sell_fracs):.0%})" if sell_fracs else ""))
    console.print(f"[dim]Max window ts reached: {max_window_ts}[/dim]")
    console.print(f"[dim]{note}[/dim]")


async def _run_api(cfg: Config, console, top_n: int, end_ts: int | None, trace: bool = False):
    from .api import ApiClient

    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping, one_hour = await asyncio.gather(api.mapping(client), api.one_hour(client))
        universe = prefilter(mapping, one_hour, cfg)[:top_n]
        console.print(f"[dim]Backtesting {len(universe)} items over the API's 1h history "
                      f"(and shallow 5m history) …[/dim]")
        raw = await api.fetch_all_timeseries(
            client, [u["id"] for u in universe], timesteps=("5m", "1h"))

    by_id = {u["id"]: u for u in universe}
    series = {item_id: s["5m"] for item_id, s in raw.items()}
    series_1h = {item_id: s["1h"] for item_id, s in raw.items()}
    _run(series, series_1h, by_id, cfg, console, end_ts=end_ts,
         note="Note: replay over the API's shallow (~30h) 5m history plus ~2 weeks of "
              "1h history for the round-trip/OU fallback — a calibration check, not a "
              "P&L forecast.",
         trace=trace)


async def _run_db(cfg: Config, console, top_n: int, end_ts: int | None, trace: bool = False):
    from .store import BUCKET_SECONDS, MarketStore

    with MarketStore(cfg.db_path) as store:
        summary = store.coverage_summary()
        if not summary["window_count"] or summary["first_ts"] is None:
            console.print(f"[red]No collected data in {cfg.db_path}. "
                          f"Run `flip collect` first.[/red]")
            return
        first_ts = summary["first_ts"]
        last_ts = min(summary["last_ts"], end_ts) if end_ts is not None else summary["last_ts"]
        span_hours = (last_ts - first_ts) / 3600.0
        # One cycle needs a full lookback plus a buy window plus a sell window.
        needed_hours = cfg.lookback_hours + cfg.horizon_hours + cfg.sell_window_hours
        if span_hours < needed_hours:
            console.print(
                f"[red]DB coverage too short: {span_hours:.1f}h collected, "
                f"need >= {needed_hours:.1f}h (lookback + horizon + sell_window).[/red]")
            return

        item_ids = store.top_items_by_volume(first_ts, last_ts, top_n)
        if not item_ids:
            console.print("[red]No items with volume in the collected range.[/red]")
            return
        series = store.load_all_series(item_ids=item_ids, start_ts=first_ts, end_ts=last_ts)

    # Only network call: /mapping (cached 3 days) for names/limits.
    from .api import ApiClient

    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping = await api.mapping(client)
    map_by_id = {m["id"]: m for m in mapping}

    by_id = {}
    for item_id in list(series):
        m = map_by_id.get(item_id)
        if not m or not m.get("limit"):
            series.pop(item_id, None)
            continue
        by_id[item_id] = m

    if not series:
        console.print("[red]None of the top DB items are flippable (no buy limit).[/red]")
        return

    # No native 1h table in the DB; synthesize by aggregating the collected 5m
    # data (VWAP per hour) — historically faithful, unlike a live /timeseries
    # re-fetch which would return the *current* window, not the past one.
    series_1h = {item_id: _aggregate_1h(buckets) for item_id, buckets in series.items()}

    console.print(f"[dim]Backtesting {len(series)} items over {span_hours:.1f}h "
                  f"of collected 5m data…[/dim]")
    _run(series, series_1h, by_id, cfg, console, end_ts=end_ts,
         note="Note: 5m-bucket replay from collected data (no staleness/divergence "
              "checks); 1h series synthesized from the same 5m data. Calibration "
              "check, not a P&L forecast.",
         trace=trace)


async def run_backtest(cfg: Config, console, top_n: int, source: str = "api",
                       end_ts: int | None = None, trace: bool = False):
    if source == "db":
        await _run_db(cfg, console, top_n, end_ts, trace=trace)
    else:
        await _run_api(cfg, console, top_n, end_ts, trace=trace)
