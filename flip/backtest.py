"""Backtest: replay historical buckets, scoring/planning identically to the
live pipeline (`evaluate()`) and simulating fills with `simulate_flip` — the
SAME canonical-event function grade.py and the live `flip run` q-grid pricing
call (Rule 2: one fill walker, ever). Each cycle picks candidates via
`evaluate()`, then calls `simulate_flip(qty=...)` ONCE per chosen candidate;
the quantity fill lives INSIDE `simulate_flip`, not in a backtest-local bucket
walker. The backtest applies `tax.py` P&L to the returned trajectory and marks
unsold leftovers at `Outcome.exit_bid`.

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
gp/slot-hour score — is the identical `evaluate()` path `flip run` uses.
Its job is to sanity-check calibration: realized vs predicted fill
probability, GP/cycle, and whether the parameter defaults are in the right
neighborhood.

No lookahead within a cycle: `evaluate()` fits levels only on data before the
cycle start (`now=t0`), and `simulate_flip` only walks buckets strictly after
`t0` (its own windowing).

Divergence #2 (plans/rewrite.md): backtest fills gain the volume >= 1 gate —
`simulate_flip` requires vol >= 1 on a touch (Rule 3), where main's `_simulate`
checked price only.
"""

from __future__ import annotations

import asyncio

import httpx
import numpy as np

from .config import Config
from .estimators import REPLAY_FILL_RATE, simulate_flip
from .evaluate import LOOKBACK_HOURS, ItemMeta, evaluate, prefilter
from .series import MarketSeries, _vwap_hour
from .tax import ge_tax

BUCKET_SECONDS_5M = 300
BUCKET_SECONDS_1H = 3600


def _aggregate_1h(series_5m: list[dict]) -> list[dict]:
    """Roll 5m buckets up into 1h buckets (VWAP per side, summed volume).

    Historically faithful synthesis of the "1h series" `evaluate()` wants,
    built from the same underlying collected data — not a live re-fetch (which
    would return the *current* window, not the historical one). Used only for
    the api-mode 1h series shape; db mode builds `MarketSeries.to_1h()`
    directly from the dense grid."""
    by_hour: dict[int, list[dict]] = {}
    for b in series_5m:
        hour_ts = b["timestamp"] - (b["timestamp"] % BUCKET_SECONDS_1H)
        by_hour.setdefault(hour_ts, []).append(b)

    def vwap(rows, price_key, vol_key):
        priced = [r for r in rows if r.get(price_key) is not None]
        prices = [r[price_key] for r in priced]
        vols = [(r.get(vol_key) or 0) for r in priced]
        # "drop" a volume-less hour (returns None) — the backtest's historical
        # behaviour; the shared kernel single-sources the VWAP arithmetic (#6).
        return _vwap_hour(prices, vols, zero_vol="drop")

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


def _apply_pnl(item_id: int, buy_price: int, sell_price: int, outcome):
    """Turn one simulate_flip Outcome (with qty) into realized P&L: taxed sale
    proceeds on `sold` units, leftover `bought - sold` marked to `exit_bid`
    (also taxed) — the backtest's only P&L arithmetic, all via `tax.py`."""
    bought, sold = outcome.bought, outcome.sold
    if bought == 0:
        return 0.0
    tax = ge_tax(sell_price, item_id)
    pnl = sold * (sell_price - tax - buy_price)
    leftover = bought - sold
    if leftover > 0 and outcome.exit_bid is not None:
        exit_px = outcome.exit_bid
        exit_tax = ge_tax(int(exit_px), item_id)
        pnl += leftover * (exit_px - exit_tax - buy_price)
    return pnl


