"""CLI: `flip run`, `flip explain <item>`, `flip collect`, `flip grade`, `flip backtest`."""

from __future__ import annotations

import asyncio
import csv
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

import httpx
import typer
from rich.console import Console
from rich.table import Table

from .api import ApiClient
from .config import Config, load_config
from .pipeline import (
    Candidate,
    advise_sell,
    allocate,
    clean_series,
    evaluate_item,
    prefilter,
)
from .store import BUCKET_SECONDS, MarketStore

app = typer.Typer(add_completion=False, no_args_is_help=True)
console = Console()


def _config(config_path: str | None, gold: int | None, slots: int | None,
            members: bool | None) -> Config:
    return load_config(config_path, available_gold=gold, n_slots=slots, members=members)


async def _gather_market(cfg: Config):
    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping, latest, one_hour = await asyncio.gather(
            api.mapping(client), api.latest(client), api.one_hour(client))
        return api, client, mapping, latest, one_hour


async def _run_pipeline(cfg: Config):
    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping, latest, one_hour = await asyncio.gather(
            api.mapping(client), api.latest(client), api.one_hour(client))
        candidates_meta = prefilter(mapping, one_hour, cfg)
        console.print(f"[dim]Prefilter: {len(mapping)} items → {len(candidates_meta)}; "
                      f"fetching timeseries…[/dim]")
        holding_ids = [h.id for h in cfg.holdings]
        fetch_ids = list({c["id"] for c in candidates_meta} | set(holding_ids))
        series = await api.fetch_all_timeseries(client, fetch_ids)

    evaluated: list[Candidate] = []
    for item in candidates_meta:
        s = series.get(item["id"])
        if not s:
            continue
        cleaned = clean_series(s["5m"], cfg)
        cand = evaluate_item(item, cleaned, s["1h"], latest.get(str(item["id"]), {}), cfg)
        evaluated.append(cand)

    passed = [c for c in evaluated if c.rejected is None]
    shortlist = allocate(passed, cfg)[: cfg.shortlist_size]

    sells = []
    by_id = {m["id"]: m for m in mapping}
    for h in cfg.holdings:
        s = series.get(h.id)
        if s:
            sells.append(advise_sell(h, by_id.get(h.id, {}), clean_series(s["5m"], cfg), cfg))
    return evaluated, shortlist, sells


def _fmt_gp(v: float) -> str:
    if abs(v) >= 1_000_000:
        return f"{v / 1_000_000:.2f}M"
    if abs(v) >= 10_000:
        return f"{v / 1_000:.1f}k"
    return f"{v:,.0f}"


def _print_shortlist(shortlist: list[Candidate], sells, cfg: Config):
    if not shortlist:
        console.print("[yellow]No items passed all filters this cycle. "
                      "Consider loosening min_profit_per_slot or min_edge.[/yellow]")
    else:
        table = Table(title=f"Flip shortlist — buy {cfg.horizon_hours:g}h / "
                            f"sell {cfg.sell_window_hours:g}h, "
                            f"gold {_fmt_gp(cfg.available_gold)}")
        for col in ("Item", "Buy", "Sell", "Qty", "Capital", "Net/u", "E[profit]",
                    "gp/slot-hr", "Hold", "P(buy)", "P(sell|buy)", "HL(h)", "Drift", "q"):
            table.add_column(col, justify="right" if col != "Item" else "left")
        for c in shortlist:
            table.add_row(
                c.name, f"{c.buy_price:,}", f"{c.sell_price:,}", f"{c.qty:,}",
                _fmt_gp(c.capital), _fmt_gp(c.net_unit), _fmt_gp(c.e_profit),
                _fmt_gp(c.score),
                f"{c.expected_hold_h:.1f}h" if c.expected_hold_h is not None else "-",
                f"{c.p_fill_buy:.0%}", f"{c.p_fill_sell:.0%}",
                f"{c.half_life_h:.1f}" if c.half_life_h else "-",
                _fmt_gp(c.drift_per_horizon), f"{c.q:.1f}")
        console.print(table)
        console.print(f"[dim]Total capital: {_fmt_gp(sum(c.capital for c in shortlist))} "
                      f"across {len(shortlist)} slots.[/dim]")
        for c in shortlist:
            console.print(f"  [link={c.wiki_url}]{c.name}[/link] — {c.wiki_url}")

    if sells:
        st = Table(title="SELL — held positions")
        for col in ("Item", "Qty", "Avg cost", "Ask", "Net/u", "P(sell)", "Flag"):
            st.add_column(col, justify="right" if col != "Item" else "left")
        for s in sells:
            flag = "NO DATA" if s.no_data else ("UNDERWATER" if s.underwater else "")
            st.add_row(s.name, f"{s.qty:,}", f"{s.avg_cost:,.0f}",
                       f"{s.ask:,}" if not s.no_data else "-",
                       _fmt_gp(s.net_unit) if not s.no_data else "-",
                       f"{s.p_fill_sell:.0%}" if not s.no_data else "-",
                       f"[red]{flag}[/red]" if flag else "")
        console.print(st)


