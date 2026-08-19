from __future__ import annotations

import json

import pytest

from flip.tradelog.offers import (
    DEFAULT_BACKUP_PATH,
    DEFAULT_LIVE_PATH,
    OfferImportError,
    OfferStore,
    flatten_offer_record,
    import_offers,
    load_plugin_file,
    parse_plugin_json,
)


def test_default_paths_point_at_flip_copilot_own_file():
    # Flip Copilot fully replaced the third-party Flipping Utilities plugin
    # as the offer-history source -- these must not point at its file.
    assert DEFAULT_LIVE_PATH == "~/.runelite/flipcopilot/trades.json"
    assert DEFAULT_BACKUP_PATH == "~/.runelite/flipcopilot/trades.backup.json"


from conftest import plugin_json as _plugin_json


# Per-file wrapper: this file's offers default to fully-populated timestamps
# (`t`/`tradeStartedAt`) and slot 1, which the parse-mapping tests rely on --
# genuinely different defaults than the shared `plugin_offer`, so kept local.
def _offer(uuid, b=True, p=100, cqit=1, tqit=1, s=1, st="BOUGHT",
           t=1_700_000_000_000, started=1_699_999_000_000, item_id=None):
    o = {
        "uuid": uuid, "b": b, "p": p, "cQIT": cqit, "tQIT": tqit,
        "s": s, "st": st, "t": t, "tradeStartedAt": started,
    }
    if item_id is not None:
        o["id"] = item_id
    return o


class TestFlattenOfferRecord:
    """flatten_offer_record is shared by parse_plugin_json (batch import)
    and POST /api/offers (the plugin's push path) -- tested directly here
    so both stay covered by construction."""

    def test_valid_record(self):
        row = flatten_offer_record(42, "Item 42", _offer("u1", b=True, p=500, cqit=3, tqit=5, s=2,
                                                            st="CANCELLED_BUY", t=123, started=100))
        assert row == {
            "uuid": "u1", "item_id": 42, "item_name": "Item 42", "is_buy": True,
            "price": 500, "qty_filled": 3, "qty_total": 5, "slot": 2,
            "state": "CANCELLED_BUY", "completed_at_ms": 123, "posted_at_ms": 100,
        }

    def test_missing_uuid_returns_none(self):
        offer = _offer("u1")
        del offer["uuid"]
        assert flatten_offer_record(42, "Item 42", offer) is None

    def test_missing_item_id_returns_none(self):
        # No offer-level "id" and item_id=None (no trade-level fallback).
        assert flatten_offer_record(None, "Mystery item", _offer("u1")) is None

    def test_item_level_id_used_as_fallback(self):
        # The offer itself has no "id" key -- falls back to item_id.
        row = flatten_offer_record(42, "Item 42", _offer("u1"))
        assert row["item_id"] == 42

    def test_offer_level_id_takes_precedence(self):
        row = flatten_offer_record(42, "Item 42", _offer("u1", item_id=99))
        assert row["item_id"] == 99

    def test_string_numeric_fields_are_coerced_to_int(self):
        # POST /api/offers is an open localhost endpoint, unlike the
        # trades.json import path -- a client sending "id": "554" instead of
        # 554 must not write a TEXT item_id (SQLite is dynamically typed, so
        # that would silently stop matching later integer lookups).
        offer = _offer("u1", p="500", cqit="3", tqit="5", s="2", item_id="42")
        row = flatten_offer_record(42, "Item 42", offer)
        assert row == {
            "uuid": "u1", "item_id": 42, "item_name": "Item 42", "is_buy": True,
            "price": 500, "qty_filled": 3, "qty_total": 5, "slot": 2,
            "state": "BOUGHT", "completed_at_ms": 1_700_000_000_000,
            "posted_at_ms": 1_699_999_000_000,
        }

    def test_non_numeric_field_returns_none(self):
        offer = _offer("u1", p="not-a-number")
        assert flatten_offer_record(42, "Item 42", offer) is None


