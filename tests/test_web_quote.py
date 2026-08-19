"""Integration tests for GET /api/quote/{item_id}."""

from __future__ import annotations

import json
from types import SimpleNamespace

import pytest
from fastapi.testclient import TestClient

from flip.config import Config, load_config
from flip.evaluate import cap_quote_to_budget
from flip.tradelog.offers import OfferStore, parse_plugin_json
from flip.tradelog.web import create_app

from conftest import plugin_json as _plugin
from conftest import plugin_offer as _offer


def _fake_evaluation(item_id, name, buy=None, sell=None, qty=None,
                      net_unit=None, e_profit=None, score=None, rejected=None,
                      latest_high=None, latest_low=None,
                      limit=10_000, best=None):
    if best is None and buy is not None:
        best = SimpleNamespace(buy=buy, sell=sell, qty=qty, net_unit=net_unit,
                                e_profit=e_profit, score=score)
    return SimpleNamespace(item=SimpleNamespace(id=item_id, name=name, limit=limit),
                            best=best, rejected=rejected,
                            latest_high=latest_high, latest_low=latest_low)


def _real_quote(buy, sell, qty, net_unit, full_flow=1000.0, slot_hours=1.0):
    """A real (frozen-dataclass) `evaluate.Quote`, needed by tests that
    exercise `cap_quote_to_budget`'s actual scaling (`dataclasses.replace` +
    `.cycle_profit(limit)`) -- a bare SimpleNamespace can't stand in there."""
    from flip.evaluate import Estimate, Quote, RoundTrip
    p_buy = Estimate(p=1.0, n_eff=50.0)
    rt = RoundTrip(est=Estimate(p=1.0, n_eff=50.0), hold_h=1.0, n_conditioning=50)
    return Quote(q=0.1, buy=buy, sell=sell, net_unit=net_unit, qty=qty,
                 p_buy=p_buy, rt=rt, slot_hours=slot_hours, full_flow=full_flow)


def _patch_live_remaining(monkeypatch, remaining_gold, remaining_slots, open_offers=0,
                           recent_buys=None):
    def fake_live_remaining(cfg, journal_path=None, live_path=None, backup_path=None):
        return remaining_gold, remaining_slots, {
            "open_offers": open_offers, "committed_gold": 0,
            "remaining_gold": remaining_gold, "remaining_slots": remaining_slots,
            "recent_buys": recent_buys or {},
        }
    monkeypatch.setattr("flip.cli._live_remaining", fake_live_remaining)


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
    _patch_live_remaining(monkeypatch, remaining_gold=50_000_000, remaining_slots=8)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        assert r.json() == {
            "item_id": 561, "name": "Bird nest", "buy": 180, "sell": 190,
            "qty": 5000, "net_unit": 8.5, "e_profit": 8500.0, "score": 4200.0,
            "full_qty": 5000, "live_capped": False,
            "rejected": "liquidity", "insta_buy": 192, "insta_sell": 178,
            "last_buy_price": None, "last_sell_price": None,
            "remaining_gold": 50_000_000, "remaining_slots": 8, "open_offers": 0,
            "remaining_buy_limit": 10_000,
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
    _patch_live_remaining(monkeypatch, remaining_gold=50_000_000, remaining_slots=8)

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
    _patch_live_remaining(monkeypatch, remaining_gold=50_000_000, remaining_slots=8)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        body = r.json()
        assert body["buy"] is None and body["sell"] is None and body["qty"] is None
        assert body["rejected"] == "coverage"
        assert body["full_qty"] is None and body["live_capped"] is False


def test_quote_full_budget_no_cap(db_and_live, monkeypatch):
    db_path, live = db_and_live
    ev = _fake_evaluation(561, "Bird nest", buy=180, sell=190, qty=5000,
                           net_unit=8.5, e_profit=8500.0, score=4200.0)

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)
    _patch_live_remaining(monkeypatch, remaining_gold=50_000_000, remaining_slots=8)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        body = r.json()
        assert body["qty"] == body["full_qty"] == 5000
        assert body["live_capped"] is False
        assert body["e_profit"] == 8500.0 and body["score"] == 4200.0


