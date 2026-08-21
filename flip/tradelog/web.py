"""FastAPI app: serves the flip trade log SPA and its API.

`flip web` starts this app, which imports the Flipping Utilities plugin JSON
(live + backup) into `ge_offers` on startup and then serves both the API and
the built React SPA (web/dist) at `/`.

Phase 3 (plans/rewrite.md): the offer/override tables live in `data/journal.db`
(the irreplaceable operator record), so `create_app`'s `db_path` defaults to
`DEFAULT_JOURNAL_PATH`. `flip web` passes `cfg.journal_path`. Pointing it at
`market.db` (the old default) would silently create empty tables in the wrong
file and orphan the migrated rows.
"""

from __future__ import annotations

import asyncio
import logging
from pathlib import Path

from fastapi import Body, FastAPI, HTTPException, Query
from fastapi.staticfiles import StaticFiles

from .. import clock, tax
from ..config import Config
from ..evaluate import allocate_live, cap_quote_to_budget
from .matching import TaxRules, build_timeseries, filter_lots, match_offers, rank_items, summarize
from .offers import (
    DEFAULT_BACKUP_PATH,
    DEFAULT_JOURNAL_PATH,
    DEFAULT_LIVE_PATH,
    VALID_OVERRIDES,
    OfferImportError,
    OfferStore,
    OverrideStore,
    flatten_offer_record,
    import_offers,
)

logger = logging.getLogger(__name__)

# flip/tradelog/web.py -> parents: tradelog, flip, <repo root>. The built SPA
# lives at the repo root's web/dist, not flip/web/dist -- an earlier version
# of this path was one `.parent` short, so `/` always 500'd (never caught
# because nothing exercised it as a black box; see conformance/).
WEB_DIST = Path(__file__).resolve().parent.parent.parent / "web" / "dist"

# How often the background scheduler reruns the full fetch/evaluate pipeline
# to refresh `/api/live-shortlist` (plan: runelite-plugin.md Commit 5).
# `flip collect`'s own cadence is the freshness ceiling for market.db, so
# matching it here means the shortlist's ITEM SCORES never refresh faster
# than their own data can move. This does NOT throttle remaining_gold/
# remaining_slots/recent_buys -- those are cheap (no wiki fetch) and are
# re-resolved and reapplied to the last evaluated item set immediately on
# every offer push/import (see `_refresh_live_budget`), not just on this
# tick.
LIVE_SHORTLIST_INTERVAL_SECONDS = 300


def _serialize_shortlist(shortlist_pairs, offer_store: OfferStore | None = None) -> list[dict]:
    """`(Evaluation, Quote)` pairs -> JSON-able rows for `/api/live-shortlist`,
    mirroring `_print_shortlist`'s columns (`flip/cli.py`).

    `insta_buy`/`insta_sell` are the wiki's own last-trade prices (Evaluation's
    `latest_high`/`latest_low`), not the fitted `buy`/`sell` suggestion --
    shown alongside it in the RuneLite plugin so the operator can see how far
    the suggestion sits from what actually last traded. `last_buy_price`/
    `last_sell_price` are the operator's own most recent offers for the item
    (pre-tax, from `offer_store`), or null for every row when `offer_store`
    isn't given (unit tests that don't need a real journal.db).
    """
    return [
        {
            "item_id": ev.item.id,
            "name": ev.item.name,
            "buy": quote.buy,
            "sell": quote.sell,
            "qty": quote.qty,
            "net_unit": quote.net_unit,
            "e_profit": quote.e_profit,
            "score": quote.score,
            "insta_buy": ev.latest_high,
            "insta_sell": ev.latest_low,
            "last_buy_price": offer_store.last_buy_price(ev.item.id) if offer_store is not None else None,
            "last_sell_price": offer_store.last_sell_price(ev.item.id) if offer_store is not None else None,
        }
        for ev, quote in shortlist_pairs
        if ev is not None
    ]


