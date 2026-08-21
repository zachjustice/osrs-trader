"""CLI: `flip run`, `flip explain <item>`, `flip collect`, `flip grade`,
`flip backtest`, `flip web`, `flip migrate-journal`.

Rewired (Phase 4, plans/rewrite.md) onto the new stack: `evaluate()`/
`allocate`/`advise_holding` (flip.evaluate), `simulate_flip` via grade.py/
backtest.py, journaling via flip.journal.Journal (journal.db, not the old
market.db `suggestions` table), and the derived coverage/missing-window path
(flip.store's `derived_*` methods, no `collected_windows` bookkeeping).
"""

from __future__ import annotations

import asyncio
import csv
import json
import subprocess
from collections.abc import Callable
from datetime import datetime, timezone
from pathlib import Path

import httpx
import typer
from rich.console import Console
from rich.table import Table

from . import clock
from .api import ApiClient
from .config import Config, load_config
from .evaluate import (
    DEFAULT_BUY_LIMIT,
    Evaluation,
    ItemMeta,
    Latest,
    SellAdvice,
    advise_holding,
    allocate,
    allocate_live,
    evaluate,
    prefilter,
)
from .journal import Journal
from .series import MarketSeries
from .store import BUCKET_SECONDS, MarketStore
from .tradelog.offers import (
    BUY_LIMIT_WINDOW_HOURS,
    DEFAULT_BACKUP_PATH,
    DEFAULT_LIVE_PATH,
    OfferStore,
    import_offers,
)

app = typer.Typer(add_completion=False, no_args_is_help=True)
console = Console()

# Bumped whenever a journaled column's *meaning* changes (Definitions,
# plans/rewrite.md). The rewrite ships semantics 5 (history: 1 = pre-overhaul,
# 2 = Phase 1 conditional p_sell, 3 = Phase 2 LCB columns, 4 = Phase 3 sell
# window). `flip run` journals every new row under this version. 6 = the
# strategic-misses tuning (Change 1: multi-hour persistence prefilter — which
# items reach the shortlist changed, so old and new rows must not be blended).
SEMANTICS = 6


DEFAULT_CONFIG_PATH = "config.yaml"


def _config(config_path: str | None, gold: int | None, slots: int | None,
            members: bool | None) -> Config:
    if config_path is None and Path(DEFAULT_CONFIG_PATH).exists():
        config_path = DEFAULT_CONFIG_PATH
    return load_config(config_path, available_gold=gold, n_slots=slots, members=members)


# Offer states that mean "still sitting in a GE slot right now" (not yet
# BOUGHT/SOLD/CANCELLED_*) -- see runelite-plugin OfferTracker.isTerminal.
_OPEN_OFFER_STATES = frozenset({"BUYING", "SELLING"})


def _live_remaining(cfg: Config, journal_path: str | None = None,
                     live_path: str = DEFAULT_LIVE_PATH,
                     backup_path: str | None = DEFAULT_BACKUP_PATH) -> tuple[int, int, dict]:
    """Resolve real remaining gold/slots for `run --live` / `flip web`'s
    live-shortlist scheduler, from GE offers currently open in the RuneLite
    plugin's own offer history.

    Re-imports the plugin's live JSON into `journal_path` first (default
    `cfg.journal_path`; `flip web` passes its own possibly-overridden
    `db_path` so this reads the SAME file the server's own offer import
    uses), so this reflects the client's current state, not a stale
    snapshot. `live_path`/`backup_path` default to the plugin's real files
    but are overridable (tests point them at a tmp file). A buy offer still
    open reserves its full `price * qty_total` (the GE takes the whole
    order's gold up front); an open sell offer ties up a slot but no gold.
    Returns ``(remaining_gold, remaining_slots, summary)`` where `summary`
    carries the raw numbers for callers to print/serialize, plus
    `summary["recent_buys"]` (`{item_id: qty}`, units actually bought within
    the trailing `BUY_LIMIT_WINDOW_HOURS` -- OSRS's own rolling buy-limit
    reset window, a fixed game mechanic distinct from `cfg.horizon_hours`)
    for callers to subtract off each item's buy limit (`evaluate.allocate_live`
    / `cap_quote_to_budget`'s `limit` param) so a suggestion never exceeds
    what the GE will actually still let the operator buy.
    """
    with OfferStore(journal_path or cfg.journal_path) as store:
        import_offers(store, live_path=live_path, backup_path=backup_path)
        offers = store.all_offers()  # ordered most-recent-first (COALESCE completed/posted)
        since_ms = int((clock.now() - BUY_LIMIT_WINDOW_HOURS * 3600) * 1000)
        recent_buys = store.recent_buy_qty_by_item(since_ms)
    # A physical GE slot holds ONE offer at a time; the plugin assigns each
    # offer in that slot its own uuid and only ever reaches a terminal state
    # for SOME of them (a missed EMPTY transition -- crash, manual collect
    # outside the tracked flow -- leaves the old uuid's row stuck at
    # BUYING/SELLING forever). So *most* non-terminal rows are stale history,
    # not open offers: keep only the latest row per slot number (offers is
    # already sorted newest-first) and judge openness from that one row.
    # `slot` can be None on older/degraded records; those can't be
    # deduplicated against a physical slot, so each is judged individually.
    latest_per_slot: dict = {}
    for o in offers:
        key = o["slot"] if o["slot"] is not None else o["uuid"]
        latest_per_slot.setdefault(key, o)
    open_offers = [o for o in latest_per_slot.values() if o["state"] in _OPEN_OFFER_STATES]
    committed_gold = sum(o["price"] * o["qty_total"] for o in open_offers if o["is_buy"])
    remaining_gold = max(0, cfg.available_gold - committed_gold)
    remaining_slots = max(0, cfg.n_slots - len(open_offers))
    summary = {
        "open_offers": len(open_offers),
        "committed_gold": committed_gold,
        "remaining_gold": remaining_gold,
        "remaining_slots": remaining_slots,
        "recent_buys": recent_buys,
    }
    return remaining_gold, remaining_slots, summary


