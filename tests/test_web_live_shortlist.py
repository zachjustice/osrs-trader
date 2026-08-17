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


def _fake_pair(item_id, name, buy, sell, qty, net_unit, e_profit, score):
    ev = SimpleNamespace(item=SimpleNamespace(id=item_id, name=name))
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
    pairs = [_fake_pair(1, "Nature rune", 180, 190, 1000, 8.5, 8500.0, 4200.0)]
    rows = _serialize_shortlist(pairs)
    assert rows == [{
        "item_id": 1, "name": "Nature rune", "buy": 180, "sell": 190,
        "qty": 1000, "net_unit": 8.5, "e_profit": 8500.0, "score": 4200.0,
    }]


def test_serialize_shortlist_skips_none_evaluation():
    real = _fake_pair(1, "Nature rune", 180, 190, 1000, 8.5, 8500.0, 4200.0)
    assert _serialize_shortlist([(None, real[1]), real]) == _serialize_shortlist([real])


def test_live_shortlist_default_empty_without_scheduler(db_and_live):
    db_path, live = db_and_live
    app = create_app(db_path=db_path, live_path=live, backup_path="")
    client = TestClient(app)
    r = client.get("/api/live-shortlist")
    assert r.status_code == 200
    assert r.json() == {"run_id": None, "generated_at": None, "items": []}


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

    async def fake_run_pipeline(cfg):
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
