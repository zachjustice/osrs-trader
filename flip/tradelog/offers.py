"""SQLite storage + import for the Flip Copilot plugin's raw GE offer ledger.

Source: the Flip Copilot RuneLite plugin's own per-account JSON dump
(default `~/.runelite/flipcopilot/trades.json`, plus a `.backup.json`
sibling kept for shape-parity — nothing populates it yet, no pruning is
implemented). This reuses the exact JSON shape the third-party "Flipping
Utilities" plugin used to write (Flip Copilot fully replaces it as the
offer-history source; parse_plugin_json is unchanged from that era), so
offers are still upserted by their `uuid` — a stable id Flip Copilot assigns
per offer lifecycle, kept for the life of that GE slot's offer.

Phase 3 (plans/rewrite.md): this ledger now lives in `data/journal.db` (the
irreplaceable operator record), NOT `data/market.db` (the re-derivable
cache). `OfferStore`/`OverrideStore` default to `data/journal.db`, and the
`ge_offers`/`flip_overrides` DDL is the single copy in `flip.journal` (imported
below, unchanged). Rule 6: operator data is sacred -- a market-cache rebuild
must never wipe it.
"""

from __future__ import annotations

import json
import sqlite3
from pathlib import Path

from .. import clock
from ..journal import FLIP_OVERRIDES_SCHEMA as OVERRIDE_SCHEMA
from ..journal import GE_OFFERS_SCHEMA as SCHEMA
from ..journal import NOTIFIED_FILLS_SCHEMA

DEFAULT_LIVE_PATH = "~/.runelite/flipcopilot/trades.json"
DEFAULT_BACKUP_PATH = "~/.runelite/flipcopilot/trades.backup.json"

# Where the operator ledger lives. `journal.db` (irreplaceable), never
# `market.db` (re-derivable). The `ge_offers`/`flip_overrides` DDL is owned by
# flip.journal and re-exported above (SCHEMA / OVERRIDE_SCHEMA) so this module
# and the migration never drift.
DEFAULT_JOURNAL_PATH = "data/journal.db"

VALID_OVERRIDES = ("not_flip", "force_flip")

# OSRS's own GE buy-limit reset window -- a fixed game mechanic, NOT
# `cfg.horizon_hours` (the tool's own buy-fill window setting, which can be a
# different length). Units bought roll back off the limit 4h after purchase.
BUY_LIMIT_WINDOW_HOURS = 4.0


class OfferImportError(RuntimeError):
    """Raised when the plugin JSON can't be read or parsed."""


class _SqliteStore:
    """Shared SQLite connect/WAL/mkdir/context-manager boilerplate.

    Subclasses set `_schema` (a `CREATE TABLE IF NOT EXISTS ...` script run on
    open). Deliberately scoped to this module's stores (OfferStore /
    OverrideStore) -- `flip/store.py`'s MarketStore predates this and other code
    depends on it, so it is left untouched. The `_schema` is `IF NOT EXISTS`
    for just this store's table, so opening journal.db here leaves the
    `runs`/`suggestions` tables (owned by flip.journal.Journal) untouched.
    """

    _schema: str = ""

    def __init__(self, db_path: str = DEFAULT_JOURNAL_PATH):
        self.db_path = db_path
        path = Path(db_path)
        path.parent.mkdir(parents=True, exist_ok=True)
        self.conn = sqlite3.connect(db_path)
        self.conn.execute("PRAGMA journal_mode=WAL")
        if self._schema:
            self.conn.executescript(self._schema)
            self.conn.commit()

    def close(self) -> None:
        self.conn.close()

    def __enter__(self):
        return self

    def __exit__(self, *exc) -> None:
        self.close()


