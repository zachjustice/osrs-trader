"""Tests for flip.series.MarketSeries — the dense regular grid."""

from __future__ import annotations

import hashlib
import json
from pathlib import Path

import numpy as np
import pytest

from flip.series import MarketSeries, Side

BUCKET_5M = 300
BUCKET_1H = 3600
CACHE = Path(".cache")
BASE = "https://prices.runescape.wiki/api/v1/osrs"

# Real cached API fixtures (item ids from the Phase 0 log).
FIRE_RUNE = 554      # dense commodity
MIND_SHIELD = 9731   # thin gear
BRONZE_DAGGER_P = 1221  # very thin


def _cache_path(item_id: int, step: str) -> Path:
    url = f"{BASE}/timeseries?timestep={step}&id={item_id}"
    return CACHE / (hashlib.sha256(url.encode()).hexdigest()[:24] + ".json")


def _load_api(item_id: int, step: str) -> list[dict]:
    p = _cache_path(item_id, step)
    if not p.exists():
        pytest.skip(f"cached API fixture missing: {p}")
    return json.loads(p.read_text())["data"]


# ---------------------------------------------------------------------------
# from_api / from_db construction
# ---------------------------------------------------------------------------

class TestFromApi:
    def test_dense_grid_from_gapless_rows(self):
        rows = [
            {"timestamp": 1000, "avgLowPrice": 10, "avgHighPrice": 12,
             "lowPriceVolume": 3, "highPriceVolume": 4},
            {"timestamp": 1000 + BUCKET_5M, "avgLowPrice": 11, "avgHighPrice": 13,
             "lowPriceVolume": 1, "highPriceVolume": 2},
        ]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        assert s.start == 1000
        assert len(s) == 2
        assert s.bid.tolist() == [10.0, 11.0]
        assert s.ask.tolist() == [12.0, 13.0]

    def test_interior_gap_becomes_nan(self):
        # A missing middle bucket must appear as a NaN slot on the dense grid.
        rows = [
            {"timestamp": 1000, "avgLowPrice": 10, "avgHighPrice": 12,
             "lowPriceVolume": 3, "highPriceVolume": 4},
            {"timestamp": 1000 + 2 * BUCKET_5M, "avgLowPrice": 11,
             "avgHighPrice": 13, "lowPriceVolume": 1, "highPriceVolume": 2},
        ]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        assert len(s) == 3
        assert np.isnan(s.bid[1]) and np.isnan(s.ask[1])
        assert s.bid_vol[1] == 0.0 and s.ask_vol[1] == 0.0

    def test_null_side_left_nan(self):
        rows = [
            {"timestamp": 1000, "avgLowPrice": None, "avgHighPrice": 12,
             "lowPriceVolume": 0, "highPriceVolume": 4},
        ]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        assert np.isnan(s.bid[0])
        assert s.ask[0] == 12.0
        assert s.bid_vol[0] == 0.0

    def test_empty(self):
        s = MarketSeries.from_api([], BUCKET_5M)
        assert len(s) == 0
        assert s.coverage(Side.BID) == 0.0

    def test_real_fire_rune_roundtrip(self):
        rows = _load_api(FIRE_RUNE, "5m")
        s = MarketSeries.from_api(rows, BUCKET_5M)
        # Every observed row lands on its exact grid slot.
        for b in rows:
            i = s.index_of(b["timestamp"])
            if b.get("avgLowPrice") is not None:
                assert s.bid[i] == float(b["avgLowPrice"])
            if b.get("avgHighPrice") is not None:
                assert s.ask[i] == float(b["avgHighPrice"])
        # Dense length spans first..last observed timestamp.
        span = (rows[-1]["timestamp"] - rows[0]["timestamp"]) // BUCKET_5M + 1
        assert len(s) == span


class TestFromDb:
    def test_grid_bounded_by_passed_start_end(self):
        # Real DB timestamps are 300-aligned. Grid from 900 to 1500 (the
        # per-item span the caller supplies) with one interior observation.
        rows = [
            {"timestamp": 1200, "avgLowPrice": 10, "avgHighPrice": 12,
             "lowPriceVolume": 3, "highPriceVolume": 4},
        ]
        s = MarketSeries.from_db(rows, 900, 1500, BUCKET_5M)
        assert s.start == 900
        assert len(s) == 3  # 900, 1200, 1500
        assert s.bid[1] == 10.0
        assert np.isnan(s.bid[0]) and np.isnan(s.bid[2])

    def test_start_aligned_down_to_bucket(self):
        rows = [{"timestamp": 1050, "avgLowPrice": 5, "avgHighPrice": 7,
                 "lowPriceVolume": 1, "highPriceVolume": 1}]
        s = MarketSeries.from_db(rows, 1050, 1050, BUCKET_5M)
        assert s.start == 900  # 1050 floored to a 300 grid → 900