def create_app(
    db_path: str = DEFAULT_JOURNAL_PATH,
    live_path: str = DEFAULT_LIVE_PATH,
    backup_path: str | None = DEFAULT_BACKUP_PATH,
    cfg: Config | None = None,
) -> FastAPI:
    """`cfg`, if given, starts the background live-shortlist scheduler (Commit
    5) against that config. Left `None` in tests that don't need it -- a real
    `cfg` would rerun the full fetch/evaluate pipeline against the live wiki
    API on every startup, which integration tests must never do implicitly.
    """
    app = FastAPI(title="Flip Trading Frontend")
    app.state.db_path = db_path
    app.state.live_path = live_path
    app.state.backup_path = backup_path
    app.state.live_shortlist = {
        "run_id": None, "generated_at": None, "items": [],
        "remaining_gold": None, "remaining_slots": None, "open_offers": None,
    }
    # The RuneLite plugin's last-reported REAL inventory coin count (POST
    # /api/gold), used AS-IS for remaining_gold on the live/web path instead
    # of the static `available_gold` config ceiling -- see
    # `_resolve_remaining_gold`. None until the plugin's first report lands
    # (or forever, for a server started without a `cfg`/live scheduler, or
    # against an older plugin build that doesn't push gold), in which case
    # the config-derived remaining_gold is used as before.
    app.state.live_gold = None
    # The full pipeline's last passing (evaluate()-cleared) items, kept so
    # `_refresh_live_budget` can re-rank/re-size them against a fresh
    # remaining_gold/remaining_slots without re-fetching or re-evaluating.
    app.state.live_shortlist_passed = []
    # Canonical flip.tax rules (tax is not an operator knob), so the web P/L
    # matches the suggestion engine.
    tax_rules = TaxRules()

    def _import() -> dict:
        try:
            with OfferStore(db_path) as store:
                result = import_offers(store, live_path=live_path, backup_path=backup_path)
            # A world hop, a manual Refresh, or the plugin catching up after a
            # crash can all change which offers are open -- re-fit the last
            # evaluated item set to whatever gold/slots that leaves right now,
            # rather than waiting for the next full-pipeline tick.
            _refresh_live_budget()
            return result
        except OfferImportError:
            raise
        except Exception as exc:
            # A hard boundary: both callers below (startup, which must
            # degrade rather than crash the server, and the Refresh
            # endpoint, which must return a 400 rather than an unhandled
            # 500) only know how to handle OfferImportError. Anything else
            # -- a locked/corrupt journal.db, an integrity violation, a
            # structurally malformed plugin JSON -- gets wrapped so neither
            # caller can be blindsided by an exception type it doesn't
            # catch.
            raise OfferImportError(f"Import failed: {exc}") from exc

    @app.on_event("startup")
    def _startup_import() -> None:
        try:
            result = _import()
            logger.info(
                "Imported %d offers from plugin JSON (live count %d)",
                result["offers_processed"], result["live_offer_count"],
            )
        except OfferImportError as exc:
            # Don't crash the server: the ledger can still be viewed (likely
            # empty) and the user can fix the plugin file path and hit
            # Refresh, which re-runs the same import.
            logger.warning("Startup import failed: %s", exc)

    def _resolve_remaining_gold(config_remaining_gold: int) -> int:
        """The live/web path's remaining_gold: the plugin's last-reported
        REAL inventory coin count if one has ever landed, else the
        config-derived `available_gold - committed_gold` fallback computed
        by `_live_remaining` (pre-gold-reporting behavior, and what a server
        with no plugin talking to it, or an older plugin build, still gets).

        The live figure REPLACES rather than further reduces the
        config-derived one: an open buy offer already deducts its cost from
        the inventory the instant it's placed, so the reported coin count is
        already net of anything committed to open offers -- subtracting
        `committed_gold` again would double-count it. Only the CLI (`flip
        run --live` with no running game client to ask) keeps using
        `available_gold` as its budget ceiling; that path never calls this.
        """
        live_gold = app.state.live_gold
        return live_gold if live_gold is not None else config_remaining_gold

    async def _live_shortlist_loop(cfg: Config) -> None:
        # Local import: flip.cli doesn't import this module at module scope
        # (only inside its own `web` command), so this stays a one-way edge.
        from ..cli import _live_remaining, _run_pipeline

        while True:
            try:
                # This IS the RuneLite plugin's real "what do I do right now"
                # panel -- the operator is actively spending gold and filling
                # slots as they go, so it must use session mode
                # (`allocate_live`, same as CLI `run --live`), not the
                # research-oriented browse leaderboard `flip run` (no
                # `--live`) uses by default.
                remaining_gold, remaining_slots, summary = _live_remaining(
                    cfg, journal_path=db_path, live_path=live_path, backup_path=backup_path)
                remaining_gold = _resolve_remaining_gold(remaining_gold)
                evaluated, shortlist_pairs, _sells = await _run_pipeline(
                    cfg, remaining_gold=remaining_gold, remaining_slots=remaining_slots,
                    recent_buys=summary["recent_buys"])
                with OfferStore(db_path) as store:
                    items = _serialize_shortlist(shortlist_pairs, store)
                # Kept so `_refresh_live_budget` can re-rank/re-size THESE
                # items against a fresher budget in between ticks, without
                # re-running the expensive fetch/evaluate above.
                app.state.live_shortlist_passed = [e for e in evaluated if e.rejected is None]
                app.state.live_shortlist = {
                    "run_id": int(clock.now()),
                    "generated_at": clock.now(),
                    "items": items,
                    "remaining_gold": remaining_gold,
                    "remaining_slots": remaining_slots,
                    "open_offers": summary["open_offers"],
                }
            except Exception:
                # A failed refresh (wiki API hiccup, etc) must not kill the
                # loop -- the next tick tries again, and until then the
                # endpoint keeps serving the last good cache.
                logger.exception("Live shortlist refresh failed")
            try:
                # Piggybacks on this same always-on loop rather than a
                # separate daemon: `flip web` is already the one long-running
                # process (CLAUDE.md), and this check is cheap (reads
                # `market.db`, no network). Isolated from the shortlist
                # refresh above so a notify bug never blocks the shortlist
                # from updating.
                from ..notify import check_and_notify
                from ..store import MarketStore
                with OfferStore(db_path) as offer_store, MarketStore(cfg.db_path) as market_store:
                    check_and_notify(offer_store, market_store)
            except Exception:
                logger.exception("Probable-fill notification check failed")
            await asyncio.sleep(LIVE_SHORTLIST_INTERVAL_SECONDS)

    def _refresh_live_budget() -> None:
        """Re-fit the last full pipeline's passing items against a FRESH
        remaining_gold/remaining_slots/recent_buys, without re-fetching or
        re-evaluating anything -- cheap enough to call the instant an offer
        is pushed or imported, instead of waiting up to
        `LIVE_SHORTLIST_INTERVAL_SECONDS` for the next scheduler tick to
        notice a trade completed or the operator's gold moved. This is the
        fix for the shortlist not reacting to a fill: `ge_offers` updates
        the moment `OfferPusher` posts a finished offer (and `live_gold` the
        moment the plugin reports a coin-count change, `POST /api/gold`),
        but until this ran, nothing re-derived remaining_gold/remaining_slots
        from that until the next full tick.

        A no-op before the scheduler's first tick has populated
        `live_shortlist_passed`, and always a no-op when the server was
        started without a `cfg` (no evaluate() pipeline to re-fit).
        `run_id`/`generated_at` are deliberately left untouched -- the
        RuneLite plugin resets its skip pointer on a new `run_id`
        (plans/runelite-plugin.md Commit 6), and a budget-only refresh must
        not trigger that, since the item scores/prices are still from the
        last full pipeline run and only qty/e_profit/score/remaining_* can
        have changed.
        """
        if cfg is None:
            return
        passed = app.state.live_shortlist_passed
        if not passed:
            return
        # Local import: flip.cli doesn't import this module at module scope
        # (only inside its own `web` command), matching `_live_shortlist_loop`
        # above -- keeps this a one-way edge.
        from ..cli import _live_remaining

        remaining_gold, remaining_slots, summary = _live_remaining(
            cfg, journal_path=db_path, live_path=live_path, backup_path=backup_path)
        remaining_gold = _resolve_remaining_gold(remaining_gold)
        shortlist_pairs = allocate_live(passed, cfg, remaining_gold, remaining_slots,
                                         recent_buys=summary["recent_buys"])
        with OfferStore(db_path) as store:
            items = _serialize_shortlist(shortlist_pairs, store)
        app.state.live_shortlist = {
            **app.state.live_shortlist,
            "items": items,
            "remaining_gold": remaining_gold,
            "remaining_slots": remaining_slots,
            "open_offers": summary["open_offers"],
        }

    @app.on_event("startup")
    async def _startup_live_shortlist() -> None:
        if cfg is not None:
            app.state.live_shortlist_task = asyncio.create_task(_live_shortlist_loop(cfg))

    @app.on_event("shutdown")
    async def _shutdown_live_shortlist() -> None:
        task = getattr(app.state, "live_shortlist_task", None)
        if task is not None:
            task.cancel()

    @app.get("/api/tax-config")
    def api_tax_config():
        """GE tax constants, straight from flip/tax.py (not an operator knob).

        Lets the RuneLite plugin port the break-even arithmetic into Java
        without hardcoding values that could drift from this module.
        """
        return {
            "tax_rate": tax.TAX_RATE,
            "tax_cap_per_item": tax.TAX_CAP_PER_ITEM,
            "tax_min_price": tax.TAX_MIN_PRICE,
            "exempt_item_ids": sorted(tax.DEFAULT_EXEMPT_IDS),
        }

    @app.get("/api/last-buy/{item_id}")
    def api_last_buy(item_id: int):
        """Most recent buy price for `item_id`, or null if never bought.

        Backs the RuneLite plugin's sell-screen break-even highlight: it
        needs "what did I last pay", not an averaged FIFO cost basis, so
        this reads `ge_offers` directly (OfferStore.last_buy_price) rather
        than going through matching.py's lot matcher.
        """
        with OfferStore(db_path) as store:
            price = store.last_buy_price(item_id)
        return {"item_id": item_id, "last_buy_price": price}

    @app.get("/api/live-shortlist")
    def api_live_shortlist():
        """The background scheduler's latest cached shortlist (Commit 5).

        `items` is a session-mode shopping list (`allocate_live`, same as CLI
        `run --live`): sized to fit TOGETHER in `remaining_gold`/
        `remaining_slots` (gold/slots left after `open_offers` currently-open
        GE offers) AND each item's own remaining buy-limit capacity (full
        limit minus units already bought in the trailing 4h window), not the
        research-oriented browse leaderboard `flip run` (no `--live`) shows.
        The full evaluate() pipeline behind `items`' scores/prices only
        reruns every `LIVE_SHORTLIST_INTERVAL_SECONDS`, but `remaining_gold`/
        `remaining_slots`/`open_offers` are re-resolved and reapplied
        immediately on every offer push or import too (`_refresh_live_budget`),
        so completing a trade shows up here right away, not on a 5-minute
        delay. `run_id`/`generated_at` are null and `items` is
        empty until the first scheduler tick lands (or always, if the server
        was started without a `cfg` and the scheduler never runs). Returns
        the full cached shortlist, not just the top row, so a future skip
        feature can page through it client-side without a second endpoint.
        """
        return app.state.live_shortlist

    @app.get("/api/quote/{item_id}")
    async def api_quote(item_id: int):
        """On-demand buy/sell/qty suggestion for one item, independent of the
        live shortlist.

        Backs the RuneLite plugin's "viewing item" panel
        (plans/runelite-plugin.md): the operator can have a "Set up offer"
        screen open for an item that isn't shortlisted at all (e.g. bird
        nests picked up from birdhouses, being offloaded), and the plugin
        still wants a suggested price/quantity for it. Runs the SAME
        evaluate() path `flip explain`/`flip run` use (via `_evaluate_item`)
        so the number shown here always matches what the CLI would say -- no
        parallel scoring path. `rejected` names the first failing filter
        check (None if the item would itself pass every gate) so the plugin
        can flag an unvetted price rather than presenting it as a vetted
        recommendation. `insta_buy`/`insta_sell`/`last_buy_price`/
        `last_sell_price` mean the same thing as in `_serialize_shortlist`
        (flip/tradelog/web.py) -- the wiki's own last-trade prices and the
        operator's own most recent offers (pre-tax), shown alongside the
        fitted suggestion.

        `qty`/`e_profit`/`score` are LIVE-CAPPED, same as `/api/live-shortlist`:
        `full_qty` is the raw, uncapped `evaluate()` size, `qty` is scaled down
        (via `cap_quote_to_budget`) to fit gold AND the buy-limit capacity
        still free right now -- gold from the plugin's last-reported real
        inventory coin count (`_resolve_remaining_gold`, falling back to the
        config-derived figure if the plugin has never reported), slots from
        the operator's currently-open GE offers, buy limit from
        `remaining_buy_limit` (the item's full limit
        minus units already bought in the trailing 4h window) -- forced to 0
        outright if no slot is free at all, since NO trade can be placed then
        regardless of gold or buy limit. `live_capped` is `True` whenever
        `qty != full_qty`. `buy`/`sell`/`net_unit` are never capped -- always
        the raw fitted prices, shown as reference even when `qty` is 0.
        `rejected` (structural evaluate() verdict) and `live_capped`
        (budget/slot/buy-limit fit) are orthogonal.
        """
        if cfg is None:
            raise HTTPException(status_code=503, detail="Server started without a config; no evaluate() pipeline available")
        # Local import: flip.cli doesn't import this module at module scope
        # (only inside its own `web` command), matching `_live_shortlist_loop`
        # above -- keeps this a one-way edge.
        from ..cli import _evaluate_item, _live_remaining

        ev = await _evaluate_item(str(item_id), cfg)
        if ev is None:
            raise HTTPException(status_code=404, detail=f"Unknown item id: {item_id}")

        remaining_gold, remaining_slots, summary = _live_remaining(
            cfg, journal_path=db_path, live_path=live_path, backup_path=backup_path)
        remaining_gold = _resolve_remaining_gold(remaining_gold)
        remaining_buy_limit = max(0, ev.item.limit - summary["recent_buys"].get(ev.item.id, 0))

        b = ev.best
        if b is None:
            full_qty = qty = e_profit = score = None
            live_capped = False
        elif remaining_slots <= 0:
            full_qty, qty, e_profit, score = b.qty, 0, 0.0, 0.0
            live_capped = True
        else:
            full_qty = b.qty
            capped = cap_quote_to_budget(ev, b, remaining_gold, cfg, limit=remaining_buy_limit)
            if capped is None:
                qty, e_profit, score = 0, 0.0, 0.0
            else:
                qty, e_profit, score = capped.qty, capped.e_profit, capped.score
            live_capped = qty != full_qty

        with OfferStore(db_path) as store:
            last_buy = store.last_buy_price(ev.item.id)
            last_sell = store.last_sell_price(ev.item.id)
        return {
            "item_id": ev.item.id,
            "name": ev.item.name,
            "buy": b.buy if b is not None else None,
            "sell": b.sell if b is not None else None,
            "qty": qty,
            "net_unit": b.net_unit if b is not None else None,
            "e_profit": e_profit,
            "score": score,
            "full_qty": full_qty,
            "live_capped": live_capped,
            "rejected": ev.rejected,
            "insta_buy": ev.latest_high,
            "insta_sell": ev.latest_low,
            "last_buy_price": last_buy,
            "last_sell_price": last_sell,
            "remaining_gold": remaining_gold,
            "remaining_slots": remaining_slots,
            "open_offers": summary["open_offers"],
            "remaining_buy_limit": remaining_buy_limit,
        }

    @app.post("/api/import")
    def api_import():
        try:
            return _import()
        except OfferImportError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @app.post("/api/gold")
    def api_push_gold(payload: dict = Body(...)):
        """Push endpoint for the RuneLite plugin's real, currently-spendable
        gold (coins in the inventory -- see `FlipCopilotPlugin.
        reportGoldIfChanged`), sent whenever it changes. Replaces the static
        `available_gold` config ceiling for `/api/live-shortlist`/
        `/api/quote` (`_resolve_remaining_gold`): the CLI's `available_gold`
        is a budget an operator sets by hand and lets go stale, but the
        plugin can just tell the server what's actually in the bank.
        Re-fits the cached live shortlist immediately (`_refresh_live_budget`)
        so a gold change shows up without waiting for the next scheduler tick,
        same as `POST /api/offers`.
        """
        gold = payload.get("gold")
        if not isinstance(gold, int) or isinstance(gold, bool) or gold < 0:
            raise HTTPException(status_code=400, detail="gold must be a non-negative integer")
        app.state.live_gold = gold
        _refresh_live_budget()
        return {"gold": gold}

    @app.post("/api/offers")
    def api_push_offers(payload: list = Body(...)):
        """Push endpoint for the RuneLite plugin: upserts finished offers the
        moment they happen, instead of waiting for the next `/api/import`
        (server startup, or a manual Refresh) to notice them. Also re-fits
        `/api/live-shortlist`'s cached items to the gold/slots this batch
        just freed or committed (`_refresh_live_budget`), so completing a
        trade is reflected right away instead of on the next background
        scheduler tick (up to `LIVE_SHORTLIST_INTERVAL_SECONDS` later).

        Body: a JSON array of `{id, name, offer: {...}}` entries -- the same
        per-trade shape `trades.json`'s `h.sO[]` entries use, just one offer
        at a time. Tolerant of malformed entries (same convention as
        `parse_plugin_json`): skips and logs them rather than rejecting the
        whole batch.

        `store.upsert_offers` is left unguarded -- a genuine DB-layer failure
        (locked/corrupt journal.db) surfaces as an unhandled 500, which the
        RuneLite plugin's OfferPusher treats as "retry the same entries
        later" (they stay queued client-side either way). A `try/except`
        here wouldn't change that retry behavior, only whether the failure
        is a clean 500 or a swallowed one -- left as a 500 so it's visible
        in the server log instead of silently returning `{"accepted": 0}`.
        """
        rows = []
        for entry in payload:
            if not isinstance(entry, dict):
                continue
            offer = entry.get("offer")
            if not isinstance(offer, dict):
                continue
            row = flatten_offer_record(entry.get("id"), entry.get("name", ""), offer)
            if row is not None:
                rows.append(row)
        with OfferStore(db_path) as store:
            accepted = store.upsert_offers(rows, imported_at=int(clock.now()))
        if accepted < len(payload):
            logger.warning("Push accepted %d/%d offers (some entries were malformed)", accepted, len(payload))
        else:
            logger.info("Pushed %d/%d offers accepted", accepted, len(payload))
        if accepted:
            _refresh_live_budget()
        return {"accepted": accepted}

    def _load_offers_and_overrides() -> tuple[list[dict], dict[str, str], set[str], set[str]]:
        """Read the ledger + all overrides once. Returns (offers, override map,
        not_flip uuid set, force_flip uuid set). Both sets are what every
        DERIVED endpoint threads into `match_offers` -- identically -- so the
        log, graph, and top earners always agree under overrides."""
        with OfferStore(db_path) as store:
            offers = store.all_offers()
        with OverrideStore(db_path) as ostore:
            overrides = ostore.all_overrides()
        not_flip = {u for u, ov in overrides.items() if ov == "not_flip"}
        force_flip = {u for u, ov in overrides.items() if ov == "force_flip"}
        return offers, overrides, not_flip, force_flip

    @app.get("/api/offers")
    def api_offers():
        with OfferStore(db_path) as store:
            offers = store.all_offers()
        with OverrideStore(db_path) as ostore:
            overrides = ostore.all_overrides()
        # Stamp each row with its override (or None) so the raw ledger can
        # badge/dim overridden offers and offer clear/toggle controls.
        for o in offers:
            o["override"] = overrides.get(o["uuid"])
        return offers

    @app.get("/api/flips")
    def api_flips(
        item: str | None = Query(
            None, description="Filter by item name substring (case-insensitive) or exact item id"
        ),
        # Matching always runs over full history so FIFO cost basis is
        # stable; only the resulting lots are range-filtered by
        # sell-completion time (the profit-recognition anchor).
        start: int | None = Query(None, description="epoch seconds, inclusive lower bound on sell-completion time"),
        end: int | None = Query(None, description="epoch seconds, inclusive upper bound on sell-completion time"),
    ):
        offers, _, not_flip, force_flip = _load_offers_and_overrides()
        result = match_offers(
            offers, excluded_uuids=not_flip, tax_rules=tax_rules,
            force_flip_uuids=force_flip,
        )
        lots = filter_lots(
            result.lots,
            item=item,
            start_ms=start * 1000 if start is not None else None,
            end_ms=end * 1000 if end is not None else None,
        )
        return summarize(lots)

    @app.get("/api/timeseries")
    def api_timeseries(
        # Same epoch-SECONDS convention as /api/flips. No `item` param: the
        # global range is the only thing that scopes the graph (per plan
        # Architectural decisions -- item filter is trade-log-only).
        start: int | None = Query(None, description="epoch seconds, inclusive lower bound"),
        end: int | None = Query(None, description="epoch seconds, inclusive upper bound"),
    ):
        offers, _, not_flip, force_flip = _load_offers_and_overrides()
        result = match_offers(
            offers, excluded_uuids=not_flip, tax_rules=tax_rules,
            force_flip_uuids=force_flip,
        )
        start_ms = start * 1000 if start is not None else None
        end_ms = end * 1000 if end is not None else None
        return build_timeseries(
            result.lots,
            result.unmatched_buys,
            result.unmatched_sells,
            start_ms=start_ms,
            end_ms=end_ms,
            tax_rules=tax_rules,
        )

    @app.get("/api/top-items")
    def api_top_items(
        # Same epoch-SECONDS convention as /api/flips and /api/timeseries. No
        # `item` param: this view IS the per-item breakdown (per plan
        # Architectural decisions -- item filter is trade-log-only).
        start: int | None = Query(None, description="epoch seconds, inclusive lower bound on sell-completion time"),
        end: int | None = Query(None, description="epoch seconds, inclusive upper bound on sell-completion time"),
    ):
        offers, _, not_flip, force_flip = _load_offers_and_overrides()
        result = match_offers(
            offers, excluded_uuids=not_flip, tax_rules=tax_rules,
            force_flip_uuids=force_flip,
        )
        lots = filter_lots(
            result.lots,
            start_ms=start * 1000 if start is not None else None,
            end_ms=end * 1000 if end is not None else None,
        )
        return {"items": rank_items(lots)}

    @app.put("/api/overrides/{uuid}")
    def api_set_override(uuid: str, payload: dict = Body(...)):
        """Set or clear a manual reclassification for one offer.

        Body: {"override": "not_flip" | "force_flip" | null}. null clears the
        override (restoring the default heuristic classification). 404 if the
        uuid is not a known offer; 422 if the override value is invalid.
        """
        import time

        if "override" not in payload:
            raise HTTPException(status_code=422, detail="Body must include 'override'")
        override = payload["override"]
        if override is not None and override not in VALID_OVERRIDES:
            raise HTTPException(
                status_code=422,
                detail=f"Invalid override {override!r}; expected one of {list(VALID_OVERRIDES)} or null",
            )
        with OfferStore(db_path) as store:
            if not store.offer_exists(uuid):
                raise HTTPException(status_code=404, detail=f"Unknown offer uuid: {uuid}")
        with OverrideStore(db_path) as ostore:
            ostore.set_override(uuid, override, int(time.time()))
        return {"uuid": uuid, "override": override}

    if WEB_DIST.is_dir():
        app.mount("/", StaticFiles(directory=str(WEB_DIST), html=True), name="spa")
    else:
        @app.get("/")
        def _missing_build():
            raise HTTPException(
                status_code=500,
                detail=f"Frontend build not found at {WEB_DIST}. Run `npm run build` in web/.",
            )

    return app


app = create_app()