def _git_sha() -> str:
    try:
        return subprocess.check_output(
            ["git", "rev-parse", "HEAD"], cwd=Path(__file__).resolve().parent.parent,
            text=True, stderr=subprocess.DEVNULL,
        ).strip()
    except (subprocess.CalledProcessError, FileNotFoundError, OSError):
        return "(unknown)"


async def _run_pipeline(cfg: Config, log: Callable[[str], None] | None = None,
                         remaining_gold: int | None = None,
                         remaining_slots: int | None = None,
                         recent_buys: dict[int, int] | None = None):
    """Run the fetch/prefilter/evaluate/allocate pipeline.

    `log`, if given, is called with rich-markup status lines (only the
    prefilter progress line today) instead of the pipeline printing to the
    module `console` itself -- so this function has no CLI-coupled side
    effects when called from `flip web`'s background scheduler.

    `remaining_gold`/`remaining_slots`, if given (session/live mode -- see
    `run --live`), switch the final ranking from `allocate` (the default
    browse leaderboard, sized independently against the full `cfg`) to
    `allocate_live` (a real joint shopping list sized to fit together in
    what's actually left right now). `recent_buys` (item_id -> units already
    bought in the trailing buy-limit window) rides along, further capping
    each row to the buy-limit capacity actually still available. All three
    are resolved BEFORE this function runs -- see `_live_remaining` -- so the
    whole shortlist reflects live capacity from the start, not a post-hoc
    filter.
    """
    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping, latest, one_hour = await asyncio.gather(
            api.mapping(client), api.latest(client), api.one_hour(client))
        # Judge the prefilter over a window of recent hours from market.db
        # (Change 1), falling back to the live /1h gate for thin-history items.
        with MarketStore(cfg.db_path) as store:
            candidates_meta = prefilter(mapping, one_hour, cfg, store=store)
        if log is not None:
            log(f"[dim]Prefilter: {len(mapping)} items → {len(candidates_meta)}; "
                f"fetching timeseries…[/dim]")
        holding_ids = [h.id for h in cfg.holdings]
        fetch_ids = list({c["id"] for c in candidates_meta} | set(holding_ids))
        series = await api.fetch_all_timeseries(client, fetch_ids)

    now = clock.now()
    evaluated: list[Evaluation] = []
    for item in candidates_meta:
        s = series.get(item["id"])
        if not s:
            continue
        s5m = MarketSeries.from_api(s["5m"], 300)
        s1h_api = MarketSeries.from_api(s["1h"], 3600)
        s1h = s1h_api if len(s1h_api) else s5m.to_1h()
        meta = ItemMeta(id=item["id"], name=item["name"], limit=item.get("limit") or 0,
                        members=bool(item.get("members", False)))
        latest_entry = latest.get(str(item["id"]))
        live = (Latest(
            high=latest_entry.get("high"), low=latest_entry.get("low"),
            high_ts=latest_entry.get("highTime"), low_ts=latest_entry.get("lowTime"),
        ) if latest_entry is not None else Latest.missing())
        ev = evaluate(meta, s5m, s1h, live, cfg, now=now)
        evaluated.append(ev)

    passed = [e for e in evaluated if e.rejected is None]
    # allocate()/allocate_live() return (Evaluation, chosen Quote) pairs — no
    # re-pairing needed.
    if remaining_gold is not None and remaining_slots is not None:
        shortlist_pairs = allocate_live(passed, cfg, remaining_gold, remaining_slots,
                                         recent_buys=recent_buys)
    else:
        shortlist_pairs = allocate(passed, cfg)[: cfg.shortlist_size]

    sells = []
    by_id = {m["id"]: m for m in mapping}
    for h in cfg.holdings:
        s = series.get(h.id)
        if s:
            s5m = MarketSeries.from_api(s["5m"], 300)
            s1h = MarketSeries.from_api(s["1h"], 3600)
            meta = ItemMeta(id=h.id, name=by_id.get(h.id, {}).get("name", str(h.id)),
                            limit=by_id.get(h.id, {}).get("limit") or 0,
                            members=bool(by_id.get(h.id, {}).get("members", False)))
            sells.append(advise_holding(meta, s5m, s1h if len(s1h) else s5m.to_1h(),
                                        h, cfg, now=now))
    return evaluated, shortlist_pairs, sells


def _fmt_gp(v: float) -> str:
    if abs(v) >= 1_000_000:
        return f"{v / 1_000_000:.2f}M"
    if abs(v) >= 10_000:
        return f"{v / 1_000:.1f}k"
    return f"{v:,.0f}"