# ---------------------------------------------------------------------------
# index_of / slice / coverage / mid / recency
# ---------------------------------------------------------------------------

class TestIndexing:
    def test_index_of_floors_onto_grid(self):
        rows = [{"timestamp": 1000, "avgLowPrice": 5, "avgHighPrice": 7,
                 "lowPriceVolume": 1, "highPriceVolume": 1},
                {"timestamp": 1000 + 3 * BUCKET_5M, "avgLowPrice": 5,
                 "avgHighPrice": 7, "lowPriceVolume": 1, "highPriceVolume": 1}]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        assert s.index_of(1000) == 0
        assert s.index_of(1000 + BUCKET_5M - 1) == 0   # mid-bucket floors down
        assert s.index_of(1000 + BUCKET_5M) == 1
        assert s.index_of(0) == 0                       # below start clamps
        assert s.index_of(10**12) == len(s) - 1         # above end clamps

    def test_coverage_is_exact_on_dense_grid(self):
        # 2 of 4 buckets traded on the bid side → coverage 0.5.
        rows = [
            {"timestamp": 1000, "avgLowPrice": 5, "avgHighPrice": None,
             "lowPriceVolume": 1, "highPriceVolume": 0},
            {"timestamp": 1000 + 3 * BUCKET_5M, "avgLowPrice": 6,
             "avgHighPrice": None, "lowPriceVolume": 1, "highPriceVolume": 0},
        ]
        s = MarketSeries.from_api(rows, BUCKET_5M)  # length 4 (interior gaps)
        assert len(s) == 4
        assert s.coverage(Side.BID) == pytest.approx(0.5)
        assert s.coverage(Side.ASK) == 0.0

    def test_mid_only_where_both_sides(self):
        rows = [
            {"timestamp": 1000, "avgLowPrice": 10, "avgHighPrice": 20,
             "lowPriceVolume": 1, "highPriceVolume": 1},
            {"timestamp": 1000 + BUCKET_5M, "avgLowPrice": 10,
             "avgHighPrice": None, "lowPriceVolume": 1, "highPriceVolume": 0},
        ]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        mid = s.mid()
        assert mid[0] == 15.0
        assert np.isnan(mid[1])

    def test_recency_weights_half_life(self):
        rows = [{"timestamp": 1000 + i * BUCKET_5M, "avgLowPrice": 5,
                 "avgHighPrice": 7, "lowPriceVolume": 1, "highPriceVolume": 1}
                for i in range(3)]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        now = s.end + 8 * 3600  # 8h after last bucket
        w = s.recency_weights(8.0, now)
        # last bucket is 8h old → 0.5; each earlier bucket is 300s older.
        assert w[-1] == pytest.approx(0.5)
        assert w[0] < w[-1]

    def test_slice_preserves_grid_origin(self):
        rows = [{"timestamp": 1000 + i * BUCKET_5M, "avgLowPrice": i + 1,
                 "avgHighPrice": i + 2, "lowPriceVolume": 1, "highPriceVolume": 1}
                for i in range(5)]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        sub = s.slice(1000 + BUCKET_5M, 1000 + 3 * BUCKET_5M)
        assert sub.start == 1000 + BUCKET_5M
        assert len(sub) == 3
        assert sub.bid.tolist() == [2.0, 3.0, 4.0]


# ---------------------------------------------------------------------------
# clean() — Hampel → NaN, estimation-only
# ---------------------------------------------------------------------------

