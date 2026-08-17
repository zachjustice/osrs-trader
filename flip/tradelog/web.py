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

import logging
from pathlib import Path

from fastapi import Body, FastAPI, HTTPException, Query
from fastapi.staticfiles import StaticFiles

from .. import tax
from .matching import TaxRules, build_timeseries, filter_lots, match_offers, rank_items, summarize
from .offers import (
    DEFAULT_BACKUP_PATH,
    DEFAULT_JOURNAL_PATH,
    DEFAULT_LIVE_PATH,
    VALID_OVERRIDES,
    OfferImportError,
    OfferStore,
    OverrideStore,
    import_offers,
)

logger = logging.getLogger(__name__)

WEB_DIST = Path(__file__).resolve().parent.parent / "web" / "dist"


def create_app(
    db_path: str = DEFAULT_JOURNAL_PATH,
    live_path: str = DEFAULT_LIVE_PATH,
    backup_path: str | None = DEFAULT_BACKUP_PATH,
) -> FastAPI:
    app = FastAPI(title="Flip Trading Frontend")
    app.state.db_path = db_path
    app.state.live_path = live_path
    app.state.backup_path = backup_path
    # Canonical flip.tax rules (tax is not an operator knob), so the web P/L
    # matches the suggestion engine.
    tax_rules = TaxRules()

    def _import() -> dict:
        with OfferStore(db_path) as store:
            return import_offers(store, live_path=live_path, backup_path=backup_path)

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

    @app.post("/api/import")
    def api_import():
        try:
            return _import()
        except OfferImportError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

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
