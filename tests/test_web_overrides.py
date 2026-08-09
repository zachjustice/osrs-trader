"""Phase 6: PUT /api/overrides/{uuid} + override threading through the derived
endpoints (flips / timeseries / top-items must all agree under an override)."""

from __future__ import annotations

import json

import pytest
from fastapi.testclient import TestClient

from flip.tradelog.offers import OfferStore, import_offers, parse_plugin_json
from flip.tradelog.web import create_app

from conftest import plugin_json as _plugin
from conftest import plugin_offer as _offer


@pytest.fixture
def env(tmp_path):
    db_path = str(tmp_path / "market.db")
    # Two buys then two sells of the same item so FIFO re-flow is observable.
    raw = _plugin({
        (1, "Item"): [
            _offer("b1", True, 100, 5, "BOUGHT", 1000, 1),
            _offer("b2", True, 120, 5, "BOUGHT", 1500, 1),
            _offer("s1", False, 200, 5, "SOLD", 2000, 1),
            _offer("s2", False, 210, 5, "SOLD", 2500, 1),
        ],
    })
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
    app = create_app(db_path=db_path, live_path=str(live), backup_path="")
    return TestClient(app), db_path, str(live)


class TestPutOverride:
    def test_set_not_flip_then_appears_in_offers(self, env):
        client, _, _ = env
        r = client.put("/api/overrides/b1", json={"override": "not_flip"})
        assert r.status_code == 200
        assert r.json() == {"uuid": "b1", "override": "not_flip"}
        offers = {o["uuid"]: o for o in client.get("/api/offers").json()}
        assert offers["b1"]["override"] == "not_flip"
        assert offers["b2"]["override"] is None

    def test_clear_with_null(self, env):
        client, _, _ = env
        client.put("/api/overrides/b1", json={"override": "not_flip"})
        r = client.put("/api/overrides/b1", json={"override": None})
        assert r.status_code == 200
        offers = {o["uuid"]: o for o in client.get("/api/offers").json()}
        assert offers["b1"]["override"] is None

    def test_unknown_uuid_404(self, env):
        client, _, _ = env
        r = client.put("/api/overrides/nope", json={"override": "not_flip"})
        assert r.status_code == 404

    def test_invalid_value_422(self, env):
        client, _, _ = env
        r = client.put("/api/overrides/b1", json={"override": "garbage"})
        assert r.status_code == 422

    def test_missing_override_key_422(self, env):
        client, _, _ = env
        r = client.put("/api/overrides/b1", json={})
        assert r.status_code == 422

    def test_force_flip_stored(self, env):
        client, _, _ = env
        r = client.put("/api/overrides/b1", json={"override": "force_flip"})
        assert r.status_code == 200
        offers = {o["uuid"]: o for o in client.get("/api/offers").json()}
        assert offers["b1"]["override"] == "force_flip"


class TestOverrideThreading:
    def test_not_flip_reflows_log_and_moves_value(self, env):
        client, _, _ = env
        # Baseline: both buys fully matched, 2 lots, qty 10.
        base = client.get("/api/flips").json()
        assert base["totals"]["qty"] == 10
        base_profit = base["totals"]["profit"]

        # Mark b1 not_flip: it drops from the log, s1 re-pairs with b2.
        client.put("/api/overrides/b1", json={"override": "not_flip"})
        after = client.get("/api/flips").json()
        # Only b2's 5 qty can now match; qty drops to 5.
        assert after["totals"]["qty"] == 5
        # No lot references b1 any more.
        for g in after["items"]:
            for lot in g["lots"]:
                assert lot["buy_uuid"] != "b1"

        # The value b1 represented shows up in timeseries non-flip spend.
        ts = client.get("/api/timeseries").json()
        total_spend = sum(d["non_flip_spend"] for d in ts["days"]) + ts["unrecognized_spend"]
        assert total_spend >= 500  # b1 cost 5*100

        assert after["totals"]["profit"] != base_profit

    def test_flips_and_timeseries_consistent_under_override(self, env):
        client, _, _ = env
        client.put("/api/overrides/b1", json={"override": "not_flip"})
        flips = client.get("/api/flips").json()
        ts = client.get("/api/timeseries").json()
        flip_profit_total = sum(d["flip_profit"] for d in ts["days"])
        assert flip_profit_total == flips["totals"]["profit"]

    def test_top_items_consistent_under_override(self, env):
        client, _, _ = env
        client.put("/api/overrides/b1", json={"override": "not_flip"})
        flips = client.get("/api/flips").json()
        top = client.get("/api/top-items").json()
        top_profit = sum(row["profit"] for row in top["items"])
        assert top_profit == flips["totals"]["profit"]

    def test_clear_restores_default(self, env):
        client, _, _ = env
        client.put("/api/overrides/b1", json={"override": "not_flip"})
        client.put("/api/overrides/b1", json={"override": None})
        after = client.get("/api/flips").json()
        assert after["totals"]["qty"] == 10  # back to baseline

    def test_override_survives_reimport(self, env):
        client, db_path, live = env
        client.put("/api/overrides/b1", json={"override": "not_flip"})
        r = client.post("/api/import")
        assert r.status_code == 200
        offers = {o["uuid"]: o for o in client.get("/api/offers").json()}
        assert offers["b1"]["override"] == "not_flip"
        # Still excluded from matching after re-import.
        after = client.get("/api/flips").json()
        assert after["totals"]["qty"] == 5


@pytest.fixture
def force_env(tmp_path):
    """A ledger where one buy has NO completion time (t=None) but a posted
    time -- the only population the default heuristic excludes, and thus the
    only place force_flip has real semantics (finding 3)."""
    db_path = str(tmp_path / "market.db")
    raw = _plugin({
        (1, "Item"): [
            # completion unknown (t=None), posted time known -> excluded by
            # default, re-includable via force_flip.
            _offer("b_none", True, 100, 5, "BOUGHT", None, 1, started=1000),
            _offer("s1", False, 200, 5, "SOLD", 2000, 1),
        ],
    })
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
    app = create_app(db_path=db_path, live_path=str(live), backup_path="")
    return TestClient(app)


class TestForceFlipEndpoint:
    def test_force_flip_reincludes_unknown_completion_offer(self, force_env):
        client = force_env
        # Baseline: b_none is excluded (unknown completion) -> no flips.
        base = client.get("/api/flips").json()
        assert base["items"] == []
        # force_flip b_none -> it re-enters matching (ordered by posted time)
        # and pairs with s1.
        r = client.put("/api/overrides/b_none", json={"override": "force_flip"})
        assert r.status_code == 200
        after = client.get("/api/flips").json()
        assert after["totals"]["qty"] == 5
        assert after["items"][0]["item_id"] == 1
        # And the three derived views stay consistent under force_flip.
        ts = client.get("/api/timeseries").json()
        assert sum(d["flip_profit"] for d in ts["days"]) == after["totals"]["profit"]
        top = client.get("/api/top-items").json()
        assert sum(row["profit"] for row in top["items"]) == after["totals"]["profit"]

    def test_clear_force_flip_reverts(self, force_env):
        client = force_env
        client.put("/api/overrides/b_none", json={"override": "force_flip"})
        client.put("/api/overrides/b_none", json={"override": None})
        assert client.get("/api/flips").json()["items"] == []
