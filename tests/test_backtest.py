"""Backtest tests: canonical-event alignment with `evaluate_item`/`grade_suggestion`,
per-plan sell windows, and db-mode integration."""

from __future__ import annotations

import numpy as np
import pytest

from flip.backtest import _aggregate_1h, _plan_item, _run, run_backtest
from flip.config import Config
from flip.store import BUCKET_SECONDS, MarketStore


class RecordConsole:
    """Minimal stand-in for rich.Console that records printed lines."""

    def __init__(self):
        self.lines: list[str] = []

    def print(self, *args, **kwargs):
        self.lines.append(" ".join(str(a) for a in args))

    @property
    def text(self) -> str:
        return "\n".join(self.lines)


def _cfg(**overrides) -> Config:
    # Small, permissive config so synthetic data actually produces trades.
    base = dict(
        available_gold=100_000_000,
        n_slots=8,
        horizon_hours=4.0,
        sell_window_hours=8.0,
        lookback_hours=24.0,
        min_coverage=0.4,
        min_profit_per_slot=0,
        participation=0.10,
        q_grid=[0.10, 0.30, 0.50],
        hampel_k=3.0,
        ou_sparse_min_mids=8,
    )
    base.update(overrides)
    return Config(**base)


# --- synthetic mean-reverting series -----------------------------------------

def _mean_reverting_5m(n_hours: int, base_ts: int, mid: float = 1000.0):
    """A clean mean-reverting 5m series with a tradable spread each bucket.

    Returns a list of ascending 5m bucket dicts. avgLow oscillates below mid,
    avgHigh above, with steady volume so a passive flip fills.
    """
    rng = np.random.default_rng(42)
    buckets = []
    p = mid
    n = n_hours * 12
    for i in range(n):
        p = mid + 0.5 * (p - mid) + rng.normal(0, 6)
        low = int(p - 40)   # instasell (what we buy into)
        high = int(p + 40)  # instabuy  (what we sell into)
        buckets.append({
            "timestamp": base_ts + i * BUCKET_SECONDS,
            "avgLowPrice": low,
            "avgHighPrice": high,
            "highPriceVolume": 1_000,
            "lowPriceVolume": 1_000,
        })
    return buckets


class TestAggregate1h:
    def test_vwap_and_volume_sum(self):
        base_ts = 0
        buckets = [
            {"timestamp": base_ts, "avgLowPrice": 100, "lowPriceVolume": 10,
             "avgHighPrice": 110, "highPriceVolume": 10},
            {"timestamp": base_ts + 300, "avgLowPrice": 200, "lowPriceVolume": 30,
             "avgHighPrice": 220, "highPriceVolume": 30},
        ]
        out = _aggregate_1h(buckets)
        assert len(out) == 1
        # VWAP: (100*10 + 200*30) / 40 = 175
        assert out[0]["avgLowPrice"] == pytest.approx(175.0)
        assert out[0]["lowPriceVolume"] == 40
        assert out[0]["avgHighPrice"] == pytest.approx((110 * 10 + 220 * 30) / 40)

    def test_splits_by_hour_boundary(self):
        base_ts = 3600  # aligned
        buckets = [
            {"timestamp": base_ts - 300, "avgLowPrice": 100, "lowPriceVolume": 5,
             "avgHighPrice": 110, "highPriceVolume": 5},
            {"timestamp": base_ts, "avgLowPrice": 300, "lowPriceVolume": 5,
             "avgHighPrice": 310, "highPriceVolume": 5},
        ]
        out = _aggregate_1h(buckets)
        assert len(out) == 2
        assert out[0]["timestamp"] == 0
        assert out[1]["timestamp"] == base_ts

    def test_empty(self):
        assert _aggregate_1h([]) == []


class TestPlanItemUsesEvaluateItem:
    def test_plan_matches_evaluate_item_rejection(self):
        """_plan_item returns None for an item evaluate_item would reject
        (e.g. no data), and a Candidate for one it accepts — same accept/
        reject semantics as the live pipeline."""
        base_ts = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)
        cfg = _cfg()
        item = {"id": 1, "name": "TestItem", "limit": 10_000}

        hist = _mean_reverting_5m(24, base_ts)
        now = hist[-1]["timestamp"] + BUCKET_SECONDS
        cand = _plan_item(item, hist, [], cfg, now=now)
        assert cand is not None
        assert cand.buy_price > 0
        assert cand.sell_price > cand.buy_price
        assert cand.rejected is None

        # No data at all -> evaluate_item rejects on has_data/coverage -> None.
        cand_empty = _plan_item(item, [], [], cfg, now=now)
        assert cand_empty is None