def _wiki_url(item_id: int) -> str:
    return f"https://prices.runescape.wiki/osrs/item/{item_id}"


def _print_shortlist(shortlist_pairs, sells, cfg: Config, live_summary: dict | None = None):
    if not shortlist_pairs:
        msg = ("[yellow]No items passed all filters this cycle. "
               "Consider loosening min_profit_per_slot or min_net_margin.[/yellow]")
        if live_summary is not None:
            msg = ("[yellow]No items fit your remaining gold/slots this cycle "
                   f"({_fmt_gp(live_summary['remaining_gold'])} / "
                   f"{live_summary['remaining_slots']} slots free).[/yellow]")
        console.print(msg)
    else:
        gold_label = (_fmt_gp(live_summary["remaining_gold"]) if live_summary is not None
                      else _fmt_gp(cfg.available_gold))
        title_kind = "Live session" if live_summary is not None else "Flip shortlist"
        table = Table(title=f"{title_kind} — buy {cfg.horizon_hours:g}h / "
                            f"sell {cfg.sell_window_hours:g}h, "
                            f"gold {gold_label}")
        for col in ("Item", "Buy", "Sell", "Suggested Qty", "Expected Volume", "Capital",
                    "Net/u", "E[profit]", "gp/slot-hr", "Hold", "HL(h)", "q"):
            table.add_column(col, justify="right" if col != "Item" else "left")
        for ev, quote in shortlist_pairs:
            name = ev.item.name if ev is not None else "?"
            hl = ev.half_life_h if ev is not None else None
            table.add_row(
                name, f"{quote.buy:,}", f"{quote.sell:,}",
                f"{quote.qty:,}", f"{quote.full_flow:,.0f}",
                _fmt_gp(quote.buy * quote.qty), _fmt_gp(quote.net_unit), _fmt_gp(quote.e_profit),
                _fmt_gp(quote.score),
                f"{quote.rt.hold_h:.1f}h" if quote.rt.hold_h is not None else "-",
                f"{hl:.1f}" if hl else "-",
                f"{quote.q:.1f}")
        console.print(table)
        if live_summary is not None:
            console.print(
                f"[dim]{len(shortlist_pairs)} items sized to fit TOGETHER in what's left: "
                f"{_fmt_gp(live_summary['remaining_gold'])} / {live_summary['remaining_slots']} "
                f"slots free ({live_summary['open_offers']} GE offer(s) already open, "
                f"{_fmt_gp(live_summary['committed_gold'])} tied up in them). Each row's "
                f"capital is deducted before sizing the next, so this list is a real shopping "
                f"list, not a browse leaderboard — work down it in order. Suggested Qty is the "
                f"realistically-fillable size at that price, Expected Volume is the market's "
                f"estimated tradeable volume at that price (Suggested Qty is capped below it), "
                f"and Capital is that trade's cost. HL(h) is the price's half-life in hours: how "
                f"long a price move takes to fade halfway back to normal. q is how aggressively "
                f"the buy/sell price was set, from 0.1 (cheap) to 0.5 (near median).[/dim]")
        else:
            console.print(
                f"[dim]{len(shortlist_pairs)} items ranked by gp/slot-hr. Each row is sized "
                f"independently against your {_fmt_gp(cfg.available_gold)} (ignoring gold spent "
                f"on other rows); Suggested Qty is the realistically-fillable size at that "
                f"price, Expected Volume is the market's estimated tradeable volume at that "
                f"price (Suggested Qty is capped below it), and Capital is that single trade's "
                f"cost. HL(h) is the price's half-life in hours: how long a price move takes to "
                f"fade halfway back to normal (HL(h)=2 means a spike is usually half gone in 2 "
                f"hours). q is how aggressively the buy/sell price was set, from 0.1 (cheap: "
                f"near the bottom of recent trade prices) to 0.5 (near the median trade price). "
                f"Pick the rows you'll actually run. Use `flip run --live` to size a real "
                f"shopping list against your currently open GE offers.[/dim]")
        for ev, q in shortlist_pairs:
            if ev is not None:
                console.print(f"  [link={_wiki_url(ev.item.id)}]{ev.item.name}[/link] — "
                              f"{_wiki_url(ev.item.id)}")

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


def _live_summary_to_json(live_summary: dict | None) -> dict | None:
    if live_summary is None:
        return None
    return {
        "open_offers": live_summary["open_offers"],
        "committed_gold": live_summary["committed_gold"],
        "remaining_gold": live_summary["remaining_gold"],
        "remaining_slots": live_summary["remaining_slots"],
    }


def _shortlist_row_to_json(ev: Evaluation, q) -> dict:
    """One shortlist row, in the `run --json` contract.

    Machine-readable twin of `_print_shortlist`'s table below and of the
    `--csv` writer -- the conformance suite (conformance/, the
    cross-language contract for the Go rewrite) drives `run --json` as a
    black box, so every fact the prose/table prints (the live budget
    summary especially — see `_live_summary_to_json`) must also appear here.
    """
    return {
        "item_id": ev.item.id,
        "name": ev.item.name,
        "buy": q.buy,
        "sell": q.sell,
        "qty": q.qty,
        "full_flow": q.full_flow,
        "capital": q.buy * q.qty,
        "net_unit": q.net_unit,
        "e_profit": q.e_profit,
        "score": q.score,
        "hold_h": q.rt.hold_h,
        "half_life_h": ev.half_life_h,
        "q": q.q,
    }