class TestParsePluginJson:
    # Field-mapping/skip-condition coverage lives in TestFlattenOfferRecord
    # now (parse_plugin_json's loop is a thin wrapper around it) -- this
    # class owns only the trades[]/h.sO[] traversal itself.

    def test_missing_posted_at_is_none(self):
        offer = _offer("u1")
        del offer["tradeStartedAt"]
        raw = _plugin_json({1: [offer]})
        offers = parse_plugin_json(raw)
        assert offers[0]["posted_at_ms"] is None

    def test_sell_flag(self):
        raw = _plugin_json({1: [_offer("u1", b=False, st="SOLD")]})
        assert parse_plugin_json(raw)[0]["is_buy"] is False

    def test_multiple_items_and_offers(self):
        raw = _plugin_json({
            1: [_offer("a"), _offer("b")],
            2: [_offer("c")],
        })
        offers = parse_plugin_json(raw)
        assert {o["uuid"] for o in offers} == {"a", "b", "c"}

    def test_import_tolerates_missing_uuid(self, tmp_path):
        # End-to-end: a bad entry doesn't break startup import / POST /api/import.
        bad = _offer("bad")
        del bad["uuid"]
        raw = _plugin_json({1: [_offer("good"), bad]})
        live = tmp_path / "live.json"
        live.write_text(json.dumps(raw))
        with OfferStore(str(tmp_path / "m.db")) as store:
            result = import_offers(store, live_path=str(live), backup_path="")
            assert result["offers_processed"] == 1
            assert {o["uuid"] for o in store.all_offers()} == {"good"}

    def test_import_tolerates_missing_item_id(self, tmp_path):
        # End-to-end: a bad entry doesn't break startup import / POST /api/import.
        good = _offer("good", item_id=42)
        bad = _offer("bad")
        raw = {"trades": [
            {"id": 42, "name": "Item 42", "h": {"sO": [good]}},
            {"name": "Mystery item", "h": {"sO": [bad]}},
        ]}
        live = tmp_path / "live.json"
        live.write_text(json.dumps(raw))
        with OfferStore(str(tmp_path / "m.db")) as store:
            result = import_offers(store, live_path=str(live), backup_path="")
            assert result["offers_processed"] == 1
            assert {o["uuid"] for o in store.all_offers()} == {"good"}