@app.command()
def run(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file"),
    gold: int = typer.Option(None, help="Available gold (overrides config)"),
    slots: int = typer.Option(None, help="GE slots (overrides config)"),
    members: bool = typer.Option(None, help="Members account (overrides config)"),
    csv_out: str = typer.Option(None, "--csv", help="Also write shortlist to CSV"),
    journal: bool = typer.Option(True, help="Journal the shortlist to the DB for `flip grade`"),
):
    """Produce the ranked flip shortlist for this cycle."""
    cfg = _config(config, gold, slots, members)
    evaluated, shortlist, sells = asyncio.run(_run_pipeline(cfg))
    console.print(f"[dim]Evaluated {len(evaluated)} items; "
                  f"{sum(1 for c in evaluated if c.rejected is None)} passed filters.[/dim]")
    _print_shortlist(shortlist, sells, cfg)
    if journal and shortlist:
        run_ts = int(time.time())
        with MarketStore(cfg.db_path) as store:
            store.insert_suggestions(run_ts, [
                {"item_id": c.id, "name": c.name, "buy_price": c.buy_price,
                 "sell_price": c.sell_price, "qty": c.qty, "net_unit": c.net_unit,
                 "e_profit": c.e_profit, "p_buy": c.p_fill_buy, "p_sell": c.p_fill_sell,
                 "q": c.q, "horizon_hours": cfg.horizon_hours,
                 "p_buy_lcb": c.p_fill_buy_lcb, "p_sell_lcb": c.p_fill_sell_lcb,
                 "ess_buy": c.n_eff_buy, "ess_sell": c.n_eff_sell,
                 "sell_window_hours": cfg.sell_window_hours,
                 "expected_hold_h": c.expected_hold_h}
                for c in shortlist
            ])
        console.print(f"[dim]Journaled {len(shortlist)} suggestions (run_ts={run_ts}); "
                      f"grade after {cfg.horizon_hours:g}h with `flip grade`.[/dim]")
    if csv_out:
        with Path(csv_out).open("w", newline="") as f:
            w = csv.writer(f)
            w.writerow(["item", "id", "buy", "sell", "qty", "capital", "net_unit",
                        "e_profit", "score", "hold_h", "slot_hours",
                        "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
                        "n_eff_buy", "n_eff_sell", "half_life_h", "drift", "q", "wiki"])
            for c in shortlist:
                w.writerow([c.name, c.id, c.buy_price, c.sell_price, c.qty, c.capital,
                            round(c.net_unit, 1), round(c.e_profit), round(c.score),
                            round(c.expected_hold_h, 2) if c.expected_hold_h is not None else "",
                            round(c.slot_hours, 2),
                            round(c.p_fill_buy, 3),
                            round(c.p_fill_sell, 3), round(c.p_fill_buy_lcb, 3),
                            round(c.p_fill_sell_lcb, 3), round(c.n_eff_buy, 2),
                            round(c.n_eff_sell, 2),
                            round(c.half_life_h, 2) if c.half_life_h else "",
                            round(c.drift_per_horizon, 1), c.q, c.wiki_url])
        console.print(f"[dim]Wrote {csv_out}[/dim]")


