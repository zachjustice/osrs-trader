"""Integration tests for GET /api/quote/{item_id}."""

from __future__ import annotations

import json
from types import SimpleNamespace

import pytest
from fastapi.testclient import TestClient

from flip.config import load_config
from flip.tradelog.offers import OfferStore, parse_plugin_json
from flip.tradelog.web import create_app

from conftest import plugin_json as _plugin
from conftest import plugin_offer as _offer


def _fake_evaluation(item_id, name, buy=None, sell=None, qty=None,
                      net_unit=None, e_profit=None, score=None, rejected=None,
                      latest_high=None, latest_low=None):
    best = None
    if buy is not None:
        best = SimpleNamespace(buy=buy, sell=sell, qty=qty, net_unit=net_unit,
                                e_profit=e_profit, score=score)
    return SimpleNamespace(item=SimpleNamespace(id=item_id, name=name), best=best, rejected=rejected,
                            latest_high=latest_high, latest_low=latest_low)


@pytest.fixture
def db_and_live(tmp_path):
    db_path = str(tmp_path / "market.db")
    raw = _plugin({})
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
    return db_path, str(live)


def test_quote_503_without_cfg(db_and_live):
    db_path, live = db_and_live
    app = create_app(db_path=db_path, live_path=live, backup_path="")
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 503


def test_quote_404_for_unknown_item(db_and_live, monkeypatch):
    db_path, live = db_and_live

    async def fake_evaluate_item(item_key, cfg):
        return None

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/99999999")
        assert r.status_code == 404


def test_quote_returns_priced_item_regardless_of_rejection(db_and_live, monkeypatch):
    db_path, live = db_and_live
    ev = _fake_evaluation(561, "Bird nest", buy=180, sell=190, qty=5000,
                           net_unit=8.5, e_profit=8500.0, score=4200.0,
                           rejected="liquidity", latest_high=192, latest_low=178)

    async def fake_evaluate_item(item_key, cfg):
        assert item_key == "561"
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        assert r.json() == {
            "item_id": 561, "name": "Bird nest", "buy": 180, "sell": 190,
            "qty": 5000, "net_unit": 8.5, "e_profit": 8500.0, "score": 4200.0,
            "rejected": "liquidity", "insta_buy": 192, "insta_sell": 178,
            "last_buy_price": None, "last_sell_price": None,
        }


def test_quote_includes_operators_own_last_trade_prices(tmp_path, monkeypatch):
    db_path = str(tmp_path / "market.db")
    raw = _plugin({
        (561, "Bird nest"): [
            _offer("b1", True, 180, 1, "BOUGHT", 1000),
            _offer("s1", False, 190, 1, "SOLD", 2000),
        ],
    })
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)

    ev = _fake_evaluation(561, "Bird nest", buy=180, sell=190, qty=5000,
                           net_unit=8.5, e_profit=8500.0, score=4200.0)

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=str(live), backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        body = r.json()
        assert body["last_buy_price"] == 180
        assert body["last_sell_price"] == 190


def test_quote_nulls_out_when_no_viable_quote(db_and_live, monkeypatch):
    db_path, live = db_and_live
    ev = _fake_evaluation(561, "Bird nest", rejected="coverage")

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        body = r.json()
        assert body["buy"] is None and body["sell"] is None and body["qty"] is None
        assert body["rejected"] == "coverage"