def _run(series, series_1h_by_id, by_id, cfg, console, end_ts=None, note="", trace=False):
    """Core replay loop, shared by api/db modes.

    `series` maps item_id -> ascending 5m bucket dicts; `series_1h_by_id` maps
    item_id -> ascending 1h bucket dicts (real for api mode, aggregated from
    the 5m series for db mode). Cycles start every `horizon_hours` (the buy/
    revisit cadence); each needs a full lookback behind it and a buy window
    plus the row's own `sell_window_hours` ahead of it — the same two-window
    canonical event `simulate_flip` scores.

    `trace`: output-only. When set, prints one line per chosen cycle
    candidate (cycle ts, item, buy/sell prices, bought/sold, pnl) as it is
    computed. Does not alter any value fed into the aggregate stats below.
    """
    horizon_s = int(cfg.horizon_hours * 3600)
    lookback_s = int(LOOKBACK_HOURS * 3600)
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
        plans = []  # (Evaluation, item_id, buckets)
        for item_id, buckets in series.items():
            hist = [b for b in buckets if t0 - lookback_s <= b["timestamp"] < t0]
            buy_win = [b for b in buckets if t0 <= b["timestamp"] < t0 + horizon_s]
            if len(hist) < 1 or not buy_win:
                continue
            hist_1h = [b for b in series_1h_by_id.get(item_id, []) if b["timestamp"] < t0]
            item = by_id[item_id]
            meta = ItemMeta(id=item["id"], name=item["name"],
                            limit=item.get("limit") or 0,
                            members=bool(item.get("members", False)))
            # s5m spans hist (the lookback window) so evaluate()'s own
            # lookback-slice inside is a no-op; using the item's own observed
            # extent (Rule: MarketSeries grid is per-item, never global). s1h
            # is the REAL fetched 1h series (api mode) or the VWAP-aggregated
            # 5m data (db mode) — never s5m.to_1h() here, which would only see
            # the lookback window, not the api's longer 1h history.
            s5m = MarketSeries.from_db(hist, hist[0]["timestamp"], hist[-1]["timestamp"],
                                       BUCKET_SECONDS_5M)
            if hist_1h:
                s1h = MarketSeries.from_db(hist_1h, hist_1h[0]["timestamp"],
                                           hist_1h[-1]["timestamp"], BUCKET_SECONDS_1H)
            else:
                s1h = s5m.to_1h()
            ev = evaluate(meta, s5m, s1h, None, cfg, now=t0)
            if ev.rejected is not None or ev.best is None:
                continue
            plans.append((ev, item_id, buckets))

        # Per-cycle selection = main's backtest budget loop EXACTLY, NOT
        # evaluate.allocate(). allocate() is the LIVE `flip run` browse
        # leaderboard: it sizes every row against the FULL gold independently (no
        # cross-item deduction, no n_slots cap) and ranks by achievable
        # gp/slot-hr — deliberately NOT a realistic joint deployment, so it is
        # wrong for a P&L replay. Main's backtest iterated `plans` in
        # series.items() order (NO score sort), capped at n_slots, and SKIPPED
        # any item whose full cost exceeded the REMAINING budget (a real joint
        # deployment; NO qty scaling). Reference: 839c95f:flip/backtest.py
        # (`budget = available_gold; ... if cost > budget: continue`). We keep
        # that loop here; allocate() serves the live shortlist only.
        budget = cfg.available_gold
        chosen = []  # (quote, item_id, buckets)
        for ev, item_id, buckets in plans:
            if len(chosen) >= cfg.n_slots:
                break
            quote = ev.best
            cost = quote.buy * quote.qty
            if cost > budget:
                continue  # skip the over-budget item; keep scanning (no scaling)
            chosen.append((quote, item_id, buckets))
            budget -= cost

        pnl = 0.0
        for quote, item_id, buckets in chosen:
            # Simulate the ENTIRE canonical event (buy fill + sell fill) in
            # ONE simulate_flip call against a dense series covering the buy
            # window and (generously) the sell window — Rule 2, no
            # backtest-local bucket walking.
            span_end = t0 + horizon_s + sell_window_s
            span_rows = [b for b in buckets if t0 <= b["timestamp"] <= span_end]
            if not span_rows:
                continue
            s_event = MarketSeries.from_db(span_rows, t0, span_end, BUCKET_SECONDS_5M)
            outcome = simulate_flip(
                s_event, quote.buy, quote.sell, t0,
                buy_window_h=cfg.horizon_hours, sell_window_h=cfg.sell_window_hours,
                qty=quote.qty, participation=REPLAY_FILL_RATE)
            r_pnl = _apply_pnl(item_id, quote.buy, quote.sell, outcome)
            r_bought, r_sold = outcome.bought, outcome.sold
            buy_touched = outcome.buy_touch_ts is not None
            sell_touched = outcome.sell_touch_ts is not None

            if trace:
                item = by_id[item_id]
                console.print(
                    f"[dim]trace[/dim] cycle={t0} item={item_id}:{item['name']} "
                    f"buy={quote.buy} sell={quote.sell} "
                    f"bought={r_bought} sold={r_sold} pnl={r_pnl:.0f}"
                )
            pnl += r_pnl
            if span_rows:
                max_window_ts = max(max_window_ts, span_rows[-1]["timestamp"])
            pred_pb.append(quote.p_buy.p); pred_ps.append(quote.rt.est.p)
            real_b.append(buy_touched)
            if buy_touched:
                real_s.append(sell_touched)
            if quote.qty:
                buy_fracs.append(r_bought / quote.qty)
            if r_bought:
                sell_fracs.append(r_sold / r_bought)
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
    from .store import MarketStore

    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping, one_hour = await asyncio.gather(api.mapping(client), api.one_hour(client))
        # Same multi-hour persistence prefilter as `flip run` (Change 1): the
        # window of recent market.db hours selects the replay universe, with the
        # live /1h gate as the thin-history fallback.
        with MarketStore(cfg.db_path) as store:
            universe = prefilter(mapping, one_hour, cfg, store=store)[:top_n]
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
    from .store import MarketStore

    with MarketStore(cfg.db_path) as store:
        summary = store.derived_coverage_summary()
        if not summary["window_count"] or summary["first_ts"] is None:
            console.print(f"[red]No collected data in {cfg.db_path}. "
                          f"Run `flip collect` first.[/red]")
            return
        first_ts = summary["first_ts"]
        last_ts = min(summary["last_ts"], end_ts) if end_ts is not None else summary["last_ts"]
        span_hours = (last_ts - first_ts) / 3600.0
        # One cycle needs a full lookback plus a buy window plus a sell window.
        needed_hours = LOOKBACK_HOURS + cfg.horizon_hours + cfg.sell_window_hours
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
