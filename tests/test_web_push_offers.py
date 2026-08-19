"""Integration tests for POST /api/offers -- the RuneLite plugin's
push-on-completion path, as an alternative to POST /api/import's
file-based batch reimport."""

from __future__ import annotations

import pytest
from fastapi.testclient import TestClient

from flip.tradelog.web import create_app

from conftest import plugin_offer as _offer


def _push_entry(item_id, name, offer):
    """One OfferHistoryWal.Entry-shaped payload item: {id, name, offer}."""
    return {"id": item_id, "name": name, "offer": offer}


@pytest.fixture
def client(tmp_path):
    db_path = str(tmp_path / "journal.db")
    app = create_app(db_path=db_path, live_path=str(tmp_path / "live.json"), backup_path="")
    return TestClient(app)


def test_push_valid_batch_is_immediately_visible_without_import(client):
    payload = [_push_entry(30076, "Hueycoatl hide body",
                            _offer("b1", True, 1328886, 4, "BOUGHT", 1000, started=500))]

    r = client.post("/api/offers", json=payload)
    assert r.status_code == 200
    assert r.json() == {"accepted": 1}

    # No POST /api/import in between -- last-buy and the raw ledger must
    # already reflect the push.
    last_buy = client.get("/api/last-buy/30076").json()
    assert last_buy == {"item_id": 30076, "last_buy_price": 1328886}
    offers = {o["uuid"]: o for o in client.get("/api/offers").json()}
    assert offers["b1"]["item_id"] == 30076
    assert offers["b1"]["price"] == 1328886


def test_push_batch_with_one_malformed_entry_still_accepts_the_good_ones(client):
    good = _push_entry(1, "Item 1", _offer("good", True, 100, 1, "BOUGHT", 1000))
    missing_uuid = _offer("bad", True, 100, 1, "BOUGHT", 1000)
    del missing_uuid["uuid"]
    bad = _push_entry(2, "Item 2", missing_uuid)

    r = client.post("/api/offers", json=[good, bad])
    assert r.status_code == 200
    assert r.json() == {"accepted": 1}
    assert {o["uuid"] for o in client.get("/api/offers").json()} == {"good"}


def test_repost_same_batch_is_idempotent(client):
    payload = [_push_entry(1, "Item 1", _offer("u1", True, 100, 1, "BOUGHT", 1000))]

    client.post("/api/offers", json=payload)
    r = client.post("/api/offers", json=payload)

    assert r.status_code == 200
    assert r.json() == {"accepted": 1}
    assert len(client.get("/api/offers").json()) == 1


def test_entry_missing_offer_object_is_skipped(client):
    r = client.post("/api/offers", json=[{"id": 1, "name": "Item 1"}])
    assert r.status_code == 200
    assert r.json() == {"accepted": 0}
