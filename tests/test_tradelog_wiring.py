"""Phase 3 tradelog move + DB rewire: the offer/override stores and the web
app open journal.db, not market.db.

The move itself (`flip.offers`/`matching`/`web` -> `flip.tradelog.*`) is
exercised by the moved suites (test_offers, test_matching, test_web_*). This
file pins the REWIRE the plan calls out: pointing these at market.db would
silently create empty tables in the wrong file and orphan the migrated rows.
"""

from __future__ import annotations

import sqlite3

from fastapi.testclient import TestClient

from flip.tradelog.offers import DEFAULT_JOURNAL_PATH, OfferStore, OverrideStore
from flip.tradelog.web import create_app


def test_stores_default_to_journal_db():
    import inspect

    from flip.tradelog.offers import _SqliteStore

    assert DEFAULT_JOURNAL_PATH == "data/journal.db"
    # The shared _SqliteStore default is the journal path, so a no-arg
    # construction targets journal.db, never market.db.
    sig = inspect.signature(_SqliteStore.__init__)
    assert sig.parameters["db_path"].default == DEFAULT_JOURNAL_PATH


def test_create_app_defaults_to_journal_path():
    import inspect
    sig = inspect.signature(create_app)
    assert sig.parameters["db_path"].default == DEFAULT_JOURNAL_PATH


def test_offers_land_in_journal_file_not_market(tmp_path):
    # Point a store at an explicit journal path; confirm the ge_offers table is
    # created there (and the runs/suggestions tables are untouched if present).
    jp = str(tmp_path / "journal.db")
    with OfferStore(jp) as store:
        store.upsert_offers(
            [{
                "uuid": "u1", "item_id": 1, "item_name": "Item", "is_buy": True,
                "price": 100, "qty_filled": 1, "qty_total": 1, "slot": 0,
                "state": "BOUGHT", "completed_at_ms": 10, "posted_at_ms": 5,
            }],
            imported_at=99,
        )
    with OverrideStore(jp) as ostore:
        ostore.set_override("u1", "not_flip", 99)

    conn = sqlite3.connect(jp)
    tables = {r[0] for r in conn.execute(
        "SELECT name FROM sqlite_master WHERE type='table'")}
    assert "ge_offers" in tables
    assert "flip_overrides" in tables
    assert conn.execute("SELECT COUNT(*) FROM ge_offers").fetchone()[0] == 1
    assert conn.execute("SELECT COUNT(*) FROM flip_overrides").fetchone()[0] == 1
    conn.close()


def test_web_server_starts_against_journal_db(tmp_path):
    # "Server starts" smoke: create_app with a journal path, hit an API route.
    jp = str(tmp_path / "journal.db")
    app = create_app(db_path=jp, live_path=str(tmp_path / "missing.json"),
                     backup_path=None)
    with TestClient(app) as client:
        # Startup import is a no-op on a missing plugin file (fresh install);
        # the app still serves. /api/offers returns an empty ledger.
        resp = client.get("/api/offers")
        assert resp.status_code == 200
        assert resp.json() == []
    # The journal file exists and carries the ledger tables.
    conn = sqlite3.connect(jp)
    tables = {r[0] for r in conn.execute(
        "SELECT name FROM sqlite_master WHERE type='table'")}
    assert "ge_offers" in tables
    conn.close()


def test_import_failure_other_than_offer_import_error_does_not_crash_server(tmp_path):
    # db_path pointed at a directory: OfferStore's sqlite3.connect raises
    # sqlite3.OperationalError, not OfferImportError -- a realistic failure
    # (locked/corrupt journal.db) that must not crash the whole server on
    # startup, and must surface as a 400 (not an unhandled 500) on Refresh.
    not_a_db = tmp_path / "journal_dir"
    not_a_db.mkdir()
    app = create_app(db_path=str(not_a_db), live_path=str(tmp_path / "missing.json"),
                     backup_path=None)
    # Entering the TestClient context runs FastAPI's startup event
    # (_startup_import); it must not raise even though OfferStore(db_path)
    # can't open a directory as a sqlite file.
    with TestClient(app) as client:
        resp = client.post("/api/import")
        assert resp.status_code == 400