@app.command()
def explain(
    item: str = typer.Argument(help="Item name (exact, case-insensitive) or id"),
    config: str = typer.Option(None, "--config", "-c"),
    gold: int = typer.Option(None),
    slots: int = typer.Option(None),
    members: bool = typer.Option(None),
):
    """Show every filter's pass/fail and the fitted levels for one item."""
    cfg = _config(config, gold, slots, members)

    async def _explain():
        api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
        async with httpx.AsyncClient() as client:
            mapping, latest = await asyncio.gather(api.mapping(client), api.latest(client))
            match = next((m for m in mapping
                          if str(m["id"]) == item or m["name"].lower() == item.lower()), None)
            if match is None:
                console.print(f"[red]Item not found in /mapping: {item!r}[/red]")
                raise typer.Exit(1)
            if not match.get("limit"):
                console.print(f"[red]{match['name']} has no buy limit — not flippable.[/red]")
                raise typer.Exit(1)
            series = await api.fetch_all_timeseries(client, [match["id"]])
        s = series.get(match["id"])
        if not s:
            console.print("[red]Timeseries fetch failed.[/red]")
            raise typer.Exit(1)
        cleaned = clean_series(s["5m"], cfg)
        cand = evaluate_item(match, cleaned, s["1h"], latest.get(str(match["id"])), cfg)

        console.print(f"[bold]{cand.name}[/bold] (id {cand.id}, limit {cand.limit:,}) "
                      f"— {cand.wiki_url}")
        console.print(f"Cleaned buckets: bid {len(cleaned.bid_prices)}, "
                      f"ask {len(cleaned.ask_prices)} of {cleaned.total_buckets} "
                      f"({cfg.lookback_hours:g}h window)")
        t = Table(title="Filter checks")
        t.add_column("check"); t.add_column("result"); t.add_column("detail")
        for name, ok, detail in cand.checks:
            t.add_row(name, "[green]PASS[/green]" if ok else "[red]FAIL[/red]", detail)
        console.print(t)
        if cand.buy_price:
            console.print(f"Chosen q={cand.q:.2f}: buy {cand.buy_price:,} → "
                          f"sell {cand.sell_price:,}, net/unit {cand.net_unit:,.0f}, "
                          f"qty {cand.qty:,}")
            hold_str = (f"{cand.expected_hold_h:.1f}h"
                        if cand.expected_hold_h is not None else "-")
            console.print(
                f"  P(buy):      p_hat {cand.p_fill_buy:.0%}  "
                f"LCB {cand.p_fill_buy_lcb:.0%}  n_eff {cand.n_eff_buy:.1f}\n"
                f"  P(sell|buy): p_hat {cand.p_fill_sell:.0%}  "
                f"LCB {cand.p_fill_sell_lcb:.0%}  n_eff {cand.n_eff_sell:.1f}\n"
                f"  E[profit] (LCB): {_fmt_gp(cand.e_profit)}  hold {hold_str}  "
                f"slot-hours {cand.slot_hours:.1f}h  gp/slot-hr {_fmt_gp(cand.score)}")
        if cand.rejected:
            console.print(f"[red]REJECTED at: {cand.rejected}[/red]")
        else:
            console.print("[green]PASSES all filters.[/green]")

    asyncio.run(_explain())


def latest_completed_window(now: float) -> int:
    """The most recent fully-closed 5-minute bucket start, as unix seconds.

    The `/5m` endpoint's un-timestamped response reflects the window that just
    closed, but right at a boundary the wiki API may not have finalized it
    yet, so we always target `now`'s bucket minus one bucket rather than
    `now`'s own (possibly still-open) bucket.
    """
    aligned = int(now) // BUCKET_SECONDS * BUCKET_SECONDS
    return aligned - BUCKET_SECONDS


