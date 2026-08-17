"""Integration tests for GET /api/last-buy/{item_id}."""

from __future__ import annotations

import json

import pytest
from fastapi.testclient import TestClient

from flip.tradelog.offers import OfferStore, parse_plugin_json
from flip.tradelog.web import create_app

from conftest import plugin_json as _plugin
from conftest import plugin_offer as _offer


@pytest.fixture
def client(tmp_path):
    db_path = str(tmp_path / "market.db")
    raw = _plugin({
        (1, "Verac's armour set"): [
            _offer("b1", True, 785150, 6, "BOUGHT", 1000, 1, started=500),
            _offer("b2", True, 787500, 3, "BOUGHT", 2000, 1, started=600),
            _offer("s1", False, 825454, 3, "SOLD", 3000, 1),
        ],
        (2, "Shark"): [  # sell-only -- no buy offers on record
            _offer("s2", False, 900, 100, "SOLD", 1000, 2),
        ],
    })
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
    app = create_app(db_path=db_path, live_path=str(live), backup_path="")
    return TestClient(app)


def test_last_buy_returns_most_recent_buy_price(client):
    # b2 (completed_at_ms=2000) is more recent than b1 (1000).
    r = client.get("/api/last-buy/1")
    assert r.status_code == 200
    assert r.json() == {"item_id": 1, "last_buy_price": 787500}


def test_last_buy_ignores_sell_offers(client):
    # Item 2 has only a sell offer -> no buy price on record.
    r = client.get("/api/last-buy/2")
    assert r.json() == {"item_id": 2, "last_buy_price": None}


def test_last_buy_unknown_item_returns_null(client):
    r = client.get("/api/last-buy/999")
    assert r.status_code == 200
    assert r.json() == {"item_id": 999, "last_buy_price": None}
