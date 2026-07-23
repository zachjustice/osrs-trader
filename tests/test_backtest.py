"""Backtest tests: bucket-duration parameterization + db-mode integration."""

from __future__ import annotations

import numpy as np
import pytest

from flip.backtest import run_backtest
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
        lookback_hours=24.0,
        min_coverage=0.4,
        min_profit_per_slot=0,
        participation=0.10,
        q_grid=[0.10, 0.30, 0.50],
        rho=0.6,
        hampel_k=3.0,
    )
    base.update(overrides)
    return Config(**base)


# --- synthetic mean-reverting series -----------------------------------------

def _mean_reverting_1h(n_hours: int, base_ts: int, mid: float = 1000.0):
    """A clean mean-reverting 1h series with a tradable spread each hour.

    Returns a list of ascending 1h bucket dicts. avgLow oscillates below mid,
    avgHigh above, with steady volume so a passive flip fills.
    """
    rng = np.random.default_rng(42)
    buckets = []
    p = mid
    for i in range(n_hours):
        # AR(1) pull toward mid + small noise → mean-reverting, OU half-life finite.
        p = mid + 0.5 * (p - mid) + rng.normal(0, 6)
        # Wide spread so a passive flip reliably clears profit each cycle.
        low = int(p - 40)   # instasell (what we buy into)
        high = int(p + 40)  # instabuy  (what we sell into)
        # Large per-bucket volume (divisible by 12) so the per-bucket int() floor
        # of participation*volume is negligible and 1h vs 5m fills match closely.
        buckets.append({
            "timestamp": base_ts + i * 3600,
            "avgLowPrice": low,
            "avgHighPrice": high,
            "highPriceVolume": 12_000,
            "lowPriceVolume": 12_000,
        })
    return buckets


def _split_1h_to_5m(buckets_1h):
    """Express the same 1h data as 12 identical 5m sub-buckets per hour, with
    volume split evenly (so total capturable flow per hour is preserved)."""
    out = []
    for b in buckets_1h:
        per = 12
        hv = b["highPriceVolume"] // per
        lv = b["lowPriceVolume"] // per
        for j in range(per):
            out.append({
                "timestamp": b["timestamp"] + j * BUCKET_SECONDS,
                "avgLowPrice": b["avgLowPrice"],
                "avgHighPrice": b["avgHighPrice"],
                "highPriceVolume": hv,
                "lowPriceVolume": lv,
            })
    return out