async def _collect(cfg: Config, backfill_hours: float):
    latest = latest_completed_window(time.time())
    with MarketStore(cfg.db_path) as store:
        start = int(latest - backfill_hours * 3600)
        gaps = [
            ts
            for ts in store.missing_windows(start, latest, cfg.min_window_rows)
            if ts != latest
        ]

        api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
        fetched = 0
        rows_inserted = 0

        async with httpx.AsyncClient() as client:
            # Backfill gaps oldest-first, bounded concurrency via api.sem.
            async def fetch_gap(ts: int):
                try:
                    payload = await api.five_minute(client, timestamp=ts)
                    return ts, payload, None
                except httpx.HTTPError as exc:
                    return ts, None, exc

            gap_results = await asyncio.gather(*(fetch_gap(ts) for ts in sorted(gaps)))
            for ts, payload, err in gap_results:
                if err is not None:
                    console.print(f"[yellow]gap fetch failed for window {ts}: {err}[/yellow]")
                    continue
                data = payload.get("data", {})
                if len(data) < cfg.min_window_rows:
                    console.print(
                        f"[yellow]gap window {ts} came back empty/degraded "
                        f"({len(data)} rows); leaving it for re-collection[/yellow]"
                    )
                rows_inserted += store.insert_window(ts, data, cfg.min_window_rows)
                fetched += 1

            # Latest window: request it explicitly by its fully-closed
            # timestamp (latest_completed_window) rather than un-timestamped.
            # The un-timestamped `/5m` response can hand back the *still-open*
            # current bucket at a boundary; inserting that partial window under
            # its own ts would freeze truncated prices/volumes there forever.
            # By pinning the request to the last fully-closed bucket we only
            # ever persist finalized data.
            try:
                payload = await api.five_minute(client, timestamp=latest)
            except httpx.HTTPError as exc:
                console.print(f"[red]latest window fetch failed: {exc}[/red]")
                raise typer.Exit(1)

        latest_data = payload.get("data", {})
        if len(latest_data) < cfg.min_window_rows:
            console.print(
                f"[yellow]latest window {latest} came back empty/degraded "
                f"({len(latest_data)} rows); leaving it for re-collection[/yellow]"
            )
        rows_inserted += store.insert_window(latest, latest_data, cfg.min_window_rows)
        fetched += 1

        gaps_remaining = len(store.missing_windows(start, latest, cfg.min_window_rows))
        console.print(
            f"[dim]collect: {fetched} windows fetched, {rows_inserted} rows inserted, "
            f"{gaps_remaining} gaps remaining[/dim]"
        )


def _print_status(cfg: Config):
    with MarketStore(cfg.db_path) as store:
        summary = store.coverage_summary()
        latest = latest_completed_window(time.time())
        start = int(latest - cfg.backfill_hours * 3600)
        gap_count = len(store.missing_windows(start, latest, cfg.min_window_rows)) if summary["first_ts"] else (
            len(range(start, latest + 1, BUCKET_SECONDS))
        )

    if summary["first_ts"] is None:
        console.print("[yellow]No windows collected yet.[/yellow]")
        return

    first_dt = datetime.fromtimestamp(summary["first_ts"], tz=timezone.utc)
    last_dt = datetime.fromtimestamp(summary["last_ts"], tz=timezone.utc)
    console.print(
        f"First window: {first_dt.isoformat()}  Last window: {last_dt.isoformat()}\n"
        f"Windows: {summary['window_count']:,} / {summary['expected_window_count']:,} "
        f"({summary['coverage']:.1%} coverage)  Rows: {summary['row_count']:,}\n"
        f"Gaps in last {cfg.backfill_hours:g}h: {gap_count:,}"
    )


@app.command()
def collect(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file"),
    backfill_hours: float = typer.Option(None, help="Backfill horizon override (hours)"),
    status: bool = typer.Option(False, "--status", help="Print coverage and exit; no network"),
    strict: bool = typer.Option(False, "--strict", help="Exit 1 if last 24h has gaps (with --status)"),
):
    """Snapshot the full-market /5m endpoint into the local DB, backfilling gaps."""
    cfg = _config(config, None, None, None)
    if backfill_hours is not None:
        cfg.backfill_hours = backfill_hours

    if status:
        _print_status(cfg)
        if strict:
            with MarketStore(cfg.db_path) as store:
                latest = latest_completed_window(time.time())
                start = int(latest - 24 * 3600)
                gaps = len(store.missing_windows(start, latest, cfg.min_window_rows))
                if gaps > 0:
                    raise typer.Exit(1)
        return

    asyncio.run(_collect(cfg, cfg.backfill_hours))


