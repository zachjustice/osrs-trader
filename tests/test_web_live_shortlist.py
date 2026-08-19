"""Integration tests for GET /api/live-shortlist and its background scheduler."""

from __future__ import annotations

import json
import time
from types import SimpleNamespace

import pytest
from fastapi.testclient import TestClient

from flip.config import load_config
from flip.tradelog.offers import OfferStore, parse_plugin_json
from flip.tradelog.web import _serialize_shortlist, create_app

from conftest import plugin_json as _plugin
from conftest import plugin_offer as _offer


def _fake_pair(item_id, name, buy, sell, qty, net_unit, e_profit, score,
                latest_high=None, latest_low=None):
    ev = SimpleNamespace(item=SimpleNamespace(id=item_id, name=name),
                          latest_high=latest_high, latest_low=latest_low)
    quote = SimpleNamespace(buy=buy, sell=sell, qty=qty, net_unit=net_unit,
                             e_profit=e_profit, score=score)
    return ev, quote


@pytest.fixture
def db_and_live(tmp_path):
    db_path = str(tmp_path / "market.db")
    raw = _plugin({})
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
    return db_path, str(live)


def test_serialize_shortlist_matches_print_shortlist_columns():
    pairs = [_fake_pair(1, "Nature rune", 180, 190, 1000, 8.5, 8500.0, 4200.0,
                         latest_high=192, latest_low=178)]
    rows = _serialize_shortlist(pairs)
    assert rows == [{
        "item_id": 1, "name": "Nature rune", "buy": 180, "sell": 190,
        "qty": 1000, "net_unit": 8.5, "e_profit": 8500.0, "score": 4200.0,
        "insta_buy": 192, "insta_sell": 178,
        "last_buy_price": None, "last_sell_price": None,
    }]


def test_serialize_shortlist_reads_last_trade_prices_from_offer_store(tmp_path):
    db_path = str(tmp_path / "market.db")
    raw = _plugin({
        (1, "Verac's armour set"): [
            _offer("b1", True, 785150, 6, "BOUGHT", 1000),
            _offer("b2", True, 787500, 3, "BOUGHT", 2000),
            _offer("s1", False, 825454, 3, "SOLD", 3000),
        ],
    })
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
        pairs = [_fake_pair(1, "Verac's armour set", 180, 190, 1000, 8.5, 8500.0, 4200.0)]
        rows = _serialize_shortlist(pairs, store)
    assert rows[0]["last_buy_price"] == 787500
    assert rows[0]["last_sell_price"] == 825454


def test_serialize_shortlist_skips_none_evaluation():
    real = _fake_pair(1, "Nature rune", 180, 190, 1000, 8.5, 8500.0, 4200.0)
    assert _serialize_shortlist([(None, real[1]), real]) == _serialize_shortlist([real])


def test_live_shortlist_default_empty_without_scheduler(db_and_live):
    db_path, live = db_and_live
    app = create_app(db_path=db_path, live_path=live, backup_path="")
    client = TestClient(app)
    r = client.get("/api/live-shortlist")
    assert r.status_code == 200
    assert r.json() == {
        "run_id": None, "generated_at": None, "items": [],
        "remaining_gold": None, "remaining_slots": None, "open_offers": None,
    }


def test_no_scheduler_task_without_cfg(db_and_live):
    # Without `cfg`, the startup handler must not create the background task
    # -- entering the TestClient context (which DOES run lifespan events)
    # must never trigger a real fetch against the wiki API.
    db_path, live = db_and_live
    app = create_app(db_path=db_path, live_path=live, backup_path="")
    with TestClient(app) as client:
        client.get("/api/live-shortlist")
        assert getattr(app.state, "live_shortlist_task", None) is None


def test_scheduler_populates_live_shortlist(db_and_live, monkeypatch):
    db_path, live = db_and_live
    pair = _fake_pair(2, "Cannonball", 150, 160, 5000, 9.0, 40000.0, 12000.0)

    async def fake_run_pipeline(cfg, log=None, remaining_gold=None, remaining_slots=None,
                                 recent_buys=None):
        assert remaining_gold == cfg.available_gold  # no open offers -> full budget
        assert remaining_slots == cfg.n_slots
        assert recent_buys == {}  # no recent buy history
        return [], [pair], []

    monkeypatch.setattr("flip.cli._run_pipeline", fake_run_pipeline)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        deadline = time.time() + 5
        body = None
        while time.time() < deadline:
            body = client.get("/api/live-shortlist").json()
            if body["run_id"] is not None:
                break
            time.sleep(0.05)
        assert body is not None and body["run_id"] is not None
        assert body["items"] == _serialize_shortlist([pair])
        assert body["remaining_gold"] == cfg.available_gold
        assert body["remaining_slots"] == cfg.n_slots
        assert body["open_offers"] == 0