def _sell_advice_to_json(s: SellAdvice) -> dict:
    """One held-position SELL row, in the `run --json` contract.

    Machine-readable twin of `_print_shortlist`'s "SELL — held positions"
    table. `no_data` items print "-" in every numeric column; the JSON keeps
    the raw zeros and lets `no_data` carry that meaning, so a consumer never
    has to parse a sentinel string.
    """
    return {
        "item_id": s.id,
        "name": s.name,
        "qty": s.qty,
        "avg_cost": s.avg_cost,
        "ask": s.ask,
        "net_unit": s.net_unit,
        "p_fill_sell": s.p_fill_sell,
        "underwater": bool(s.underwater),
        "no_data": bool(s.no_data),
    }


def _run_to_json(evaluated: list[Evaluation], shortlist_pairs, cfg: Config,
                  live_summary: dict | None, run_id: int | None,
                  sells: list[SellAdvice] | None = None) -> dict:
    return {
        "evaluated": len(evaluated),
        "passed": sum(1 for e in evaluated if e.rejected is None),
        "live": _live_summary_to_json(live_summary),
        "shortlist": [_shortlist_row_to_json(ev, q) for ev, q in shortlist_pairs if ev is not None],
        "holdings": [_sell_advice_to_json(s) for s in (sells or [])],
        "run_id": run_id,
    }


@app.command()
def run(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file (default: config.yaml if present)"),
    gold: int = typer.Option(None, help="Available gold (overrides config)"),
    slots: int = typer.Option(None, help="GE slots (overrides config)"),
    members: bool = typer.Option(None, help="Members account (overrides config)"),
    csv_out: str = typer.Option(None, "--csv", help="Also write shortlist to CSV"),
    journal: bool = typer.Option(True, help="Journal the shortlist to journal.db for `flip grade`"),
    live: bool = typer.Option(False, "--live",
                               help="Session mode: size a real shopping list against gold/slots "
                                    "still free after your currently open GE offers (from the "
                                    "RuneLite plugin's offer history), instead of the default "
                                    "browse leaderboard."),
    json_output: bool = typer.Option(False, "--json", help="Print one JSON object instead of the Rich report"),
):
    """Produce the ranked flip shortlist for this cycle."""
    cfg = _config(config, gold, slots, members)
    remaining_gold = remaining_slots = None
    live_summary = None
    if live:
        remaining_gold, remaining_slots, live_summary = _live_remaining(cfg)
        if not json_output:
            console.print(
                f"[dim]Live: {live_summary['open_offers']} GE offer(s) open, "
                f"{_fmt_gp(live_summary['committed_gold'])} committed -> "
                f"{_fmt_gp(remaining_gold)} / {remaining_slots} slots free.[/dim]")
        if remaining_slots == 0:
            if json_output:
                print(json.dumps(_run_to_json([], [], cfg, live_summary, run_id=None)))
            else:
                console.print("[yellow]No GE slots free — every slot is already in an open offer.[/yellow]")
            raise typer.Exit()
    evaluated, shortlist_pairs, sells = asyncio.run(_run_pipeline(
        cfg, log=None if json_output else console.print, remaining_gold=remaining_gold,
        remaining_slots=remaining_slots,
        recent_buys=live_summary["recent_buys"] if live_summary is not None else None))
    if not json_output:
        console.print(f"[dim]Evaluated {len(evaluated)} items; "
                      f"{sum(1 for e in evaluated if e.rejected is None)} passed filters.[/dim]")
        _print_shortlist(shortlist_pairs, sells, cfg, live_summary=live_summary)

    run_id = None
    if journal and shortlist_pairs:
        run_id = int(clock.now())
        # The shortlist is a browse leaderboard of up to shortlist_size rows, but
        # the operator only runs ~n_slots of them. Journal just the top n_slots so
        # `flip grade`'s calibration sample reflects the executable subset, not
        # the full browse list of hypotheticals.
        journaled = shortlist_pairs[: cfg.n_slots]
        with Journal(cfg.journal_path) as j:
            # run row + suggestions in ONE transaction (atomic; no orphan run).
            j.record_run(run_id, _git_sha(), SEMANTICS, _config_as_dict(cfg), [
                {"item_id": ev.item.id, "name": ev.item.name, "buy_price": q.buy,
                 "sell_price": q.sell, "qty": q.qty, "net_unit": q.net_unit,
                 "e_profit": q.e_profit, "p_buy": q.p_buy.p, "p_sell": q.rt.est.p,
                 "q": q.q, "horizon_hours": cfg.horizon_hours,
                 "p_buy_lcb": q.p_buy.lcb, "p_sell_lcb": q.rt.est.lcb,
                 "ess_buy": q.p_buy.n_eff, "ess_sell": q.rt.est.n_eff,
                 "sell_window_hours": cfg.sell_window_hours,
                 "expected_hold_h": q.rt.hold_h}
                for ev, q in journaled if ev is not None
            ])
        if not json_output:
            console.print(f"[dim]Journaled {len(journaled)} suggestions (run_id={run_id}); "
                          f"grade after {cfg.horizon_hours:g}h with `flip grade`.[/dim]")
            _print_calibration_footer(cfg)

    if csv_out:
        with Path(csv_out).open("w", newline="") as f:
            w = csv.writer(f)
            w.writerow(["item", "id", "buy", "sell", "qty", "full_flow", "capital", "net_unit",
                        "e_profit", "score", "hold_h", "slot_hours",
                        "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
                        "n_eff_buy", "n_eff_sell", "half_life_h", "drift", "q", "wiki"])
            for ev, q in shortlist_pairs:
                if ev is None:
                    continue
                w.writerow([ev.item.name, ev.item.id, q.buy, q.sell, q.qty,
                            round(q.full_flow, 1), q.buy * q.qty,
                            round(q.net_unit, 1), round(q.e_profit), round(q.score),
                            round(q.rt.hold_h, 2) if q.rt.hold_h is not None else "",
                            round(q.slot_hours, 2),
                            round(q.p_buy.p, 3),
                            round(q.rt.est.p, 3), round(q.p_buy.lcb, 3),
                            round(q.rt.est.lcb, 3), round(q.p_buy.n_eff, 2),
                            round(q.rt.est.n_eff, 2),
                            round(ev.half_life_h, 2) if ev.half_life_h else "",
                            round(ev.drift_per_horizon, 1) if ev.drift_per_horizon is not None else "",
                            q.q, _wiki_url(ev.item.id)])
        if not json_output:
            console.print(f"[dim]Wrote {csv_out}[/dim]")

    if json_output:
        print(json.dumps(_run_to_json(evaluated, shortlist_pairs, cfg, live_summary, run_id, sells)))


