"""Integration tests for GET /api/live-shortlist and its background scheduler."""

from __future__ import annotations

import json
import time
from pathlib import Path
from types import SimpleNamespace

import pytest
from fastapi.testclient import TestClient

from flip.config import load_config
from flip.estimators import Estimate, RoundTrip
from flip.evaluate import Evaluation, ItemMeta, Quote, allocate_live
from flip.tradelog.offers import OfferStore, parse_plugin_json
from flip.tradelog.web import _serialize_shortlist, create_app

from conftest import plugin_json as _plugin
from conftest import plugin_offer as _offer


def _push_entry(item_id, name, offer):
    """One OfferHistoryWal.Entry-shaped payload item: {id, name, offer} --
    the POST /api/offers body shape (see test_web_push_offers.py)."""
    return {"id": item_id, "name": name, "offer": offer}


def _real_eval(item_id, name, buy, sell, qty, limit=1000):
    """A real (non-stub) `Evaluation`/`Quote` pair that clears every check
    (empty `checks` -> `rejected is None`), so it can actually be run
    through `allocate_live` -- unlike `_fake_pair`'s `SimpleNamespace`,
    which only satisfies `_serialize_shortlist`.
    """
    p_buy = Estimate(p=0.9, n_eff=50)
    rt = RoundTrip(est=Estimate(p=0.9, n_eff=50), hold_h=1.0, n_conditioning=50)
    quote = Quote(q=0.5, buy=buy, sell=sell, net_unit=sell - buy, qty=qty,
                  p_buy=p_buy, rt=rt, slot_hours=1.0, full_flow=qty * 2.0)
    meta = ItemMeta(id=item_id, name=name, limit=limit, members=False)
    return Evaluation(item=meta, half_life_h=None, ou_source="test",
                       drift_per_horizon=None, coverage_bid=1.0, coverage_ask=1.0,
                       best=quote, checks=[])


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


def test_offer_push_refreshes_budget_without_waiting_for_scheduler(db_and_live, monkeypatch):
    """Regression test for the shortlist staying stuck at pre-trade
    gold/slots for up to `LIVE_SHORTLIST_INTERVAL_SECONDS` (5 minutes)
    after the operator completes a trade. `POST /api/offers` must re-fit
    the live shortlist to the new remaining_gold/remaining_slots itself
    (`_refresh_live_budget`), not wait for the next scheduler tick.
    """
    db_path, live = db_and_live
    real_eval = _real_eval(2, "Cannonball", 150, 160, 100)

    async def fake_run_pipeline(cfg, log=None, remaining_gold=None, remaining_slots=None,
                                 recent_buys=None):
        pairs = allocate_live([real_eval], cfg, remaining_gold, remaining_slots,
                               recent_buys=recent_buys)
        return [real_eval], pairs, []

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
        assert body["remaining_gold"] == cfg.available_gold
        assert body["remaining_slots"] == cfg.n_slots
        run_id_before = body["run_id"]

        # The operator places a real buy order, tying up gold and a slot --
        # OfferPusher pushes it to the server the instant it's posted.
        payload = [_push_entry(2, "Cannonball",
                                _offer("u1", True, 150, 0, "BUYING", int(time.time() * 1000), tqit=1000))]
        r = client.post("/api/offers", json=payload)
        assert r.status_code == 200 and r.json() == {"accepted": 1}

        # No sleep, no waiting for another scheduler tick -- the push itself
        # must have already re-fit the cached shortlist.
        body2 = client.get("/api/live-shortlist").json()
        assert body2["remaining_gold"] == cfg.available_gold - 150 * 1000
        assert body2["remaining_slots"] == cfg.n_slots - 1
        assert body2["open_offers"] == 1
        # The item scores/prices are unchanged (still from the last full
        # pipeline run) -- a budget-only refresh must not bump run_id, or
        # the RuneLite plugin would wrongly reset its skip pointer.
        assert body2["run_id"] == run_id_before


def test_manual_refresh_also_refreshes_budget_without_waiting_for_scheduler(db_and_live, monkeypatch):
    """Same fix, other trigger: a world hop or a plugin restart can also
    change which offers are open, and the operator hits Refresh
    (`POST /api/import`) rather than waiting on a completed-trade push.
    That must reach the same fast path (`_refresh_live_budget`).
    """
    db_path, live = db_and_live
    real_eval = _real_eval(2, "Cannonball", 150, 160, 100)

    async def fake_run_pipeline(cfg, log=None, remaining_gold=None, remaining_slots=None,
                                 recent_buys=None):
        pairs = allocate_live([real_eval], cfg, remaining_gold, remaining_slots,
                               recent_buys=recent_buys)
        return [real_eval], pairs, []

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
        assert body is not None and body["remaining_gold"] == cfg.available_gold

        # The plugin's own live JSON now shows an open buy offer (e.g.
        # written just before a world hop); the operator clicks Refresh.
        raw = _plugin({(2, "Cannonball"): [
            _offer("u2", True, 150, 0, "BUYING", int(time.time() * 1000), tqit=1000),
        ]})
        Path(live).write_text(json.dumps(raw))
        r = client.post("/api/import")
        assert r.status_code == 200

        body2 = client.get("/api/live-shortlist").json()
        assert body2["remaining_gold"] == cfg.available_gold - 150 * 1000
        assert body2["remaining_slots"] == cfg.n_slots - 1
