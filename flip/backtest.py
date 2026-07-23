"""Coarse backtest: replay historical buckets in 4h cycles.

Two data sources:
  - "api": the OSRS Wiki's ~2 weeks of 1h buckets, fetched on demand (bucket_hours=1).
  - "db":  our collected 5m buckets from a local MarketStore (bucket_hours=1/12).

Deliberately simpler than the live pipeline (no staleness/divergence checks —
those need /latest which has no history). Its job is to sanity-check calibration:
realized vs predicted fill probability, GP/cycle, and whether the parameter
defaults are in the right neighborhood.
No lookahead within a cycle: levels are fit only on data before the cycle start.

The simulation is bucket-duration agnostic: `bucket_hours` is threaded through
`_plan_item`/`_simulate`/`_run` so that anything counted in buckets (lookback,
horizon, per-bucket volume splits) stays correct at either granularity.
"""

from __future__ import annotations

import asyncio

import httpx
import numpy as np

from .config import Config
from .model import (
    capturable_volume,
    fill_probability,
    ge_tax,
    hampel_mask,
    ou_half_life,
    touch_fraction,
    vw_quantile,
)
from .pipeline import prefilter


def _clean_side(rows, price_key, vol_key, cfg):
    rows = [b for b in rows if b.get(price_key) is not None and (b.get(vol_key) or 0) >= 1]
    p = np.array([b[price_key] for b in rows], dtype=float)
    v = np.array([b[vol_key] for b in rows], dtype=float)
    if len(p):
        mask = hampel_mask(p, window=6, k=cfg.hampel_k)
        p, v = p[mask], v[mask]
    return p, v


def _plan_item(item, hist, cfg, exempt, bucket_hours):
    """Fit levels on `hist` (buckets of `bucket_hours` each) and pick the best q.

    Returns a plan dict or None. Lookback/horizon are expressed as bucket counts
    derived from `bucket_hours`, so touch fractions and flow scale correctly at
    any granularity.
    """
    lookback_buckets = cfg.lookback_hours / bucket_hours
    horizon_buckets = cfg.horizon_hours / bucket_hours
    bid_p, bid_v = _clean_side(hist, "avgLowPrice", "lowPriceVolume", cfg)
    ask_p, ask_v = _clean_side(hist, "avgHighPrice", "highPriceVolume", cfg)
    if (len(bid_p) < lookback_buckets * cfg.min_coverage
            or len(ask_p) < lookback_buckets * cfg.min_coverage):
        return None
    mids = np.array([(b["avgHighPrice"] + b["avgLowPrice"]) / 2 for b in hist
                     if b.get("avgHighPrice") is not None and b.get("avgLowPrice") is not None])
    hl = ou_half_life(mids, bucket_hours)
    if hl is None or hl > cfg.horizon_hours:
        return None

    horizon_frac = cfg.horizon_hours / cfg.lookback_hours
    best = None
    for q in cfg.q_grid:
        buy = int(vw_quantile(bid_p, bid_v, q))
        sell = int(vw_quantile(ask_p, ask_v, 1 - q))
        net = sell - ge_tax(sell, item["id"], cfg.tax_rate, cfg.tax_cap_per_item,
                            cfg.tax_min_price, exempt) - buy
        if net <= 0:
            continue
        p_buy = fill_probability(touch_fraction(bid_p, buy, "buy", lookback_buckets),
                                 horizon_buckets, cfg.rho)
        p_sell = fill_probability(touch_fraction(ask_p, sell, "sell", lookback_buckets),
                                  horizon_buckets, cfg.rho)
        cap = min(capturable_volume(bid_p, bid_v, buy, "buy"),
                  capturable_volume(ask_p, ask_v, sell, "sell"))
        qty = int(min(item["limit"], cfg.participation * cap * horizon_frac))
        ev = net * qty * p_buy * p_sell
        if qty >= 1 and (best is None or ev > best["ev"]):
            best = dict(id=item["id"], name=item["name"], buy=buy, sell=sell, net=net,
                        qty=qty, p_buy=p_buy, p_sell=p_sell, ev=ev)
    if best is None or best["ev"] < cfg.min_profit_per_slot:
        return None
    return best