def _config_as_dict(cfg: Config) -> dict:
    """Full resolved operator config, as journaled `runs.config_json`."""
    import dataclasses
    return dataclasses.asdict(cfg)


def _print_calibration_footer(cfg: Config) -> None:
    """`flip run` ends with a one-line calibration summary from the latest
    GRADED window (divergence #7, plans/rewrite.md) -- best-effort: a fresh
    journal or one with nothing gradeable yet prints nothing extra."""
    from .grade import calibration_summary, grade_all

    try:
        graded, _pending = grade_all(cfg)
    except Exception:
        return
    if not graded:
        return
    summ = calibration_summary(graded)
    if not summ.get("n"):
        return
    console.print(
        f"[dim]Latest calibration ({summ['n']} scored): "
        f"P(buy) pred {summ['pred_p_buy']:.0%} real {summ['real_p_buy']:.0%}  "
        f"P(sell|buy) pred {summ['pred_p_sell']:.0%} real {summ['real_p_sell']:.0%}[/dim]")


async def _evaluate_item(item_key: str, cfg: Config) -> Evaluation | None:
    """Fetch price data and evaluate() a single item, by name or id.

    Shared by `flip explain` and the web API's per-item quote endpoint
    (flip/tradelog/web.py's `/api/quote/{item_id}`, used by the RuneLite
    plugin's "viewing item" panel) -- one fetch/evaluate path, no parallel
    logic to drift. Returns None if the item isn't in /mapping or its
    timeseries fetch fails.
    """
    api = ApiClient(cfg.cache_dir, cfg.user_agent, cfg.concurrency)
    async with httpx.AsyncClient() as client:
        mapping, latest = await asyncio.gather(api.mapping(client), api.latest(client))
        match = next((m for m in mapping
                      if str(m["id"]) == item_key or m["name"].lower() == item_key.lower()), None)
        if match is None:
            return None
        series = await api.fetch_all_timeseries(client, [match["id"]])
    s = series.get(match["id"])
    if not s:
        return None

    now = clock.now()
    s5m = MarketSeries.from_api(s["5m"], 300)
    s1h_api = MarketSeries.from_api(s["1h"], 3600)
    s1h = s1h_api if len(s1h_api) else s5m.to_1h()
    meta = ItemMeta(id=match["id"], name=match["name"],
                    limit=match.get("limit") or DEFAULT_BUY_LIMIT,
                    members=bool(match.get("members", False)))
    latest_entry = latest.get(str(match["id"]))
    live = (Latest(
        high=latest_entry.get("high"), low=latest_entry.get("low"),
        high_ts=latest_entry.get("highTime"), low_ts=latest_entry.get("lowTime"),
    ) if latest_entry is not None else Latest.missing())
    return evaluate(meta, s5m, s1h, live, cfg, now=now)


