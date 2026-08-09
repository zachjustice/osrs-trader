"""Integration tests for GET /api/flips."""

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
            _offer("b2", True, 787500, 3, "BOUGHT", 1100, 1, started=600),
            _offer("s1", False, 825454, 3, "SOLD", 2000, 1),
            _offer("s2", False, 808500, 7, "SOLD", 3000, 1),
        ],
        (2, "Shark"): [  # buy-only
            _offer("b3", True, 800, 100, "BOUGHT", 1000, 2),
        ],
    })
    live = tmp_path / "live.json"
    live.write_text(json.dumps(raw))
    with OfferStore(db_path) as store:
        store.upsert_offers(parse_plugin_json(raw), imported_at=1)
    app = create_app(db_path=db_path, live_path=str(live), backup_path="")
    return TestClient(app)


def test_flips_returns_grouped_lots(client):
    r = client.get("/api/flips")
    assert r.status_code == 200
    body = r.json()
    # Only Verac's has flips; Shark is buy-only (no lots)
    names = {g["item_name"] for g in body["items"]}
    assert names == {"Verac's armour set"}
    verac = body["items"][0]
    assert verac["qty"] == 9  # 9 bought matched
    assert len(verac["lots"]) == 3
    assert body["totals"]["profit"] == verac["profit"]


def test_flips_lot_has_seven_columns(client):
    body = client.get("/api/flips").json()
    lot = body["items"][0]["lots"][0]
    for key in ("buy_price", "sell_price", "qty", "buy_posted_at_ms",
                "sell_completed_at_ms", "standing_ms", "profit"):
        assert key in lot


def test_flips_item_filter_substring(client):
    body = client.get("/api/flips", params={"item": "verac"}).json()
    assert len(body["items"]) == 1
    body2 = client.get("/api/flips", params={"item": "nonexistent"}).json()
    assert body2["items"] == []


def test_flips_item_filter_by_id(client):
    body = client.get("/api/flips", params={"item": "1"}).json()
    assert len(body["items"]) == 1
    assert body["items"][0]["item_id"] == 1


def test_flips_range_filter_reserved_params(client):
    # start after all sells -> no lots
    body = client.get("/api/flips", params={"start": 999_999}).json()
    assert body["items"] == []


def test_flips_start_end_seconds_converted_to_ms(client):
    # Sells complete at t=2000ms (s1) and t=3000ms (s2). API params are epoch
    # SECONDS; start=2 (2000ms) and end=2 (2000ms) should include only s1's lots.
    body = client.get("/api/flips", params={"start": 2, "end": 2}).json()
    assert len(body["items"]) == 1
    verac = body["items"][0]
    # s1 sold 3 units @825454 -> exactly one lot spanning qty 3 (or however
    # FIFO splits it), all with sell_completed_at_ms == 2000.
    assert verac["qty"] == 3
    for lot in verac["lots"]:
        assert lot["sell_completed_at_ms"] == 2000


def test_flips_start_boundary_is_inclusive(client):
    # start exactly at s1's completion second (2000ms == 2s) includes both
    # s1 (2000ms) and s2 (3000ms), since both are >= the start bound.
    body = client.get("/api/flips", params={"start": 2}).json()
    assert body["totals"]["qty"] == 9  # both s1 (3) and s2 (7)

    # start=3 excludes s1 (2000ms < 3000ms) but includes s2 (3000ms == 3s).
    # Only 9 units were bought total; s1 already consumed 3, leaving 6 of
    # s2's 7 requested units to actually match (the 7th is an unmatched sell).
    body2 = client.get("/api/flips", params={"start": 3}).json()
    assert body2["totals"]["qty"] == 6


def test_flips_end_boundary_is_inclusive(client):
    # end=2 (2000ms) includes s1 (2000ms <= 2000ms) but excludes s2 (3000ms).
    body = client.get("/api/flips", params={"end": 2}).json()
    assert body["totals"]["qty"] == 3


def test_flips_range_combined_with_item_filter(client):
    # Range narrows to s2's matched lots (qty 6, see boundary test above);
    # item filter for "shark" (buy-only, zero lots regardless) should still
    # yield nothing, while "verac" keeps the range-filtered result.
    body = client.get(
        "/api/flips", params={"start": 3, "item": "verac"}
    ).json()
    assert len(body["items"]) == 1
    assert body["items"][0]["qty"] == 6

    body2 = client.get(
        "/api/flips", params={"start": 3, "item": "shark"}
    ).json()
    assert body2["items"] == []


def test_flips_empty_range_returns_empty_not_error(client):
    # A range entirely before any activity -> empty result, 200 status.
    body = client.get("/api/flips", params={"start": 0, "end": 0}).json()
    assert body["items"] == []
    assert body["totals"]["profit"] == 0


def test_flips_whitespace_item_returns_all(client):
    # Finding 8: a whitespace-only filter means "no filter", not "match all"
    # via empty substring by accident -> same result as no item param.
    all_items = client.get("/api/flips").json()["items"]
    ws = client.get("/api/flips", params={"item": "   "}).json()["items"]
    assert {g["item_id"] for g in ws} == {g["item_id"] for g in all_items}