def _simulate(plan, buy_window, sell_window, cfg, exempt):
    """Simulate one flip: buy offer sits for cycle N, sell offer for cycle N+1
    (the operator returns every `horizon` hours and flips the position then).

    Bucket-duration agnostic: iterates per-bucket instaflow, so splitting an
    hour of volume across 12 5m buckets yields the same total capturable flow.
    """
    bought = 0
    buy_touched = False
    for b in buy_window:
        if b.get("avgLowPrice") is not None and b["avgLowPrice"] <= plan["buy"]:
            buy_touched = True
            avail = int(cfg.participation * (b.get("lowPriceVolume") or 0))
            bought = min(plan["qty"], bought + avail)
            if bought >= plan["qty"]:
                break
    if bought == 0:
        return dict(pnl=0.0, buy_touched=buy_touched, sell_touched=False,
                    bought=0, sold=0)

    tax = ge_tax(plan["sell"], plan["id"], cfg.tax_rate, cfg.tax_cap_per_item,
                 cfg.tax_min_price, exempt)
    sold = 0
    sell_touched = False
    for b in sell_window:
        if b.get("avgHighPrice") is not None and b["avgHighPrice"] >= plan["sell"]:
            sell_touched = True
            avail = int(cfg.participation * (b.get("highPriceVolume") or 0))
            sold += min(bought - sold, avail)
            if sold >= bought:
                break
    pnl = sold * (plan["sell"] - tax - plan["buy"])
    # Unsold inventory: dump at the last instasell price of the sell window
    # (pessimistic-but-honest exit; carrying positions further isn't modeled).
    leftover = bought - sold
    if leftover > 0:
        exit_px = next((b["avgLowPrice"] for b in reversed(sell_window)
                        if b.get("avgLowPrice") is not None), plan["buy"])
        exit_tax = ge_tax(int(exit_px), plan["id"], cfg.tax_rate, cfg.tax_cap_per_item,
                          cfg.tax_min_price, exempt)
        pnl += leftover * (exit_px - exit_tax - plan["buy"])
    return dict(pnl=pnl, buy_touched=True, sell_touched=sell_touched,
                bought=bought, sold=sold)