def _evaluation_to_json(ev: Evaluation) -> dict:
    """Serialize an `Evaluation` to the `explain --json` contract.

    Machine-readable twin of `explain`'s Rich printout below -- the
    conformance suite (conformance/, the cross-language contract for the Go
    rewrite) drives `explain --json` as a black box, so every field the
    prose prints must also appear here, by the exact names given in the
    approved plan.
    """
    best = None
    if ev.best is not None:
        b = ev.best
        best = {
            "q": b.q,
            "buy": b.buy,
            "sell": b.sell,
            "qty": b.qty,
            "net_unit": b.net_unit,
            "e_profit": b.e_profit,
            "score": b.score,
            "slot_hours": b.slot_hours,
            "hold_h": b.rt.hold_h,
            "p_buy": {"p": b.p_buy.p, "lcb": b.p_buy.lcb, "n_eff": b.p_buy.n_eff},
            "p_sell": {"p": b.rt.est.p, "lcb": b.rt.est.lcb, "n_eff": b.rt.est.n_eff},
        }
    return {
        "item": {
            "id": ev.item.id,
            "name": ev.item.name,
            "limit": ev.item.limit,
            "members": ev.item.members,
        },
        "coverage_bid": ev.coverage_bid,
        "coverage_ask": ev.coverage_ask,
        "ou_source": ev.ou_source,
        # bool(...): some checks pass a numpy bool_ (from a numpy comparison
        # upstream in evaluate()), which stdlib json can't serialize even
        # though it prints identically to a real bool.
        "checks": [{"name": c.name, "passed": bool(c.passed), "detail": c.detail} for c in ev.checks],
        "best": best,
        "drift_per_horizon": ev.drift_per_horizon,
        "rejected": ev.rejected,
    }


@app.command()
def explain(
    item: str = typer.Argument(help="Item name (exact, case-insensitive) or id"),
    config: str = typer.Option(None, "--config", "-c", help="YAML config file (default: config.yaml if present)"),
    gold: int = typer.Option(None),
    slots: int = typer.Option(None),
    members: bool = typer.Option(None),
    json_output: bool = typer.Option(False, "--json", help="Print one JSON object instead of the Rich report"),
):
    """Show every filter's pass/fail and the fitted levels for one item.

    Uses the SAME evaluate() path `flip run` uses (divergence #5,
    plans/rewrite.md) -- no parallel fetch/scoring path.
    """
    cfg = _config(config, gold, slots, members)

    async def _explain():
        ev = await _evaluate_item(item, cfg)
        if ev is None:
            # No stdout at all in --json mode on failure -- a caller parsing
            # JSON must never have to distinguish "valid empty object" from
            # "not found" by content; the nonzero exit code is the signal.
            if not json_output:
                console.print(f"[red]Item not found in /mapping, or its timeseries fetch failed: {item!r}[/red]")
            raise typer.Exit(1)

        if json_output:
            print(json.dumps(_evaluation_to_json(ev)))
            return

        console.print(f"[bold]{ev.item.name}[/bold] (id {ev.item.id}, limit {ev.item.limit:,}) "
                      f"— {_wiki_url(ev.item.id)}")
        console.print(f"Coverage: bid {ev.coverage_bid:.0%}, ask {ev.coverage_ask:.0%} "
                      f"(mean-reversion fit: {ev.ou_source})")
        t = Table(title="Filter checks — full audit (Rule: checks never truncate)")
        t.add_column("check"); t.add_column("result"); t.add_column("detail")
        for c in ev.checks:
            t.add_row(c.name, "[green]PASS[/green]" if c.passed else "[red]FAIL[/red]", c.detail)
        console.print(t)
        if ev.best is not None:
            b = ev.best
            hold_str = f"{b.rt.hold_h:.1f}h" if b.rt.hold_h is not None else "-"
            console.print(f"Chosen q={b.q:.2f}: buy {b.buy:,} → "
                          f"sell {b.sell:,}, net/unit {b.net_unit:,.0f}, "
                          f"qty {b.qty:,}")
            console.print(
                f"  P(buy):      p_hat {b.p_buy.p:.0%}  "
                f"LCB {b.p_buy.lcb:.0%}  n_eff {b.p_buy.n_eff:.1f}\n"
                f"  P(sell|buy): p_hat {b.rt.est.p:.0%}  "
                f"LCB {b.rt.est.lcb:.0%}  n_eff {b.rt.est.n_eff:.1f}\n"
                f"  E[profit] (LCB): {_fmt_gp(b.e_profit)}  hold {hold_str}  "
                f"slot-hours {b.slot_hours:.1f}h  gp/slot-hr {_fmt_gp(b.score)}")
        drift_str = (f"{ev.drift_per_horizon:+.1f} gp/horizon"
                    if ev.drift_per_horizon is not None else "None (insufficient 1h history)")
        console.print(f"  drift_per_horizon: {drift_str}")
        if ev.rejected:
            console.print(f"[red]REJECTED at: {ev.rejected}[/red]")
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


# Backfill horizon for `flip collect` and `--status`'s gap count. Was the
# `backfill_hours` operator knob on main; now a code constant (Rule 4) — the
# store's derived path re-derives coverage from the data directly, so this
# only bounds how far back the collector looks for gaps to backfill.
COLLECT_BACKFILL_HOURS = 24.0