@app.command()
def grade(
    config: str = typer.Option(None, "--config", "-c"),
    since_hours: float = typer.Option(None, help="Only grade runs from the last N hours"),
    csv_out: str = typer.Option(None, "--csv", help="Also write per-suggestion grades to CSV"),
):
    """Score past journaled suggestions against collected 5m data.

    Requires `flip collect` to have coverage over each suggestion's horizon.
    Shows per-suggestion outcomes plus predicted-vs-realized calibration.
    """
    from .grade import calibration_summary, grade_all

    cfg = _config(config, None, None, None)
    graded, pending = grade_all(cfg, since_hours=since_hours)
    if not graded and not pending:
        console.print("[yellow]No journaled suggestions found. Run `flip run` first.[/yellow]")
        return

    status_style = {"filled": "green", "buy_only": "yellow",
                    "no_fill": "dim", "no_data": "red"}
    table = Table(title="Suggestion grades (oldest first)")
    for col in ("Run (UTC)", "Item", "Buy", "Sell", "Qty", "Status",
                "P(buy)", "P(sell|buy)", "E[profit]", "Realized", "Cov"):
        table.add_column(col, justify="right" if col not in ("Item", "Status") else "left")
    for g in graded:
        s = g.sug
        dt = datetime.fromtimestamp(s["run_ts"], tz=timezone.utc).strftime("%m-%d %H:%M")
        table.add_row(
            dt, s["name"], f"{s['buy_price']:,}", f"{s['sell_price']:,}", f"{s['qty']:,}",
            f"[{status_style[g.status]}]{g.status}[/{status_style[g.status]}]",
            f"{s['p_buy']:.0%}", f"{s['p_sell']:.0%}", _fmt_gp(s["e_profit"]),
            _fmt_gp(g.realized_profit) if g.status != "no_data" else "-",
            f"{g.coverage:.0%}")
    console.print(table)

    summ = calibration_summary(graded)
    if summ["n"]:
        pred_hold = summ.get("pred_hold_h")
        real_hold = summ.get("real_hold_h")
        hold_line = (
            f"  Hold: predicted "
            f"{pred_hold:.1f}h" if pred_hold is not None else "  Hold: predicted -"
        ) + (
            f"  realized {real_hold:.1f}h" if real_hold is not None else "  realized -"
        ) + " (median over filled round trips)\n"
        console.print(
            f"Calibration over {summ['n']} scored suggestions "
            f"({summ['no_data']} lacked data):\n"
            f"  P(buy):  predicted {summ['pred_p_buy']:.0%}  realized {summ['real_p_buy']:.0%}\n"
            f"  P(sell|buy): predicted {summ['pred_p_sell']:.0%}  "
            f"realized {summ['real_p_sell']:.0%}\n"
            + hold_line +
            f"  Profit: expected {_fmt_gp(summ['expected_profit'])}  "
            f"realized {_fmt_gp(summ['realized_profit'])} "
            f"(buy_only rows use an end-of-horizon exit mark)")
    if pending:
        console.print(f"[dim]{len(pending)} suggestions still inside their horizon; "
                      f"re-run later to grade them.[/dim]")

    if csv_out:
        with Path(csv_out).open("w", newline="") as f:
            w = csv.writer(f)
            w.writerow(["run_ts", "item", "id", "buy", "sell", "qty", "status",
                        "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
                        "ess_buy", "ess_sell", "sell_window_hours", "expected_hold_h",
                        "realized_hold_h", "e_profit", "realized_profit",
                        "coverage"])
            for g in graded:
                s = g.sug
                realized_hold = (
                    round((g.sell_touch_ts - g.buy_touch_ts) / 3600.0, 2)
                    if g.buy_touch_ts is not None and g.sell_touch_ts is not None else "")
                w.writerow([s["run_ts"], s["name"], s["item_id"], s["buy_price"],
                            s["sell_price"], s["qty"], g.status, s["p_buy"], s["p_sell"],
                            s.get("p_buy_lcb"), s.get("p_sell_lcb"),
                            s.get("ess_buy"), s.get("ess_sell"),
                            s.get("sell_window_hours"), s.get("expected_hold_h"),
                            realized_hold,
                            round(s["e_profit"]), round(g.realized_profit),
                            round(g.coverage, 3)])
        console.print(f"[dim]Wrote {csv_out}[/dim]")