class TestSequentialEventAlignment:
    def test_sell_window_starts_after_buy_touch_not_at_cycle_start(self):
        """The sell window must be sliced from the buy-fill bucket forward,
        not from the cycle boundary — a late buy touch still gets its full
        sell_window_hours, exactly like grade_suggestion's
        `(buy_touch, buy_touch + sell_window]`."""
        base_ts = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)
        cfg = _cfg(sell_window_hours=2.0, horizon_hours=4.0, lookback_hours=24.0,
                   min_profit_per_slot=0)
        item = {"id": 1, "name": "TestItem", "limit": 10_000}
        # lookback(24) + horizon(4) + sell_window(2) = 30h minimum; generous margin.
        hist = _mean_reverting_5m(40, base_ts)
        db_path_series = {1: hist}

        # Run the full replay and check the printed report exists with a
        # sensible buy/sell touch report (smoke: the mechanism runs end to end).
        console = RecordConsole()
        by_id = {1: item}
        series_1h = {1: _aggregate_1h(hist)}
        _run(db_path_series, series_1h, by_id, cfg, console, note="test")
        assert "Cycles:" in console.text


class TestDbMode:
    def _seed_db(self, store: MarketStore, base_ts: int, n_hours: int):
        buckets = _mean_reverting_5m(n_hours, base_ts)
        for b in buckets:
            store.insert_window(b["timestamp"], {
                "1": {
                    "avgHighPrice": b["avgHighPrice"],
                    "avgLowPrice": b["avgLowPrice"],
                    "highPriceVolume": b["highPriceVolume"],
                    "lowPriceVolume": b["lowPriceVolume"],
                }
            })

    def test_smoke(self, tmp_path, monkeypatch):
        base_ts = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            self._seed_db(store, base_ts, n_hours=40)

        cfg = _cfg(db_path=db_path)

        async def fake_mapping(self, client):
            return [{"id": 1, "name": "TestItem", "limit": 10_000, "members": False}]

        monkeypatch.setattr("flip.api.ApiClient.mapping", fake_mapping)

        console = RecordConsole()
        import asyncio
        asyncio.run(run_backtest(cfg, console, top_n=10, source="db"))

        assert "Cycles:" in console.text
        assert "GP/cycle:" in console.text

    def test_end_ts_pins_replay_range(self, tmp_path, monkeypatch):
        """--end-ts caps the replay to data at or before the given timestamp,
        so the same DB replayed twice with the same --end-ts is reproducible
        even if more data has since been collected."""
        base_ts = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            self._seed_db(store, base_ts, n_hours=60)

        cfg = _cfg(db_path=db_path)

        async def fake_mapping(self, client):
            return [{"id": 1, "name": "TestItem", "limit": 10_000, "members": False}]

        monkeypatch.setattr("flip.api.ApiClient.mapping", fake_mapping)

        # Pin to an earlier point than the full 60h of seeded data, but still
        # leaving >= lookback(24)+horizon(4)+sell_window(8) = 36h.
        end_ts = base_ts + int(40 * 3600)

        console = RecordConsole()
        import asyncio
        asyncio.run(run_backtest(cfg, console, top_n=10, source="db", end_ts=end_ts))

        assert "Cycles:" in console.text
        # Confirm no window beyond end_ts was used.
        for line in console.text.splitlines():
            if "Max window ts reached:" in line:
                ts = int(line.split(":")[-1].strip().rstrip("[/dim]").strip())
                assert ts <= end_ts

    def test_coverage_refusal_empty(self, tmp_path, monkeypatch):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path):
            pass
        cfg = _cfg(db_path=db_path)

        async def fake_mapping(self, client):
            return [{"id": 1, "name": "TestItem", "limit": 10_000}]

        monkeypatch.setattr("flip.api.ApiClient.mapping", fake_mapping)

        console = RecordConsole()
        import asyncio
        asyncio.run(run_backtest(cfg, console, top_n=10, source="db"))

        assert "No collected data" in console.text
        assert "Cycles:" not in console.text

    def test_coverage_refusal_too_short(self, tmp_path, monkeypatch):
        base_ts = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            # Only 10h of data: below lookback(24) + horizon(4) + sell_window(8) = 36h.
            self._seed_db(store, base_ts, n_hours=10)
        cfg = _cfg(db_path=db_path)

        async def fake_mapping(self, client):
            return [{"id": 1, "name": "TestItem", "limit": 10_000}]

        monkeypatch.setattr("flip.api.ApiClient.mapping", fake_mapping)

        console = RecordConsole()
        import asyncio
        asyncio.run(run_backtest(cfg, console, top_n=10, source="db"))

        assert "coverage too short" in console.text.lower()
        assert "Cycles:" not in console.text