async def _collect(cfg: Config, backfill_hours: float):
    from .store import MIN_WINDOW_ROWS

    latest = latest_completed_window(clock.now())
    with MarketStore(cfg.db_path) as store:
        start = int(latest - backfill_hours * 3600)
        gaps = [
            ts
            for ts in store.derived_missing_windows(start, latest, MIN_WINDOW_ROWS)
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
                if len(data) < MIN_WINDOW_ROWS:
                    console.print(
                        f"[yellow]gap window {ts} came back empty/degraded "
                        f"({len(data)} rows); leaving it for re-collection[/yellow]"
                    )
                rows_inserted += store.insert_window(ts, data, MIN_WINDOW_ROWS)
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
        if len(latest_data) < MIN_WINDOW_ROWS:
            console.print(
                f"[yellow]latest window {latest} came back empty/degraded "
                f"({len(latest_data)} rows); leaving it for re-collection[/yellow]"
            )
        rows_inserted += store.insert_window(latest, latest_data, MIN_WINDOW_ROWS)
        fetched += 1

        gaps_remaining = len(store.derived_missing_windows(start, latest, MIN_WINDOW_ROWS))
        console.print(
            f"[dim]collect: {fetched} windows fetched, {rows_inserted} rows inserted, "
            f"{gaps_remaining} gaps remaining[/dim]"
        )


def _status_summary(cfg: Config) -> dict:
    """The facts behind `collect --status`, gathered once and shared by both
    the Rich printout and `--json` so the two can never disagree.

    `gaps_24h` is always a fixed last-24h window -- distinct from the prose
    line's `COLLECT_BACKFILL_HOURS` gap count -- because it must match what
    `--strict` actually gates on (also a fixed 24h window, below).
    """
    from .store import MIN_WINDOW_ROWS

    with MarketStore(cfg.db_path) as store:
        summary = store.derived_coverage_summary()
        latest = latest_completed_window(clock.now())
        start_backfill = int(latest - COLLECT_BACKFILL_HOURS * 3600)
        gap_count = (
            len(store.derived_missing_windows(start_backfill, latest, MIN_WINDOW_ROWS))
            if summary["first_ts"] else len(range(start_backfill, latest + 1, BUCKET_SECONDS))
        )
        start_24h = int(latest - 24 * 3600)
        gaps_24h = (
            len(store.derived_missing_windows(start_24h, latest, MIN_WINDOW_ROWS))
            if summary["first_ts"] else len(range(start_24h, latest + 1, BUCKET_SECONDS))
        )
    return {**summary, "gap_count": gap_count, "gaps_24h": gaps_24h}


def _print_status(cfg: Config):
    summary = _status_summary(cfg)
    if summary["first_ts"] is None:
        console.print("[yellow]No windows collected yet.[/yellow]")
        return

    first_dt = datetime.fromtimestamp(summary["first_ts"], tz=timezone.utc)
    last_dt = datetime.fromtimestamp(summary["last_ts"], tz=timezone.utc)
    console.print(
        f"First window: {first_dt.isoformat()}  Last window: {last_dt.isoformat()}\n"
        f"Windows: {summary['window_count']:,} / {summary['expected_window_count']:,} "
        f"({summary['coverage']:.1%} coverage)  Rows: {summary['row_count']:,}\n"
        f"Gaps in last {COLLECT_BACKFILL_HOURS:g}h: {summary['gap_count']:,}"
    )


def _status_to_json(summary: dict) -> dict:
    return {
        "first_ts": summary["first_ts"],
        "last_ts": summary["last_ts"],
        "windows": summary["window_count"],
        "windows_expected": summary["expected_window_count"],
        "coverage": summary["coverage"],
        "rows": summary["row_count"],
        "gaps_24h": summary["gaps_24h"],
    }


@app.command()
def collect(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file (default: config.yaml if present)"),
    backfill_hours: float = typer.Option(None, help="Backfill horizon override (hours)"),
    status: bool = typer.Option(False, "--status", help="Print coverage and exit; no network"),
    strict: bool = typer.Option(False, "--strict", help="Exit 1 if last 24h has gaps (with --status)"),
    json_output: bool = typer.Option(False, "--json", help="Print one JSON object instead of the Rich report (with --status)"),
):
    """Snapshot the full-market /5m endpoint into the local DB, backfilling
    gaps. Coverage/missing-window detection is DERIVED from `five_minute`
    directly (divergence #8, plans/rewrite.md) -- no `collected_windows`
    bookkeeping."""
    cfg = _config(config, None, None, None)
    backfill = backfill_hours if backfill_hours is not None else COLLECT_BACKFILL_HOURS

    if status:
        summary = _status_summary(cfg)
        if json_output:
            print(json.dumps(_status_to_json(summary)))
        else:
            _print_status(cfg)
        if strict and summary["gaps_24h"] > 0:
            raise typer.Exit(1)
        return

    asyncio.run(_collect(cfg, backfill))


def _graded_row_to_json(g) -> dict:
    """One graded suggestion, in the same 19 fields/names as the `--csv`
    writer below -- kept in lockstep with it deliberately (see
    `_evaluation_to_json`'s docstring) since both are read by the
    conformance suite (conformance/, the cross-language contract for the Go
    rewrite)."""
    s = g.sug
    realized_hold = (
        round((g.sell_touch_ts - g.buy_touch_ts) / 3600.0, 2)
        if g.buy_touch_ts is not None and g.sell_touch_ts is not None else None)
    return {
        "run_ts": s["run_ts"], "item": s["name"], "id": s["item_id"],
        "buy": s["buy_price"], "sell": s["sell_price"], "qty": s["qty"],
        "status": g.status, "p_buy": s["p_buy"], "p_sell": s["p_sell"],
        "p_buy_lcb": s.get("p_buy_lcb"), "p_sell_lcb": s.get("p_sell_lcb"),
        "ess_buy": s.get("ess_buy"), "ess_sell": s.get("ess_sell"),
        "sell_window_hours": s.get("sell_window_hours"),
        "expected_hold_h": s.get("expected_hold_h"),
        "realized_hold_h": realized_hold,
        "e_profit": round(s["e_profit"]), "realized_profit": round(g.realized_profit),
        "coverage": round(g.coverage, 3),
    }


def _calibration_to_json(sem: int, summ: dict) -> dict:
    return {
        "semantics": sem,
        "scored": summ["n"],
        "no_data": summ["no_data"],
        "p_buy_pred": summ["pred_p_buy"],
        "p_buy_real": summ["real_p_buy"],
        "p_sell_pred": summ["pred_p_sell"],
        "p_sell_real": summ["real_p_sell"],
        "hold_pred": summ["pred_hold_h"],
        "hold_real": summ["real_hold_h"],
        "profit_expected": summ["expected_profit"],
        "profit_realized": summ["realized_profit"],
    }


@app.command()
def grade(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file (default: config.yaml if present)"),
    since_hours: float = typer.Option(None, help="Only grade runs from the last N hours"),
    csv_out: str = typer.Option(None, "--csv", help="Also write per-suggestion grades to CSV"),
    json_output: bool = typer.Option(False, "--json", help="Print one JSON object instead of the Rich report"),
):
    """Score past journaled suggestions against collected 5m data.

    Requires `flip collect` to have coverage over each suggestion's horizon.
    Shows per-suggestion outcomes plus predicted-vs-realized calibration,
    grouped by `runs.semantics` (Definitions, plans/rewrite.md) so strata
    whose journaled columns mean different things are never averaged
    together. Reads suggestions from journal.db, not market.db.
    """
    from .grade import calibration_by_semantics, calibration_summary, grade_all

    cfg = _config(config, None, None, None)
    graded, pending = grade_all(cfg, since_hours=since_hours)
    if not graded and not pending:
        if json_output:
            # Still a valid, complete JSON object -- exit 0 either way, since
            # "no suggestions yet" is not an error condition.
            print(json.dumps({"rows": [], "calibration": [], "pending": 0}))
        else:
            console.print("[yellow]No journaled suggestions found. Run `flip run` first.[/yellow]")
        return

    if json_output:
        by_sem = calibration_by_semantics(graded, cfg)
        calibration = [
            _calibration_to_json(sem, summ)
            for sem, summ in sorted(by_sem.items()) if summ["n"]
        ]
        print(json.dumps({
            "rows": [_graded_row_to_json(g) for g in graded],
            "calibration": calibration,
            "pending": len(pending),
        }))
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

    by_sem = calibration_by_semantics(graded, cfg)
    for sem in sorted(by_sem):
        summ = by_sem[sem]
        if not summ["n"]:
            continue
        pred_hold = summ.get("pred_hold_h")
        real_hold = summ.get("real_hold_h")
        hold_line = (
            f"  Hold: predicted "
            f"{pred_hold:.1f}h" if pred_hold is not None else "  Hold: predicted -"
        ) + (
            f"  realized {real_hold:.1f}h" if real_hold is not None else "  realized -"
        ) + " (median over filled round trips)\n"
        console.print(
            f"Calibration (semantics {sem}) over {summ['n']} scored suggestions "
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
    config: str = typer.Option(None, "--config", "-c", help="YAML config file (default: config.yaml if present)"),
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
    config: str = typer.Option(None, "--config", "-c", help="YAML config file (default: config.yaml if present)"),
    host: str = typer.Option("127.0.0.1", help="Bind host"),
    port: int = typer.Option(8000, help="Bind port"),
    journal_path: str = typer.Option(
        None, "--journal-path",
        help="Journal DB path (overrides config.journal_path; default data/journal.db)."),
    plugin_file: str = typer.Option(
        None, help="Path to the Flip Copilot plugin's live offer JSON "
                    "(default ~/.runelite/flipcopilot/trades.json)"),
    backup_file: str = typer.Option(
        None, help="Path to the Flip Copilot plugin's backup offer JSON "
                    "(default ~/.runelite/flipcopilot/trades.backup.json); "
                    "pass '' to skip"),
):
    """Start the flip trade-log web app (FastAPI + built React SPA)."""
    import uvicorn

    from .tradelog.offers import DEFAULT_BACKUP_PATH, DEFAULT_LIVE_PATH
    from .tradelog.web import create_app

    cfg = _config(config, None, None, None)
    # The offer/override ledgers live in journal.db (Rule 6); explicit
    # --journal-path wins over config.journal_path.
    db = journal_path or cfg.journal_path
    live = plugin_file or DEFAULT_LIVE_PATH
    backup = DEFAULT_BACKUP_PATH if backup_file is None else (backup_file or None)

    web_app = create_app(db_path=db, live_path=live, backup_path=backup, cfg=cfg)
    console.print(f"[dim]Serving on http://{host}:{port} — plugin file: {live}[/dim]")
    uvicorn.run(web_app, host=host, port=port)


@app.command(name="migrate-journal")
def migrate_journal_cmd(
    config: str = typer.Option(None, "--config", "-c", help="YAML config file (default: config.yaml if present)"),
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