# --------------------------------------------------------------------------
# GET /api/timeseries (Phase 4)
# --------------------------------------------------------------------------

def test_timeseries_flip_series_equals_flips_total(client):
    # Full-history consistency: sum of the flip_profit series must equal
    # /api/flips' grand total profit over the identical (unbounded) range.
    flips_total = client.get("/api/flips").json()["totals"]["profit"]
    ts = client.get("/api/timeseries").json()
    series_total = sum(d["flip_profit"] for d in ts["days"])
    assert series_total == flips_total


def test_timeseries_flip_series_equals_flips_total_ranged(client):
    # Same consistency check, but with a start/end range applied identically
    # to both endpoints.
    params = {"start": 0, "end": 3}  # seconds; fixture sells at 2000ms/3000ms
    flips_total = client.get("/api/flips", params=params).json()["totals"]["profit"]
    ts = client.get("/api/timeseries", params=params).json()
    series_total = sum(d["flip_profit"] for d in ts["days"])
    assert series_total == flips_total


def test_timeseries_has_non_flip_series_keys(client):
    ts = client.get("/api/timeseries").json()
    assert "days" in ts
    for day in ts["days"]:
        assert set(day.keys()) == {"date", "flip_profit", "non_flip_income", "non_flip_spend"}


def test_timeseries_empty_range_returns_empty_days(client):
    # start=0/end=0 is a bounded but degenerate one-day range (epoch day
    # zero) with no activity -- it should zero-fill that single day, not
    # error. A genuinely "no possible days" case is start > end.
    body = client.get("/api/timeseries", params={"start": 0, "end": 0}).json()
    assert len(body["days"]) == 1
    assert body["days"][0]["flip_profit"] == 0

    body2 = client.get("/api/timeseries", params={"start": 100, "end": 0}).json()
    assert body2["days"] == []


def test_timeseries_no_item_param_accepted(client):
    # /api/timeseries intentionally has no `item` param (global-range-only
    # per the plan); passing one should just be ignored by FastAPI's query
    # parsing (extra query params are dropped, not errors).
    r = client.get("/api/timeseries", params={"item": "verac"})
    assert r.status_code == 200


# --------------------------------------------------------------------------
# GET /api/top-items (Phase 5)
# --------------------------------------------------------------------------

def test_top_items_returns_per_item_aggregates(client):
    body = client.get("/api/top-items").json()
    names = {row["item_name"] for row in body["items"]}
    # Only Verac's has matched flips; Shark is buy-only (zero lots -> absent).
    assert names == {"Verac's armour set"}
    row = body["items"][0]
    for key in ("item_id", "item_name", "qty", "profit", "buy_cost", "tax",
                "lot_count", "roi", "profit_per_unit"):
        assert key in row
    assert "lots" not in row  # per-lot detail omitted from this aggregate view


def test_top_items_consistent_with_flips_totals(client):
    # Required consistency check: per-item figures here must match /api/flips'
    # per-item totals for the same range.
    flips = client.get("/api/flips").json()
    top = client.get("/api/top-items").json()
    flips_by_id = {g["item_id"]: g for g in flips["items"]}
    top_by_id = {row["item_id"]: row for row in top["items"]}
    assert set(flips_by_id) == set(top_by_id)
    for item_id, g in flips_by_id.items():
        row = top_by_id[item_id]
        assert row["profit"] == g["profit"]
        assert row["buy_cost"] == g["buy_cost"]
        assert row["qty"] == g["qty"]
        assert row["tax"] == g["tax"]
        assert row["lot_count"] == len(g["lots"])


def test_top_items_consistent_with_flips_totals_ranged(client):
    # Same consistency check under a range that only includes s2's lots
    # (start=3 -> sell_completed_at_ms >= 3000, see boundary tests above).
    params = {"start": 3}
    flips = client.get("/api/flips", params=params).json()
    top = client.get("/api/top-items", params=params).json()
    flips_by_id = {g["item_id"]: g for g in flips["items"]}
    top_by_id = {row["item_id"]: row for row in top["items"]}
    assert set(flips_by_id) == set(top_by_id)
    for item_id, g in flips_by_id.items():
        row = top_by_id[item_id]
        assert row["profit"] == g["profit"]
        assert row["qty"] == g["qty"]


def test_top_items_range_scoping(client):
    # Narrower range -> subset of items/lower totals, same shrink pattern as
    # /api/flips' own range tests.
    unbounded = client.get("/api/top-items").json()
    narrowed = client.get("/api/top-items", params={"start": 3}).json()
    unbounded_qty = sum(row["qty"] for row in unbounded["items"])
    narrowed_qty = sum(row["qty"] for row in narrowed["items"])
    assert narrowed_qty <= unbounded_qty
    assert narrowed_qty == 6  # matches the flips boundary test's s2-only qty


def test_top_items_empty_range_returns_empty_not_error(client):
    body = client.get("/api/top-items", params={"start": 0, "end": 0}).json()
    assert body["items"] == []


def test_top_items_item_param_ignored(client):
    # top-items has no `item` param (it IS the per-item breakdown); passing
    # one should be silently ignored, not error.
    r = client.get("/api/top-items", params={"item": "verac"})
    assert r.status_code == 200
    assert len(r.json()["items"]) == 1