class OfferStore(_SqliteStore):
    """Owns the `ge_offers` table in the journal.db SQLite file.

    Also owns `notified_fills` (probable-fill desktop-notification dedup,
    `notify.py`) -- it's a small sidecar table keyed off `ge_offers.uuid`,
    not worth a third store class for.
    """

    _schema = SCHEMA + NOTIFIED_FILLS_SCHEMA

    def upsert_offers(self, offers: list[dict], imported_at: int) -> int:
        """Upsert by uuid. Returns the number of offers processed."""
        if not offers:
            return 0
        rows = [
            (
                o["uuid"],
                o["item_id"],
                o["item_name"],
                1 if o["is_buy"] else 0,
                o["price"],
                o["qty_filled"],
                o["qty_total"],
                o.get("slot"),
                o["state"],
                o.get("completed_at_ms"),
                o.get("posted_at_ms"),
                imported_at,
            )
            for o in offers
        ]
        self.conn.executemany(
            """INSERT INTO ge_offers
               (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
                slot, state, completed_at_ms, posted_at_ms, imported_at)
               VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
               ON CONFLICT(uuid) DO UPDATE SET
                 item_id = excluded.item_id,
                 item_name = excluded.item_name,
                 is_buy = excluded.is_buy,
                 price = excluded.price,
                 qty_filled = excluded.qty_filled,
                 qty_total = excluded.qty_total,
                 slot = excluded.slot,
                 state = excluded.state,
                 completed_at_ms = excluded.completed_at_ms,
                 posted_at_ms = excluded.posted_at_ms,
                 imported_at = excluded.imported_at""",
            rows,
        )
        self.conn.commit()
        return len(rows)

    def all_offers(self) -> list[dict]:
        cur = self.conn.execute(
            """SELECT uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
                      slot, state, completed_at_ms, posted_at_ms, imported_at
               FROM ge_offers
               ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC"""
        )
        cols = [c[0] for c in cur.description]
        return [dict(zip(cols, row)) for row in cur.fetchall()]

    def open_offers(self) -> list[dict]:
        """Offers whose last-observed state is non-terminal (`BUYING`/
        `SELLING`) -- i.e. still open as of the last event the plugin
        actually saw. If the client logged out while the offer was live,
        this row never gets updated to its terminal state, so this is the
        "still open, last we knew" set `notify.py` polls for a probable-fill
        check against `market.db`'s realized price/volume."""
        cur = self.conn.execute(
            """SELECT uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
                      slot, state, completed_at_ms, posted_at_ms, imported_at
               FROM ge_offers
               WHERE state IN ('BUYING', 'SELLING')"""
        )
        cols = [c[0] for c in cur.description]
        return [dict(zip(cols, row)) for row in cur.fetchall()]

    def already_notified(self, uuids: list[str]) -> set[str]:
        """Subset of `uuids` a probable-fill notification has already fired
        for -- `notify.py`'s guard against re-notifying the same offer every
        scheduler tick until its terminal state actually lands."""
        if not uuids:
            return set()
        placeholders = ",".join("?" * len(uuids))
        cur = self.conn.execute(
            f"SELECT uuid FROM notified_fills WHERE uuid IN ({placeholders})", uuids
        )
        return {row[0] for row in cur.fetchall()}

    def mark_notified(self, uuid: str, notified_at: int) -> None:
        self.conn.execute(
            "INSERT OR IGNORE INTO notified_fills (uuid, notified_at) VALUES (?, ?)",
            (uuid, notified_at),
        )
        self.conn.commit()

    def recent_buy_qty_by_item(self, since_ms: int) -> dict[int, int]:
        """Units actually bought (`qty_filled`) per item since `since_ms`
        (epoch ms) -- the real consumption against OSRS's rolling GE buy
        limit (`BUY_LIMIT_WINDOW_HOURS`).

        Includes every buy offer with a nonzero fill, regardless of `state`:
        an in-flight `BUYING` offer's already-filled portion has genuinely
        been bought and already counts against the limit right now, same as
        a terminal `BOUGHT`/`CANCELLED_BUY` row's filled portion. Uses the
        same `COALESCE(completed_at_ms, posted_at_ms)` recency convention as
        `all_offers()`.
        """
        cur = self.conn.execute(
            """SELECT item_id, SUM(qty_filled) FROM ge_offers
               WHERE is_buy = 1 AND qty_filled > 0
                 AND COALESCE(completed_at_ms, posted_at_ms, 0) >= ?
               GROUP BY item_id""",
            (since_ms,),
        )
        return {row[0]: row[1] for row in cur.fetchall()}

    def offer_exists(self, uuid: str) -> bool:
        cur = self.conn.execute(
            "SELECT 1 FROM ge_offers WHERE uuid = ? LIMIT 1", (uuid,)
        )
        return cur.fetchone() is not None

    def last_buy_price(self, item_id: int) -> int | None:
        """Price of the most recent buy offer row for `item_id`, or None if
        there isn't one. Deliberately the raw last-buy price, not the fuller
        FIFO lot-matching in matching.py -- the RuneLite plugin's sell-screen
        highlight wants "what did I last pay", not an averaged cost basis."""
        return self._last_offer_price(item_id, is_buy=1)

    def last_sell_price(self, item_id: int) -> int | None:
        """Price of the most recent sell offer row for `item_id`, or None if
        there isn't one. Same raw-price semantics as `last_buy_price` (pre-tax
        -- `ge_offers.price` is the offer's own set price, tax is only ever
        applied at sale-completion time downstream in matching.py/tax.py)."""
        return self._last_offer_price(item_id, is_buy=0)

    def _last_offer_price(self, item_id: int, is_buy: int) -> int | None:
        cur = self.conn.execute(
            """SELECT price FROM ge_offers
               WHERE item_id = ? AND is_buy = ?
               ORDER BY completed_at_ms DESC
               LIMIT 1""",
            (item_id, is_buy),
        )
        row = cur.fetchone()
        return row[0] if row else None