@app.command()
def backtest(
    config: str = typer.Option(None, "--config", "-c"),
    gold: int = typer.Option(None),
    top_n: int = typer.Option(75, help="Most-liquid prefilter items to replay"),
    source: str = typer.Option("api", "--source", help="Data source: 'api' (1h) or 'db' (5m)"),
    end_ts: int = typer.Option(
        None, "--end-ts", help="Pin the replay to data at or before this epoch-second "
        "timestamp (e.g. to reproduce a run against a fixed DB snapshot)."),
    trace: bool = typer.Option(
        False, "--trace", help="Print a per-cycle trace line (cycle ts, item, "
        "buy/sell prices, bought/sold, pnl) for every chosen candidate. "
        "Output only — does not change scoring or aggregate results."),
):
    """Replay historical data, scored the same way `flip run` scores (coarse
    calibration check).

    --source api: the Wiki's ~2 weeks of 1h buckets (default).
    --source db:  collected 5m buckets from the local MarketStore.
    """
    from .backtest import run_backtest

    if source not in ("api", "db"):
        console.print("[red]--source must be 'api' or 'db'.[/red]")
        raise typer.Exit(1)
    cfg = _config(config, gold, None, None)
    asyncio.run(run_backtest(cfg, console, top_n, source=source, end_ts=end_ts, trace=trace))


@app.command()
def web(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file"),
    host: str = typer.Option("127.0.0.1", help="Bind host"),
    port: int = typer.Option(8000, help="Bind port"),
    db_path: str = typer.Option(
        None, "--db-path",
        help="Journal DB path (overrides config.journal_path; default "
             "data/journal.db). Phase 4 renames this to --journal-path."),
    plugin_file: str = typer.Option(
        None, help="Path to the Flipping Utilities live JSON "
                    "(default ~/.runelite/flipping/manysmolbear.json)"),
    backup_file: str = typer.Option(
        None, help="Path to the Flipping Utilities backup JSON "
                    "(default ~/.runelite/flipping/manysmolbear.backup.json); "
                    "pass '' to skip"),
):
    """Start the flip trade-log web app (FastAPI + built React SPA)."""
    import uvicorn

    from .tradelog.offers import DEFAULT_BACKUP_PATH, DEFAULT_LIVE_PATH
    from .tradelog.web import create_app

    cfg = _config(config, None, None, None)
    # The offer/override ledgers live in journal.db (Rule 6); explicit
    # --db-path wins over config.journal_path.
    db = db_path or cfg.journal_path
    live = plugin_file or DEFAULT_LIVE_PATH
    backup = DEFAULT_BACKUP_PATH if backup_file is None else (backup_file or None)

    web_app = create_app(db_path=db, live_path=live, backup_path=backup, config=cfg)
    console.print(f"[dim]Serving on http://{host}:{port} — plugin file: {live}[/dim]")
    uvicorn.run(web_app, host=host, port=port)


@app.command(name="migrate-journal")
def migrate_journal_cmd(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file"),
    source: str = typer.Option(
        None, "--source",
        help="Source DB to migrate FROM (default config.db_path / data/market.db)"),
    journal: str = typer.Option(
        None, "--journal",
        help="Destination journal DB (default config.journal_path / data/journal.db)"),
):
    """One-shot, idempotent migration of the old market.db journal + operator
    ledgers into journal.db.

    Backfills the 9 historical `runs` (semantics from the column evidence),
    copies `suggestions` value-preserving (run_ts -> run_id), and moves
    `ge_offers`/`flip_overrides` if present. Re-running produces identical
    counts with no duplicate rows. Prints a reconciliation table.
    """
    from .journal import migrate_journal

    cfg = _config(config, None, None, None)
    src = source or cfg.db_path
    dst = journal or cfg.journal_path
    recon = migrate_journal(src, dst)

    table = Table(title=f"migrate-journal: {src} → {dst}")
    table.add_column("metric"); table.add_column("value", justify="right")
    table.add_row("suggestions in (source)", f"{recon['suggestions_in']:,}")
    table.add_row("suggestions out (journal)", f"{recon['suggestions_out']:,}")
    table.add_row("runs created", f"{recon['runs_created']:,}")
    table.add_row(
        "ge_offers moved",
        f"{recon['offers_moved']:,}" + ("" if recon["source_had_offers"] else " (source had none → empty)"))
    table.add_row(
        "flip_overrides moved",
        f"{recon['overrides_moved']:,}" + ("" if recon["source_had_overrides"] else " (source had none → empty)"))
    console.print(table)
    ok = recon["suggestions_in"] == recon["suggestions_out"]
    console.print(
        f"[green]Reconciled: {recon['suggestions_in']} → {recon['suggestions_out']} "
        f"suggestions, {recon['runs_created']} runs.[/green]" if ok else
        f"[red]MISMATCH: {recon['suggestions_in']} in vs {recon['suggestions_out']} out.[/red]")


if __name__ == "__main__":
    app()