def test_quote_gold_capped_but_survives(db_and_live, monkeypatch):
    db_path, live = db_and_live
    quote = _real_quote(buy=1000, sell=1100, qty=100, net_unit=50.0, full_flow=1000.0)
    ev = _fake_evaluation(561, "Bird nest", best=quote, limit=1000)

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)
    _patch_live_remaining(monkeypatch, remaining_gold=30_000, remaining_slots=8)

    cfg = Config(min_profit_per_slot=1_000)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        body = r.json()

    capped = cap_quote_to_budget(ev, quote, 30_000, cfg)
    assert capped is not None
    assert 0 < capped.qty < quote.qty
    assert body["qty"] == capped.qty
    assert body["full_qty"] == quote.qty
    assert body["live_capped"] is True
    assert body["e_profit"] == pytest.approx(capped.e_profit)
    assert body["score"] == pytest.approx(capped.score)
    assert body["buy"] == quote.buy and body["sell"] == quote.sell and body["net_unit"] == quote.net_unit


def test_quote_gold_capped_and_fails_recheck(db_and_live, monkeypatch):
    db_path, live = db_and_live
    quote = _real_quote(buy=1000, sell=1100, qty=100, net_unit=50.0, full_flow=1000.0)
    ev = _fake_evaluation(561, "Bird nest", best=quote, limit=1000)

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)
    _patch_live_remaining(monkeypatch, remaining_gold=30_000, remaining_slots=8)

    cfg = Config(min_profit_per_slot=10_000_000)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        body = r.json()
        assert body["qty"] == 0
        assert body["e_profit"] == 0.0
        assert body["score"] == 0.0
        assert body["full_qty"] == quote.qty
        assert body["live_capped"] is True
        assert body["buy"] == quote.buy and body["sell"] == quote.sell and body["net_unit"] == quote.net_unit


def test_quote_zero_remaining_slots_forces_qty_zero(db_and_live, monkeypatch):
    db_path, live = db_and_live
    ev = _fake_evaluation(561, "Bird nest", buy=180, sell=190, qty=5000,
                           net_unit=8.5, e_profit=8500.0, score=4200.0)

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)
    _patch_live_remaining(monkeypatch, remaining_gold=50_000_000, remaining_slots=0)

    cfg = load_config(None)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        body = r.json()
        assert body["qty"] == 0
        assert body["e_profit"] == 0.0
        assert body["score"] == 0.0
        assert body["full_qty"] == 5000
        assert body["live_capped"] is True
        assert body["buy"] == 180 and body["sell"] == 190 and body["net_unit"] == 8.5
        assert body["remaining_slots"] == 0


def test_quote_recent_buys_caps_qty_to_remaining_buy_limit(db_and_live, monkeypatch):
    # The operator already bought most of this item's buy limit recently --
    # the quote must cap qty to what's ACTUALLY still purchasable, not the
    # item's full static limit, even though plenty of gold/slots are free.
    db_path, live = db_and_live
    quote = _real_quote(buy=1000, sell=1100, qty=100, net_unit=50.0, full_flow=1000.0)
    ev = _fake_evaluation(561, "Bird nest", best=quote, limit=1000)

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)
    _patch_live_remaining(monkeypatch, remaining_gold=1_000_000, remaining_slots=8,
                           recent_buys={561: 970})  # 30 units of the 1000 limit left

    cfg = Config(min_profit_per_slot=0)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        assert r.status_code == 200
        body = r.json()
        assert body["qty"] == 30
        assert body["full_qty"] == quote.qty
        assert body["live_capped"] is True
        assert body["remaining_buy_limit"] == 30
        assert body["buy"] == quote.buy and body["sell"] == quote.sell and body["net_unit"] == quote.net_unit


def test_quote_remaining_buy_limit_reported_even_when_it_does_not_bind(db_and_live, monkeypatch):
    # remaining_buy_limit is reported regardless of whether it's the
    # constraint that actually ends up binding qty.
    db_path, live = db_and_live
    quote = _real_quote(buy=1000, sell=1100, qty=100, net_unit=50.0, full_flow=1000.0)
    ev = _fake_evaluation(561, "Bird nest", best=quote, limit=1000)

    async def fake_evaluate_item(item_key, cfg):
        return ev

    monkeypatch.setattr("flip.cli._evaluate_item", fake_evaluate_item)
    _patch_live_remaining(monkeypatch, remaining_gold=1_000_000, remaining_slots=8,
                           recent_buys={561: 100})  # 900 of the 1000 limit still free -- doesn't bind

    cfg = Config(min_profit_per_slot=0)
    app = create_app(db_path=db_path, live_path=live, backup_path="", cfg=cfg)
    with TestClient(app) as client:
        r = client.get("/api/quote/561")
        body = r.json()
        assert body["remaining_buy_limit"] == 900
        assert body["qty"] == quote.qty  # unaffected: qty(100) < remaining_buy_limit(900)
        assert body["live_capped"] is False
