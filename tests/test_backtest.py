"""Backtest tests (Phase 4 rewrite): cycle loop -> evaluate() -> ONE
simulate_flip(qty=...) call per chosen candidate (Rule 2), db-mode
integration, --end-ts pinning, and the --trace output format Phase 5 diffs
against tests/golden/backtest.txt."""

from __future__ import annotations

import numpy as np
import pytest

from flip.backtest import _aggregate_1h, _apply_pnl, _run, run_backtest
from flip.config import Config
from flip.estimators import PARTICIPATION, simulate_flip
from flip.series import MarketSeries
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
        min_profit_per_slot=0,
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


class TestApplyPnl:
    """_apply_pnl turns a simulate_flip Outcome (with qty) into taxed P&L —
    the backtest's only P&L arithmetic; the fill itself is simulate_flip's,
    not backtest-local (Rule 2)."""

    def _outcome(self, bought, sold, exit_bid=None):
        from flip.estimators import Outcome
        return Outcome(buy_touch_ts=1000, sell_touch_ts=None, hold_h=None,
                       censored=False, n_present=1, n_expected=1,
                       bought=bought, sold=sold, exit_bid=exit_bid)

    def test_full_sell_taxed(self):
        cfg = _cfg()
        outcome = self._outcome(bought=100, sold=100)
        pnl = _apply_pnl(554, buy_price=10, sell_price=20, outcome=outcome,
                         cfg=cfg, exempt=frozenset())
        # tax = floor(20*0.02) = 0 (below tax_min_price 50 -> tax is actually 0
        # since 20 < 50); net = 20 - 0 - 10 = 10/unit * 100 = 1000.
        assert pnl == pytest.approx(1000.0)

    def test_leftover_marked_to_exit_bid(self):
        cfg = _cfg()
        outcome = self._outcome(bought=100, sold=60, exit_bid=18.0)
        pnl = _apply_pnl(554, buy_price=10, sell_price=20, outcome=outcome,
                         cfg=cfg, exempt=frozenset())
        sold_pnl = 60 * (20 - 0 - 10)
        leftover_pnl = 40 * (18.0 - 0 - 10)
        assert pnl == pytest.approx(sold_pnl + leftover_pnl)

    def test_no_buy_is_zero(self):
        cfg = _cfg()
        outcome = self._outcome(bought=0, sold=0)
        pnl = _apply_pnl(554, buy_price=10, sell_price=20, outcome=outcome,
                         cfg=cfg, exempt=frozenset())
        assert pnl == 0.0

    def test_leftover_without_exit_bid_not_marked(self):
        # exit_bid is None (no raw bid observed in the sell window) -> the
        # leftover contributes nothing (can't mark to a price that doesn't
        # exist), only the sold portion counts.
        cfg = _cfg()
        outcome = self._outcome(bought=100, sold=60, exit_bid=None)
        pnl = _apply_pnl(554, buy_price=10, sell_price=20, outcome=outcome,
                         cfg=cfg, exempt=frozenset())
        assert pnl == pytest.approx(60 * (20 - 0 - 10))


class TestSimulateFlipIsTheOnlyFillWalker:
    """Rule 2: backtest fills are simulate_flip(qty=...) calls, not a
    backtest-local bucket walker. Confirm the qty fill on a hand-built series
    matches simulate_flip's own documented semantics (partial fill, leftover
    exit_bid) — a regression guard that nothing reintroduces a second walker."""

    def test_qty_fill_and_leftover(self):
        base_ts = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)
        n = 20
        bid = np.full(n, np.nan)
        ask = np.full(n, np.nan)
        bid_vol = np.zeros(n)
        ask_vol = np.zeros(n)
        bid[2] = 100.0
        bid_vol[2] = 50.0  # participation 0.10 -> 5 units bought
        ask[5] = 110.0
        ask_vol[5] = 30.0  # participation 0.10 -> 3 units sold, 2 leftover
        s = MarketSeries(base_ts, BUCKET_SECONDS, bid, ask, bid_vol, ask_vol)
        outcome = simulate_flip(s, 100, 110, base_ts, buy_window_h=4.0, sell_window_h=4.0, qty=5,
                                participation=PARTICIPATION)
        assert outcome.bought == 5
        assert outcome.sold == 3
        assert outcome.exit_bid is None  # no raw bid observed in the sell window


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

    def test_trace_line_format(self, tmp_path, monkeypatch):
        """Phase 5 diffs new --trace output against tests/golden/backtest.txt
        per cycle; the line format must stay exactly
        'trace cycle=<t0> item=<id>:<name> buy=<px> sell=<px> bought=<qty>
        sold=<qty> pnl=<gp>'."""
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
        asyncio.run(run_backtest(cfg, console, top_n=10, source="db", trace=True))

        # RecordConsole doesn't render rich markup (a real Console strips
        # [dim]...[/dim] when printing to a terminal); strip it the same way
        # before matching, as the smoke test already does for "Max window ts
        # reached:".
        stripped_lines = [l.replace("[dim]", "").replace("[/dim]", "") for l in console.lines]
        trace_lines = [l for l in stripped_lines if "trace cycle=" in l]
        assert trace_lines, "expected at least one trace line"
        import re
        pattern = re.compile(
            r"trace cycle=\d+ item=\d+:\S+ buy=\d+ sell=\d+ bought=\d+ sold=\d+ pnl=-?\d+")
        for line in trace_lines:
            assert pattern.search(line), line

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
