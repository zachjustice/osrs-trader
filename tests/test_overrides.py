"""Phase 6: manual reclassification (flip_overrides) -- store, matching
re-flow, and persistence across re-import.

The delicate property under test: marking one offer `not_flip` pulls it out of
the FIFO pool AND re-flows matching deterministically for the rest, while the
excluded offer's value flows into the non-flip income/spend series (never
silently dropped).
"""

from __future__ import annotations

import json
import time

import pytest

from flip.tradelog.matching import build_timeseries, match_offers, summarize
from flip.tradelog.offers import (
    OfferStore,
    OverrideStore,
    import_offers,
    parse_plugin_json,
)


from conftest import offer_row as _o


# --------------------------------------------------------------------------
# OverrideStore
# --------------------------------------------------------------------------

class TestOverrideStore:
    def test_set_and_read(self, tmp_path):
        db = str(tmp_path / "m.db")
        with OverrideStore(db) as s:
            s.set_override("u1", "not_flip", 100)
            s.set_override("u2", "force_flip", 100)
            assert s.all_overrides() == {"u1": "not_flip", "u2": "force_flip"}
            assert s.not_flip_uuids() == {"u1"}

    def test_clear_deletes_row(self, tmp_path):
        db = str(tmp_path / "m.db")
        with OverrideStore(db) as s:
            s.set_override("u1", "not_flip", 100)
            s.set_override("u1", None, 200)
            assert s.all_overrides() == {}

    def test_invalid_value_raises(self, tmp_path):
        db = str(tmp_path / "m.db")
        with OverrideStore(db) as s:
            with pytest.raises(ValueError):
                s.set_override("u1", "garbage", 100)

    def test_upsert_replaces(self, tmp_path):
        db = str(tmp_path / "m.db")
        with OverrideStore(db) as s:
            s.set_override("u1", "not_flip", 100)
            s.set_override("u1", "force_flip", 200)
            assert s.all_overrides() == {"u1": "force_flip"}

    def test_survives_reopen(self, tmp_path):
        db = str(tmp_path / "m.db")
        with OverrideStore(db) as s:
            s.set_override("u1", "not_flip", 100)
        with OverrideStore(db) as s:
            assert s.not_flip_uuids() == {"u1"}


# --------------------------------------------------------------------------
# Overrides survive re-import (import only touches ge_offers)
# --------------------------------------------------------------------------

class TestOverridePersistence:
    def test_override_survives_reimport(self, tmp_path):
        db = str(tmp_path / "m.db")
        raw = {"trades": [{"id": 1, "name": "Item", "h": {"sO": [
            {"uuid": "b1", "b": True, "id": 1, "p": 100, "cQIT": 5,
             "tQIT": 5, "st": "BOUGHT", "t": 1000},
        ]}}]}
        live = tmp_path / "live.json"
        live.write_text(json.dumps(raw))
        with OfferStore(db) as store:
            import_offers(store, live_path=str(live), backup_path="")
        with OverrideStore(db) as ostore:
            ostore.set_override("b1", "not_flip", int(time.time()))
        # Re-import: must not wipe the override.
        with OfferStore(db) as store:
            import_offers(store, live_path=str(live), backup_path="")
        with OverrideStore(db) as ostore:
            assert ostore.not_flip_uuids() == {"b1"}


# --------------------------------------------------------------------------
# Determinism: excluding one buy re-pairs the sell with the next buy
# --------------------------------------------------------------------------

class TestFifoReflow:
    def _offers(self):
        # Two buys then one sell of 5 @ 200. Default FIFO: sell pairs with b1
        # (the older, cheaper buy). Excluding b1 re-pairs it with b2.
        return [
            _o("b1", True, 100, 5, "BOUGHT", 1000),
            _o("b2", True, 120, 5, "BOUGHT", 1500),
            _o("s1", False, 200, 5, "SOLD", 2000),
        ]

    def test_default_pairs_oldest_buy(self):
        r = match_offers(self._offers())
        assert len(r.lots) == 1
        lot = r.lots[0]
        assert lot.buy_uuid == "b1"
        assert lot.buy_price == 100
        # profit = 5*200 - tax(200)*5 - 5*100 = 1000 - 5*4 - 500 = 480
        assert lot.profit == 480

    def test_excluding_oldest_buy_repairs_with_next(self):
        r = match_offers(self._offers(), excluded_uuids={"b1"})
        assert len(r.lots) == 1
        lot = r.lots[0]
        # The sell now re-pairs with b2 (next FIFO buy), NOT b1.
        assert lot.buy_uuid == "b2"
        assert lot.buy_price == 120
        # profit = 5*200 - tax(200)*5 - 5*120 = 1000 - 20 - 600 = 380
        assert lot.profit == 380
        # b1's value must not vanish: it surfaces as a not_flip unmatched buy.
        nf = [u for u in r.unmatched_buys if u.reason == "not_flip"]
        assert len(nf) == 1
        assert nf[0].uuid == "b1"
        assert nf[0].price == 100 and nf[0].qty == 5

    def test_excluded_sell_becomes_non_flip_income(self):
        # One buy, two sells. Default: both sells pair against the buy (5 each
        # over a 10-qty buy). Excluding s1 leaves only s2 matched.
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000),
            _o("s1", False, 200, 5, "SOLD", 2000),
            _o("s2", False, 210, 5, "SOLD", 2500),
        ]
        r = match_offers(offers, excluded_uuids={"s1"})
        # Only s2 pairs (5 qty); 5 buy qty left unmatched.
        assert all(lot.sell_uuid == "s2" for lot in r.lots)
        assert sum(lot.qty for lot in r.lots) == 5
        nf = [u for u in r.unmatched_sells if u.reason == "not_flip"]
        assert len(nf) == 1 and nf[0].uuid == "s1"


# --------------------------------------------------------------------------
# Consistency: excluded value moves from flip profit into non-flip series
# --------------------------------------------------------------------------

class TestTimeseriesUnderOverride:
    def test_not_flip_buy_flows_to_non_flip_spend(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000),
            _o("b2", True, 120, 5, "BOUGHT", 1500),
            _o("s1", False, 200, 5, "SOLD", 2000),
        ]
        r = match_offers(offers, excluded_uuids={"b1"})
        ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells)
        total_spend = sum(d["non_flip_spend"] for d in ts["days"]) + ts["unrecognized_spend"]
        # b1 (excluded buy, cost 5*100=500) shows up as non-flip spend.
        assert total_spend == 500