def _run(series, by_id, cfg, console, bucket_hours, note):
    """Core replay loop, shared by api/db modes. `series` maps item_id -> list of
    ascending bucket dicts (each of `bucket_hours` duration)."""
    exempt = frozenset(cfg.tax_exempt_item_ids)
    horizon_s = int(cfg.horizon_hours * 3600)
    lookback_s = int(cfg.lookback_hours * 3600)
    # Number of buckets per lookback / horizon window (fractional-safe).
    lookback_buckets = cfg.lookback_hours / bucket_hours
    horizon_buckets = cfg.horizon_hours / bucket_hours

    all_ts = sorted({b["timestamp"] for s in series.values() for b in s})
    # Need at least a lookback window + a buy cycle + a sell cycle of buckets.
    if len(all_ts) < lookback_buckets + 2 * horizon_buckets:
        console.print("[red]Not enough history to backtest.[/red]")
        return

    # Cycle starts every `horizon` seconds, beginning one full lookback in.
    first_start = all_ts[0] + lookback_s
    last_start = all_ts[-1] - 2 * horizon_s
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
    for t0 in cycle_starts:
        plans = []
        for item_id, buckets in series.items():
            hist = [b for b in buckets if t0 - lookback_s <= b["timestamp"] < t0]
            buy_win = [b for b in buckets if t0 <= b["timestamp"] < t0 + horizon_s]
            sell_win = [b for b in buckets
                        if t0 + horizon_s <= b["timestamp"] < t0 + 2 * horizon_s]
            if len(hist) < lookback_buckets / 2 or not buy_win or not sell_win:
                continue
            plan = _plan_item(by_id[item_id], hist, cfg, exempt, bucket_hours)
            if plan:
                plan["buy_win"], plan["sell_win"] = buy_win, sell_win
                plans.append(plan)
        plans.sort(key=lambda p: p["ev"], reverse=True)
        budget = cfg.available_gold * (1 - cfg.cash_reserve_frac)
        chosen = []
        for p in plans:
            if len(chosen) >= cfg.n_slots:
                break
            cost = p["buy"] * p["qty"]
            if cost > budget:
                continue
            chosen.append(p)
            budget -= cost
        pnl = 0.0
        for p in chosen:
            r = _simulate(p, p["buy_win"], p["sell_win"], cfg, exempt)
            pnl += r["pnl"]
            pred_pb.append(p["p_buy"]); pred_ps.append(p["p_sell"])
            real_b.append(r["buy_touched"])
            if r["buy_touched"]:
                real_s.append(r["sell_touched"])
            buy_fracs.append(r["bought"] / p["qty"])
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
                      f"   (mean qty filled: {np.mean(buy_fracs):.0%})")
    if real_s:
        console.print(f"Sell touch: predicted {np.mean(pred_ps):.0%}  realized {np.mean(real_s):.0%}"
                      f" given buy"
                      + (f"   (mean qty sold: {np.mean(sell_fracs):.0%})" if sell_fracs else ""))
    console.print(f"[dim]{note}[/dim]")


async def _run_api(cfg: Config, console, top_n: int):
    from .api import ApiClient

    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping, one_hour = await asyncio.gather(api.mapping(client), api.one_hour(client))
        universe = prefilter(mapping, one_hour, cfg)[:top_n]
        console.print(f"[dim]Backtesting {len(universe)} items over the API's 1h history…[/dim]")
        raw = await api.fetch_all_timeseries(
            client, [u["id"] for u in universe], timesteps=("1h",))

    by_id = {u["id"]: u for u in universe}
    series = {item_id: s["1h"] for item_id, s in raw.items()}
    _run(series, by_id, cfg, console, bucket_hours=1.0,
         note="Note: 1h-bucket replay — coarser than the live 5m model; "
              "treat as a calibration check, not a P&L forecast.")


async def _run_db(cfg: Config, console, top_n: int):
    from .store import BUCKET_SECONDS, MarketStore

    bucket_hours = BUCKET_SECONDS / 3600.0
    with MarketStore(cfg.db_path) as store:
        summary = store.coverage_summary()
        if not summary["window_count"] or summary["first_ts"] is None:
            console.print(f"[red]No collected data in {cfg.db_path}. "
                          f"Run `flip collect` first.[/red]")
            return
        first_ts, last_ts = summary["first_ts"], summary["last_ts"]
        span_hours = (last_ts - first_ts) / 3600.0
        # One cycle needs a full lookback plus a buy-and-sell horizon pair.
        needed_hours = cfg.lookback_hours + 2 * cfg.horizon_hours
        if span_hours < needed_hours:
            console.print(
                f"[red]DB coverage too short: {span_hours:.1f}h collected, "
                f"need >= {needed_hours:.1f}h (lookback + 2×horizon).[/red]")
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

    console.print(f"[dim]Backtesting {len(series)} items over {span_hours:.1f}h "
                  f"of collected 5m data…[/dim]")
    _run(series, by_id, cfg, console, bucket_hours=bucket_hours,
         note="Note: 5m-bucket replay from collected data (no staleness/divergence "
              "checks); calibration check, not a P&L forecast.")


async def run_backtest(cfg: Config, console, top_n: int, source: str = "api"):
    if source == "db":
        await _run_db(cfg, console, top_n)
    else:
        await _run_api(cfg, console, top_n)