class TestClean:
    def test_spike_becomes_nan(self):
        # One 5x spike among a flat series is filtered to NaN; neighbors survive.
        prices = [100.0] * 6 + [500.0] + [100.0] * 6
        rows = [{"timestamp": 1000 + i * BUCKET_5M, "avgLowPrice": p,
                 "avgHighPrice": p + 5, "lowPriceVolume": 1, "highPriceVolume": 1}
                for i, p in enumerate(prices)]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        c = s.clean()
        assert np.isnan(c.bid[6])          # the spike is gone
        assert c.bid_vol[6] == 0.0         # its volume is zeroed too
        assert not np.isnan(c.bid[5])      # neighbors kept

    def test_clean_matches_hampel_mask_on_observed(self):
        # The cleaned observed subsequence must equal estimators.hampel_mask
        # applied to the sparse observed array — same filter, dense vs sparse.
        from flip.estimators import hampel_mask
        rng = np.random.default_rng(1)
        prices = 100 + rng.normal(0, 2, 60)
        prices[20] = 400.0  # spike
        # sparse-with-gaps: drop every 5th bucket
        rows, obs = [], []
        for i, p in enumerate(prices):
            if i % 5 == 2:
                continue
            rows.append({"timestamp": 1000 + i * BUCKET_5M, "avgLowPrice": float(p),
                         "avgHighPrice": float(p) + 3, "lowPriceVolume": 1,
                         "highPriceVolume": 1})
            obs.append(float(p))
        s = MarketSeries.from_api(rows, BUCKET_5M)
        c = s.clean()
        main_mask = hampel_mask(np.array(obs), 12, 3.0)
        # Cleaned dense bid at observed slots equals observed[mask]; rejected → NaN.
        cleaned_obs = c.bid[~np.isnan(c.bid)]
        assert cleaned_obs.tolist() == np.array(obs)[main_mask].tolist()

    def test_clean_does_not_touch_raw_len(self):
        rows = [{"timestamp": 1000 + i * BUCKET_5M, "avgLowPrice": 100,
                 "avgHighPrice": 105, "lowPriceVolume": 1, "highPriceVolume": 1}
                for i in range(10)]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        assert len(s.clean()) == len(s)


# ---------------------------------------------------------------------------
# to_1h — VWAP rollup, no cleaning
# ---------------------------------------------------------------------------

class TestTo1h:
    def test_vwap_rollup(self):
        # Two 5m buckets in one hour: prices 10@vol1 and 20@vol3 → VWAP 17.5.
        rows = [
            {"timestamp": 3600, "avgLowPrice": 10, "avgHighPrice": 10,
             "lowPriceVolume": 1, "highPriceVolume": 1},
            {"timestamp": 3900, "avgLowPrice": 20, "avgHighPrice": 20,
             "lowPriceVolume": 3, "highPriceVolume": 3},
        ]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        h = s.to_1h()
        assert h.bucket_s == BUCKET_1H
        assert h.bid[0] == pytest.approx((10 * 1 + 20 * 3) / 4)
        assert h.bid_vol[0] == 4.0

    def test_empty_hour_is_nan(self):
        rows = [
            {"timestamp": 3600, "avgLowPrice": 10, "avgHighPrice": 10,
             "lowPriceVolume": 1, "highPriceVolume": 1},
            {"timestamp": 3600 + 2 * BUCKET_1H, "avgLowPrice": 20,
             "avgHighPrice": 20, "lowPriceVolume": 1, "highPriceVolume": 1},
        ]
        s = MarketSeries.from_api(rows, BUCKET_5M)
        h = s.to_1h()
        assert len(h) == 3
        assert np.isnan(h.bid[1])

    def test_real_fire_rune_to_1h(self):
        rows = _load_api(FIRE_RUNE, "5m")
        s = MarketSeries.from_api(rows, BUCKET_5M)
        h = s.to_1h()
        assert h.bucket_s == BUCKET_1H
        # Rolled-up hours span the same wall-clock window.
        assert h.start == s.start - (s.start % 3600)
        # A dense commodity has most hours populated.
        assert h.coverage(Side.BID) > 0.5

    def test_to_1h_idempotent_on_1h(self):
        rows = [{"timestamp": 3600 * i, "avgLowPrice": 10, "avgHighPrice": 12,
                 "lowPriceVolume": 1, "highPriceVolume": 1} for i in range(3)]
        s = MarketSeries.from_api(rows, BUCKET_1H)
        assert s.to_1h() is s


class TestReadOnlyArrays:
    """frozen=True must extend to the backing numpy arrays (Rule 3)."""

    @staticmethod
    def _series() -> MarketSeries:
        rows = [{"timestamp": t, "avgLowPrice": 10, "avgHighPrice": 12,
                 "lowPriceVolume": 3, "highPriceVolume": 4} for t in (900, 1200, 1500)]
        return MarketSeries.from_db(rows, 900, 1500, BUCKET_5M)

    def test_backing_arrays_are_read_only(self):
        s = self._series()
        for arr in (s.bid, s.ask, s.bid_vol, s.ask_vol):
            assert not arr.flags.writeable
            with pytest.raises(ValueError):
                arr[0] = 0.0

    def test_slice_view_is_read_only(self):
        s = self._series()
        sub = s.slice(900, 1500)
        assert not sub.bid.flags.writeable
        with pytest.raises(ValueError):
            sub.bid[0] = 0.0