class TestOfferStoreUpsert:
    def test_idempotent_reimport_no_duplicates(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        raw = _plugin_json({1: [_offer("u1", st="BOUGHT")]})
        offers = parse_plugin_json(raw)
        with OfferStore(db_path) as store:
            store.upsert_offers(offers, imported_at=1000)
            store.upsert_offers(offers, imported_at=2000)
            all_offers = store.all_offers()
        assert len(all_offers) == 1
        assert all_offers[0]["imported_at"] == 2000

    def test_upsert_updates_state(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with OfferStore(db_path) as store:
            buying = parse_plugin_json(_plugin_json({1: [_offer("u1", st="BUYING", cqit=0)]}))
            store.upsert_offers(buying, imported_at=1000)

            bought = parse_plugin_json(_plugin_json({1: [_offer("u1", st="BOUGHT", cqit=1)]}))
            store.upsert_offers(bought, imported_at=2000)

            rows = store.all_offers()
        assert len(rows) == 1
        assert rows[0]["state"] == "BOUGHT"
        assert rows[0]["qty_filled"] == 1

    def test_pruned_offer_persists(self, tmp_path):
        """An offer present in one import but absent from a later one stays in the DB."""
        db_path = str(tmp_path / "market.db")
        with OfferStore(db_path) as store:
            first = parse_plugin_json(_plugin_json({1: [_offer("u1"), _offer("u2")]}))
            store.upsert_offers(first, imported_at=1000)

            # Simulate the plugin pruning u1 from the live file: only u2 comes
            # back on the next import.
            second = parse_plugin_json(_plugin_json({1: [_offer("u2")]}))
            store.upsert_offers(second, imported_at=2000)

            uuids = {o["uuid"] for o in store.all_offers()}
        assert uuids == {"u1", "u2"}

    def test_in_flight_states_imported(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with OfferStore(db_path) as store:
            offers = parse_plugin_json(_plugin_json({
                1: [_offer("u1", st="BUYING"), _offer("u2", b=False, st="SELLING")],
            }))
            store.upsert_offers(offers, imported_at=1000)
            states = {o["uuid"]: o["state"] for o in store.all_offers()}
        assert states == {"u1": "BUYING", "u2": "SELLING"}


class TestLoadPluginFile:
    def test_missing_file_raises_clear_error(self, tmp_path):
        with pytest.raises(OfferImportError, match="not found"):
            load_plugin_file(str(tmp_path / "does_not_exist.json"))

    def test_invalid_json_raises_clear_error(self, tmp_path):
        bad = tmp_path / "bad.json"
        bad.write_text("{not valid json")
        with pytest.raises(OfferImportError, match="not valid JSON"):
            load_plugin_file(str(bad))

    def test_undecodable_file_raises_clear_error(self, tmp_path):
        # A file corrupted mid-write (or otherwise not valid UTF-8) must
        # raise the same well-handled OfferImportError, not a raw
        # UnicodeDecodeError.
        bad = tmp_path / "bad.json"
        bad.write_bytes(b"\xff\xfe\x00\x80")
        with pytest.raises(OfferImportError, match="could not be read"):
            load_plugin_file(str(bad))


class TestImportOffers:
    def test_import_live_and_backup_live_wins_on_conflict(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        backup_path = tmp_path / "backup.json"
        live_path = tmp_path / "live.json"

        backup_path.write_text(json.dumps(_plugin_json({
            1: [_offer("shared", st="BUYING", cqit=0), _offer("backup_only")],
        })))
        live_path.write_text(json.dumps(_plugin_json({
            1: [_offer("shared", st="BOUGHT", cqit=1)],
        })))

        with OfferStore(db_path) as store:
            result = import_offers(store, live_path=str(live_path), backup_path=str(backup_path))
            offers = {o["uuid"]: o for o in store.all_offers()}

        assert result["live_offer_count"] == 1
        assert set(offers) == {"shared", "backup_only"}
        # Live is imported after backup, so it wins the conflict.
        assert offers["shared"]["state"] == "BOUGHT"

    def test_missing_backup_is_skipped_not_fatal(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        live_path = tmp_path / "live.json"
        live_path.write_text(json.dumps(_plugin_json({1: [_offer("u1")]})))

        with OfferStore(db_path) as store:
            result = import_offers(
                store, live_path=str(live_path),
                backup_path=str(tmp_path / "no_such_backup.json"),
            )
            offers = store.all_offers()
        assert result["offers_processed"] == 1
        assert len(offers) == 1

    def test_missing_live_file_is_skipped_not_fatal(self, tmp_path):
        # A fresh install (plugin added, no trades yet) has neither file --
        # that must not be an error.
        db_path = str(tmp_path / "market.db")
        with OfferStore(db_path) as store:
            result = import_offers(store, live_path=str(tmp_path / "missing.json"), backup_path=None)
            offers = store.all_offers()
        assert result["offers_processed"] == 0
        assert result["live_offer_count"] == 0
        assert offers == []

    def test_reimport_is_idempotent(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        live_path = tmp_path / "live.json"
        live_path.write_text(json.dumps(_plugin_json({
            1: [_offer("u1"), _offer("u2")],
        })))

        with OfferStore(db_path) as store:
            import_offers(store, live_path=str(live_path), backup_path=None)
            import_offers(store, live_path=str(live_path), backup_path=None)
            offers = store.all_offers()
        assert len(offers) == 2


class TestRecentBuyQtyByItem:
    """`recent_buy_qty_by_item` backs the live modes' buy-limit awareness
    (`allocate_live`, `/api/quote/{item_id}`) -- how many units of an item
    the operator has ACTUALLY bought recently, so a suggestion never exceeds
    what OSRS's rolling buy limit will still allow."""

    def test_sums_qty_filled_within_window(self, tmp_path):
        db_path = str(tmp_path / "m.db")
        raw = _plugin_json({
            1: [_offer("u1", cqit=100, tqit=100, st="BOUGHT", t=2_000_000)],
            2: [_offer("u2", cqit=50, tqit=50, st="BOUGHT", t=2_000_000)],
        })
        with OfferStore(db_path) as store:
            store.upsert_offers(parse_plugin_json(raw), imported_at=1)
            result = store.recent_buy_qty_by_item(since_ms=1_000_000)
        assert result == {1: 100, 2: 50}

    def test_excludes_offers_before_cutoff(self, tmp_path):
        db_path = str(tmp_path / "m.db")
        raw = _plugin_json({
            1: [_offer("u1", cqit=100, tqit=100, st="BOUGHT", t=500_000)],
        })
        with OfferStore(db_path) as store:
            store.upsert_offers(parse_plugin_json(raw), imported_at=1)
            result = store.recent_buy_qty_by_item(since_ms=1_000_000)
        assert result == {}

    def test_excludes_sell_offers(self, tmp_path):
        db_path = str(tmp_path / "m.db")
        raw = _plugin_json({
            1: [_offer("u1", b=False, cqit=100, tqit=100, st="SOLD", t=2_000_000)],
        })
        with OfferStore(db_path) as store:
            store.upsert_offers(parse_plugin_json(raw), imported_at=1)
            result = store.recent_buy_qty_by_item(since_ms=1_000_000)
        assert result == {}

    def test_excludes_zero_fill_offers(self, tmp_path):
        db_path = str(tmp_path / "m.db")
        raw = _plugin_json({
            1: [_offer("u1", cqit=0, tqit=100, st="CANCELLED_BUY", t=2_000_000)],
        })
        with OfferStore(db_path) as store:
            store.upsert_offers(parse_plugin_json(raw), imported_at=1)
            result = store.recent_buy_qty_by_item(since_ms=1_000_000)
        assert result == {}

    def test_includes_in_flight_buying_with_partial_fill(self, tmp_path):
        # An open BUYING offer's already-filled portion has genuinely been
        # bought and counts against the limit right now, even though the
        # offer itself hasn't completed (no completed_at_ms yet -- falls
        # back to posted_at_ms for the recency check).
        db_path = str(tmp_path / "m.db")
        raw = _plugin_json({
            1: [_offer("u1", cqit=40, tqit=100, st="BUYING", t=None, started=2_000_000)],
        })
        with OfferStore(db_path) as store:
            store.upsert_offers(parse_plugin_json(raw), imported_at=1)
            result = store.recent_buy_qty_by_item(since_ms=1_000_000)
        assert result == {1: 40}

    def test_in_flight_offer_posted_before_cutoff_excluded(self, tmp_path):
        db_path = str(tmp_path / "m.db")
        raw = _plugin_json({
            1: [_offer("u1", cqit=40, tqit=100, st="BUYING", t=None, started=500_000)],
        })
        with OfferStore(db_path) as store:
            store.upsert_offers(parse_plugin_json(raw), imported_at=1)
            result = store.recent_buy_qty_by_item(since_ms=1_000_000)
        assert result == {}

    def test_sums_multiple_buy_offers_for_same_item(self, tmp_path):
        db_path = str(tmp_path / "m.db")
        raw = _plugin_json({
            1: [
                _offer("u1", cqit=100, tqit=100, st="BOUGHT", t=2_000_000),
                _offer("u2", cqit=200, tqit=200, st="BOUGHT", t=2_500_000),
            ],
        })
        with OfferStore(db_path) as store:
            store.upsert_offers(parse_plugin_json(raw), imported_at=1)
            result = store.recent_buy_qty_by_item(since_ms=1_000_000)
        assert result == {1: 300}
