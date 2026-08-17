"""Integration tests for GET /api/tax-config."""

from __future__ import annotations

import json

import pytest
from fastapi.testclient import TestClient

from flip import tax
from flip.tradelog.offers import OfferStore, parse_plugin_json
from flip.tradelog.web import create_app

from conftest import plugin_json as _plugin


@pytest.fixture
def client(tmp_path):
    db_path = str(tmp_path / "market.db")
    raw = _plugin({})
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
    app = create_app(db_path=db_path, live_path=str(live), backup_path="")
    return TestClient(app)


def test_tax_config_matches_flip_tax_module(client):
    r = client.get("/api/tax-config")
    assert r.status_code == 200
    body = r.json()
    assert body["tax_rate"] == tax.TAX_RATE
    assert body["tax_cap_per_item"] == tax.TAX_CAP_PER_ITEM
    assert body["tax_min_price"] == tax.TAX_MIN_PRICE
    assert set(body["exempt_item_ids"]) == tax.DEFAULT_EXEMPT_IDS


def test_tax_config_exempt_ids_are_sorted(client):
    body = client.get("/api/tax-config").json()
    assert body["exempt_item_ids"] == sorted(body["exempt_item_ids"])