class OverrideStore(_SqliteStore):
    """Owns the `flip_overrides` table in the journal.db SQLite file.

    Separate from OfferStore so that `import_offers` (OfferStore-only) can never
    touch overrides -- they persist across re-imports and server restarts.
    """

    _schema = OVERRIDE_SCHEMA

    def set_override(self, uuid: str, override: str | None, updated_at: int) -> None:
        """Set or clear an override. `override=None` deletes the row (restores
        the default heuristic classification). Invalid values raise ValueError.
        """
        if override is None:
            self.conn.execute("DELETE FROM flip_overrides WHERE uuid = ?", (uuid,))
            self.conn.commit()
            return
        if override not in VALID_OVERRIDES:
            raise ValueError(f"Invalid override {override!r}; expected one of {VALID_OVERRIDES} or null")
        self.conn.execute(
            """INSERT INTO flip_overrides (uuid, override, updated_at)
               VALUES (?, ?, ?)
               ON CONFLICT(uuid) DO UPDATE SET
                 override = excluded.override,
                 updated_at = excluded.updated_at""",
            (uuid, override, updated_at),
        )
        self.conn.commit()

    def all_overrides(self) -> dict[str, str]:
        """Return `{uuid: override}` for every stored override."""
        cur = self.conn.execute("SELECT uuid, override FROM flip_overrides")
        return {row[0]: row[1] for row in cur.fetchall()}

    def not_flip_uuids(self) -> set[str]:
        """The uuids marked `not_flip` -- the exclusion set for match_offers."""
        cur = self.conn.execute(
            "SELECT uuid FROM flip_overrides WHERE override = 'not_flip'"
        )
        return {row[0] for row in cur.fetchall()}