class TestBucketDurationParameterization:
    def test_1h_vs_5m_equivalent_metrics(self):
        """Same underlying data at 1h vs. 5m-split granularity should produce
        matching cycle counts and near-identical P&L. Small differences are
        principled: integer volume splitting (200//12=16, ×12=192 vs 200) and
        per-bucket int() truncation of participation flow."""
        base_ts = 1_700_000_000 - (1_700_000_000 % 3600)
        cfg = _cfg()
        # lookback 24 + 2×horizon(4) = 32h minimum; give generous margin.
        n_hours = 60
        series_1h = _mean_reverting_1h(n_hours, base_ts)
        item = {"id": 1, "name": "TestItem", "limit": 10_000}

        from flip.backtest import _plan_item, _run
        exempt = frozenset()

        # Plans fit on identical lookback windows must be identical (prices/levels
        # don't depend on bucket count beyond touch fractions, which are grid-scaled).
        hist_1h = series_1h[:24]
        hist_5m = _split_1h_to_5m(hist_1h)
        plan_1h = _plan_item(item, hist_1h, cfg, exempt, bucket_hours=1.0)
        plan_5m = _plan_item(item, hist_5m, cfg, exempt, bucket_hours=BUCKET_SECONDS / 3600)
        assert plan_1h is not None and plan_5m is not None
        # Fitted levels are granularity-invariant: same volume-weighted quantiles.
        assert plan_1h["buy"] == plan_5m["buy"]
        assert plan_1h["sell"] == plan_5m["sell"]
        assert plan_1h["net"] == plan_5m["net"]
        # PRINCIPLED DIFFERENCE (not a bug): fill_probability uses
        # buckets_in_horizon as the exponent (1-(1-p)^(buckets*rho)). At 5m there
        # are 12× more independent touch opportunities per horizon than at 1h, so
        # 5m fill probability is legitimately higher — this mirrors the live 5m
        # model in pipeline.py, which also uses horizon/5m as the exponent.
        assert plan_5m["p_buy"] >= plan_1h["p_buy"]
        assert plan_5m["p_sell"] >= plan_1h["p_sell"]

        # Realized simulation P&L IS granularity-invariant: _simulate iterates
        # buckets summing capturable volume, so splitting an hour's flow across
        # 12 5m buckets yields (near-)identical fills. Compare aggregate replay.
        c1 = RecordConsole()
        c5 = RecordConsole()
        _run({1: series_1h}, {1: item}, cfg, c1, bucket_hours=1.0, note="1h")
        _run({1: _split_1h_to_5m(series_1h)}, {1: item}, cfg, c5,
             bucket_hours=BUCKET_SECONDS / 3600, note="5m")

        def total(text):
            for line in text.splitlines():
                if "Total:" in line:
                    # "... Total: 1,234 ..." → parse the number after "Total:"
                    frag = line.split("Total:")[1].strip().split()[0]
                    return float(frag.replace(",", ""))
            return None

        t1, t5 = total(c1.text), total(c5.text)
        assert t1 is not None and t5 is not None
        assert "Cycles:" in c1.text and "Cycles:" in c5.text
        # Same number of cycles.
        n1 = int(c1.text.split("Cycles:")[1].split()[0])
        n5 = int(c5.text.split("Cycles:")[1].split()[0])
        assert n1 == n5
        # P&L matches closely. The only principled residual difference is the
        # per-bucket int() floor of participation*volume: at fine granularity a
        # small per-bucket volume floors harder (e.g. 12×int(0.1×16)=12 vs
        # int(0.1×200)=20). We use large, 12-divisible per-bucket volume so that
        # floor is negligible here, leaving fills granularity-invariant.
        assert t1 != 0
        assert t5 == pytest.approx(t1, rel=0.02)


# --- db-mode integration ------------------------------------------------------

def _seed_db(store: MarketStore, base_ts: int, n_hours: int):
    """Seed the store with a full-market-ish set of 5m windows for item 1."""
    buckets = _split_1h_to_5m(_mean_reverting_1h(n_hours, base_ts))
    for b in buckets:
        store.insert_window(b["timestamp"], {
            "1": {
                "avgHighPrice": b["avgHighPrice"],
                "avgLowPrice": b["avgLowPrice"],
                "highPriceVolume": b["highPriceVolume"],
                "lowPriceVolume": b["lowPriceVolume"],
            }
        })


class TestDbMode:
    def test_smoke(self, tmp_path, monkeypatch):
        base_ts = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            _seed_db(store, base_ts, n_hours=60)

        cfg = _cfg(db_path=db_path)

        # Stub the only network call: /mapping.
        async def fake_mapping(self, client):
            return [{"id": 1, "name": "TestItem", "limit": 10_000, "members": False}]

        monkeypatch.setattr("flip.api.ApiClient.mapping", fake_mapping)

        console = RecordConsole()
        import asyncio
        asyncio.run(run_backtest(cfg, console, top_n=10, source="db"))

        assert "Cycles:" in console.text
        assert "GP/cycle:" in console.text

    def test_coverage_refusal_empty(self, tmp_path, monkeypatch):
        db_path = str(tmp_path / "market.db")
        # Create an empty store.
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
            # Only 10h of data: below lookback(24) + 2×horizon(8) = 32h.
            _seed_db(store, base_ts, n_hours=10)
        cfg = _cfg(db_path=db_path)

        async def fake_mapping(self, client):
            return [{"id": 1, "name": "TestItem", "limit": 10_000}]

        monkeypatch.setattr("flip.api.ApiClient.mapping", fake_mapping)

        console = RecordConsole()
        import asyncio
        asyncio.run(run_backtest(cfg, console, top_n=10, source="db"))

        assert "coverage too short" in console.text.lower()
        assert "Cycles:" not in console.text