def flatten_offer_record(item_id: int | None, item_name: str, offer: dict) -> dict | None:
    """One offer record -> a `ge_offers`-shaped row dict, or `None` if it
    can't be used.

    `offer` uses the plugin's compact key names: `uuid` (stable id), `b`
    (bool, true=buy), `p` (price), `t` (completion/last-update ms), `cQIT`
    (qty filled in this transaction), `tQIT` (total qty for the trade), `s`
    (slot), `st` (state), `tradeStartedAt` (posted ms; sometimes absent).
    `item_id` is the trade-level id, used only as a fallback when the offer
    itself doesn't carry one. Shared by `parse_plugin_json` (the batch
    `trades.json` import, sourced from the plugin's own Gson output -- types
    are already trustworthy there) and `POST /api/offers` (an open localhost
    endpoint; a client sending e.g. `"id": "554"` instead of `554` would
    otherwise write a TEXT `item_id` that silently stops matching later
    integer lookups, since SQLite columns are dynamically typed) -- numeric
    fields are coerced and rejected together with the uuid/item_id checks
    below so both callers get the same validation for free.
    """
    uuid = offer.get("uuid")
    if not uuid:
        # A malformed/incomplete offer with no stable id can't be upserted
        # (uuid is the primary key); skip it rather than crash the batch.
        return None
    offer_item_id = offer.get("id", item_id)
    if offer_item_id is None:
        # ge_offers.item_id is NOT NULL; a record with neither an
        # offer-level nor trade-level id would fail that constraint and
        # (via executemany) roll back the whole import batch. Skip it
        # instead, same as the uuid case above.
        return None
    try:
        offer_item_id = int(offer_item_id)
        price = int(offer.get("p", 0))
        qty_filled = int(offer.get("cQIT", 0))
        qty_total = int(offer.get("tQIT", 0))
        slot = offer.get("s")
        slot = int(slot) if slot is not None else None
    except (TypeError, ValueError):
        return None
    return {
        "uuid": uuid,
        "item_id": offer_item_id,
        "item_name": item_name,
        "is_buy": bool(offer.get("b")),
        "price": price,
        "qty_filled": qty_filled,
        "qty_total": qty_total,
        "slot": slot,
        "state": offer.get("st", ""),
        "completed_at_ms": offer.get("t"),
        "posted_at_ms": offer.get("tradeStartedAt"),
    }


def parse_plugin_json(raw: dict) -> list[dict]:
    """Flatten a plugin JSON dump's `trades` into offer records.

    `trades` is a list of per-item entries; each carries `id` (item id),
    `name`, and `h.sO` (a list of individual offer records, see
    `flatten_offer_record`).
    """
    out: list[dict] = []
    for trade in raw.get("trades", []):
        item_id = trade.get("id")
        item_name = trade.get("name", "")
        for offer in trade.get("h", {}).get("sO", []):
            row = flatten_offer_record(item_id, item_name, offer)
            if row is not None:
                out.append(row)
    return out


def load_plugin_file(path: str) -> dict:
    expanded = Path(path).expanduser()
    if not expanded.exists():
        raise OfferImportError(f"Plugin file not found: {expanded}")
    try:
        return json.loads(expanded.read_text())
    except json.JSONDecodeError as exc:
        raise OfferImportError(f"Plugin file is not valid JSON: {expanded} ({exc})") from exc
    except (OSError, UnicodeDecodeError) as exc:
        # Unreadable (permissions, disk error) or undecodable (bad
        # encoding, e.g. a file corrupted mid-write) -- same treatment as
        # invalid JSON: a clear, catchable import error, not a crash.
        raise OfferImportError(f"Plugin file could not be read: {expanded} ({exc})") from exc


def import_offers(
    store: OfferStore,
    live_path: str = DEFAULT_LIVE_PATH,
    backup_path: str | None = DEFAULT_BACKUP_PATH,
    imported_at: int | None = None,
) -> dict:
    """Import backup then live plugin JSON (live wins on conflicting uuids).

    Both paths are optional and silently skipped if missing — a fresh
    install (no trades yet, or a player who just added the plugin) has
    neither file, and that must not be an error.
    """
    if imported_at is None:
        imported_at = int(clock.now())

    total = 0
    if backup_path:
        backup_file = Path(backup_path).expanduser()
        if backup_file.exists():
            backup_raw = load_plugin_file(backup_path)
            total += store.upsert_offers(parse_plugin_json(backup_raw), imported_at)

    live_offers: list[dict] = []
    live_file = Path(live_path).expanduser()
    if live_file.exists():
        live_raw = load_plugin_file(live_path)
        live_offers = parse_plugin_json(live_raw)
        total += store.upsert_offers(live_offers, imported_at)

    return {"imported_at": imported_at, "offers_processed": total, "live_offer_count": len(live_offers)}
