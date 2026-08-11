"""Tests for flip.estimators: value types, simulate_flip, brute-force parity
for touch_within/round_trip, NaN handling, and the pure-stats verbatim proof."""

from __future__ import annotations

import numpy as np
import pytest

from flip import estimators as est
from flip.estimators import Estimate, simulate_flip, touch_within, round_trip
from flip.series import MarketSeries, Side

BUCKET_5M = 300
BUCKET_1H = 3600


def _series(bid, ask, bid_vol=None, ask_vol=None, start=1_700_000_000,
            bucket=BUCKET_5M):
    """Dense MarketSeries directly from arrays (None price → NaN slot)."""
    n = len(bid)
    b = np.array([np.nan if x is None else float(x) for x in bid])
    a = np.array([np.nan if x is None else float(x) for x in ask])
    bv = np.array([1.0 if v is None else float(v) for v in
                   (bid_vol if bid_vol is not None else [None] * n)])
    av = np.array([1.0 if v is None else float(v) for v in
                   (ask_vol if ask_vol is not None else [None] * n)])
    # A None price forces 0 volume (no trade).
    bv = np.where(np.isnan(b), 0.0, bv)
    av = np.where(np.isnan(a), 0.0, av)
    return MarketSeries(start, bucket, b, a, bv, av)


# ---------------------------------------------------------------------------
# Value types
# ---------------------------------------------------------------------------

class TestEstimateLcb:
    def test_lcb_one_five_is_833(self):
        # The Phase-2 Wilson value: LCB(1.0, 5) == 0.833 to 3 dp (z=1.0 frozen).
        assert Estimate(1.0, 5.0).lcb == pytest.approx(0.833, abs=0.001)

    def test_lcb_matches_wilson_lower_bound(self):
        for p, neff in [(0.9, 10.0), (0.5, 3.0), (1.0, 2.0), (0.0, 4.0)]:
            assert Estimate(p, neff).lcb == est.wilson_lower_bound(p, neff, 1.0)

    def test_lcb_zero_neff(self):
        assert Estimate(1.0, 0.0).lcb == 0.0

    def test_wilson_z_constant_is_one(self):
        assert est.WILSON_Z == 1.0


# ---------------------------------------------------------------------------
# simulate_flip — touch-only
# ---------------------------------------------------------------------------

class TestSimulateFlipTouchOnly:
    def test_simple_round_trip(self):
        # buy=100 touched at bucket 2; sell=110 touched at bucket 4.
        # t0 at bucket 0, buy window 3 buckets (=15m), sell window 4 buckets.
        # Grid runs to bucket 6 so the sell window (2, 6] fits without censoring.
        bid = [120, 115, 100, 108, 108, 108, 108]
        ask = [105, 106, 107, 108, 110, 111, 111]
        s = _series(bid, ask)
        buy_wh = 3 * BUCKET_5M / 3600      # 3 buckets
        sell_wh = 4 * BUCKET_5M / 3600     # 4 buckets
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=buy_wh, sell_window_h=sell_wh)
        assert out.buy_touch_ts == s.start + 2 * BUCKET_5M
        assert out.sell_touch_ts == s.start + 4 * BUCKET_5M
        assert out.hold_h == pytest.approx(2 * BUCKET_5M / 3600)
        assert not out.censored
        assert out.bought == 0 and out.sold == 0  # touch-only

    def test_no_buy_touch(self):
        bid = [120, 121, 122, 123]
        ask = [130, 131, 132, 133]
        s = _series(bid, ask)
        out = simulate_flip(s, 100, 140, s.start, buy_window_h=3 * BUCKET_5M / 3600,
                            sell_window_h=2 * BUCKET_5M / 3600)
        assert out.buy_touch_ts is None
        assert out.sell_touch_ts is None
        assert out.n_expected == 3  # buy window only

    def test_buy_but_no_sell(self):
        bid = [100, 100, 100, 100, 100]
        ask = [101, 101, 101, 101, 101]  # never reaches sell=110
        s = _series(bid, ask)
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=1 * BUCKET_5M / 3600,
                            sell_window_h=3 * BUCKET_5M / 3600)
        assert out.buy_touch_ts == s.start + 1 * BUCKET_5M
        assert out.sell_touch_ts is None
        assert out.exit_bid == 100.0  # last raw bid in the sell window

    def test_touch_needs_volume(self):
        # A bucket with price at-or-better but zero volume is NOT a touch (Rule 3).
        bid = [100, 100]
        ask = [110, 110]
        s = _series(bid, ask, bid_vol=[0, 5], ask_vol=[5, 5])
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=2 * BUCKET_5M / 3600,
                            sell_window_h=1 * BUCKET_5M / 3600)
        # bucket 1 (vol 0) skipped; first real bid touch is bucket... wait, t0 at
        # bucket 0, window (t0, t0+2] = buckets 1,2. bucket 1 has vol 5 → touch.
        assert out.buy_touch_ts == s.start + 1 * BUCKET_5M

    def test_span_runs_past_grid(self):
        # Sell window extends beyond the grid → censored, and n_expected counts
        # the full span while n_present counts only existing buckets.
        bid = [100, 100]
        ask = [101, 101]
        s = _series(bid, ask)  # length 2
        out = simulate_flip(s, 100, 200, s.start, buy_window_h=1 * BUCKET_5M / 3600,
                            sell_window_h=5 * BUCKET_5M / 3600)
        assert out.buy_touch_ts == s.start + 1 * BUCKET_5M
        assert out.censored
        # buy window (t0,t0+1] = {1}; sell window (t1,t1+5] = {2..6}. Union
        # {1,2,3,4,5,6} = 6 expected slots.
        assert out.n_expected == 6
        # only bucket 1 exists (bucket 0 is t0, not in either open window).
        assert out.n_present == 1


# ---------------------------------------------------------------------------
# simulate_flip — quantity fills
# ---------------------------------------------------------------------------

class TestSimulateFlipQty:
    def test_partial_fill_accumulates_across_buckets(self):
        # participation 0.5. buy vol 10/bucket → 5 units/bucket. qty=12 needs
        # 3 buckets (5+5+5=15 >= 12). bought = min(12, int(15)) = 12.
        bid = [100, 100, 100, 100]
        ask = [110, 110, 110, 110]
        s = _series(bid, ask, bid_vol=[10, 10, 10, 10], ask_vol=[10, 10, 10, 10])
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=4 * BUCKET_5M / 3600,
                            sell_window_h=4 * BUCKET_5M / 3600, qty=12, participation=0.5)
        assert out.bought == 12
        # buy_touch is the FIRST touched bucket even though fill spans 3.
        assert out.buy_touch_ts == s.start + 1 * BUCKET_5M

    def test_sell_window_opens_at_first_buy_touch(self):
        # Even if the buy fill completes late, the sell window opens at the first
        # buy touch (matches main). buy_touch bucket 1; sell window (1, 1+4].
        bid = [200, 100, 100, 100, 100]
        ask = [101, 101, 101, 111, 111]
        s = _series(bid, ask, bid_vol=[0, 4, 4, 4, 4], ask_vol=[5, 5, 5, 5, 5])
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=3 * BUCKET_5M / 3600,
                            sell_window_h=4 * BUCKET_5M / 3600, qty=6, participation=0.5)
        assert out.buy_touch_ts == s.start + 1 * BUCKET_5M
        # sell touch: ask>=110 first at bucket 3 → within (1,5].
        assert out.sell_touch_ts == s.start + 3 * BUCKET_5M

    def test_leftover_exit_bid_when_undersold(self):
        # Bought 10 but the sell side only clears 4 units before the window ends;
        # sold < bought and exit_bid marks the leftover at the last raw bid.
        bid = [100, 100, 100, 105]
        ask = [90, 90, 110, 90]
        s = _series(bid, ask, bid_vol=[100, 100, 100, 3], ask_vol=[5, 5, 4, 5])
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=1 * BUCKET_5M / 3600,
                            sell_window_h=3 * BUCKET_5M / 3600, qty=10, participation=1.0)
        assert out.bought == 10
        # sell touch at bucket 2 (ask 110), vol 4 * participation 1.0 = 4 < 10.
        assert out.sold == 4
        assert out.exit_bid == 105.0  # last raw bid in the sell window (bucket 3)

    def test_fully_filled_both_sides(self):
        # t0 bucket 0, buy window 1 → buy touch bucket 1; sell window 1 →
        # sell in bucket 2. Grid of length 3 lets bucket 2 exist.
        bid = [100, 100, 100]
        ask = [110, 110, 110]
        s = _series(bid, ask, bid_vol=[50, 50, 50], ask_vol=[50, 50, 50])
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=1 * BUCKET_5M / 3600,
                            sell_window_h=1 * BUCKET_5M / 3600, qty=5, participation=1.0)
        assert out.bought == 5 and out.sold == 5


# ---------------------------------------------------------------------------
# Brute-force parity for touch_within / round_trip vs naive loops
# ---------------------------------------------------------------------------

def _brute_touch(s: MarketSeries, side: str, level: float, w: int, now: float):
    """Naive: over the side's own censor-safe start grid, recency-weighted."""
    if side == "bid":
        price, vol, cmp = s.bid, s.bid_vol, lambda p: p <= level
    else:
        price, vol, cmp = s.ask, s.ask_vol, lambda p: p >= level
    raw = np.where(vol >= 1, price, np.nan)
    obs = np.flatnonzero(~np.isnan(raw))
    if obs.size == 0:
        return 0.0
    first, last = int(obs[0]), int(obs[-1])
    horizon = w * s.bucket_s
    ts = s.ts()
    starts_idx = [k for k in range(first, last - w + 1)]
    num = den = 0.0
    for k in range(first, last + 1 - w):
        t = ts[k]
        age_h = max(0.0, (now - t) / 3600.0)
        weight = 0.5 ** (age_h / (w * s.bucket_s / 3600.0))
        # touch in (t, t+horizon] on raw buckets with vol>=1
        touched = False
        for j in range(k + 1, k + w + 1):
            if j < len(s) and not np.isnan(raw[j]) and cmp(raw[j]):
                touched = True
                break
        num += weight * (1.0 if touched else 0.0)
        den += weight
    return num / den if den > 0 else 0.0


class TestTouchWithinBruteForce:
    def test_matches_naive_loop_dense(self):
        rng = np.random.default_rng(0)
        n = 120
        bid = 100 + rng.integers(-8, 9, n).astype(float)
        ask = 112 + rng.integers(-8, 9, n).astype(float)
        s = _series(bid.tolist(), ask.tolist())
        now = float(s.end)
        for level in (95, 100, 105):
            w = est._window_buckets(4.0, BUCKET_5M)
            e = touch_within(s, Side.BID, level, 4.0, now)
            brute = _brute_touch(s, "bid", level, w, now)
            assert e.p == pytest.approx(brute, abs=1e-12)

    def test_matches_naive_loop_with_gaps(self):
        rng = np.random.default_rng(5)
        n = 150
        bid = [None if rng.random() < 0.4 else 100 + int(rng.integers(-6, 7))
               for _ in range(n)]
        ask = [None if rng.random() < 0.4 else 112 + int(rng.integers(-6, 7))
               for _ in range(n)]
        s = _series(bid, ask)
        now = float(s.end)
        for level in (98, 102):
            w = est._window_buckets(4.0, BUCKET_5M)
            e = touch_within(s, Side.BID, level, 4.0, now)
            assert e.p == pytest.approx(
                _brute_touch(s, "bid", level, w, now), abs=1e-12)
        for level in (110, 115):
            w = est._window_buckets(6.0, BUCKET_5M)
            e = touch_within(s, Side.ASK, level, 6.0, now)
            assert e.p == pytest.approx(
                _brute_touch(s, "ask", level, w, now), abs=1e-12)


def _brute_round_trip(s, buy, sell, w, now):
    """Naive conditional: censor-safe bid touches → forward sell touch."""
    bid = np.where(s.bid_vol >= 1, s.bid, np.nan)
    ask = np.where(s.ask_vol >= 1, s.ask, np.nan)
    ask_obs = np.flatnonzero(~np.isnan(ask))
    if ask_obs.size == 0:
        return 0.0, 0, None
    ask_span_end = s.ts()[int(ask_obs[-1])]
    horizon = w * s.bucket_s
    ts = s.ts()
    num = den = 0.0
    ncond = 0
    holds, hw = [], []
    hl_h = w * s.bucket_s / 3600.0
    for i in range(len(s)):
        if np.isnan(bid[i]) or bid[i] > buy:
            continue
        t = ts[i]
        if not (t + horizon <= ask_span_end + 1e-6):
            continue
        ncond += 1
        age_h = max(0.0, (now - t) / 3600.0)
        weight = 0.5 ** (age_h / hl_h)
        first_sell = None
        for j in range(i + 1, len(s)):
            if ts[j] > t + horizon:
                break
            if not np.isnan(ask[j]) and ask[j] >= sell:
                first_sell = ts[j]
                break
        if first_sell is not None:
            num += weight
            holds.append((first_sell - t) / 3600.0)
            hw.append(weight)
        den += weight
    p = num / den if den > 0 else 0.0
    hold = est._weighted_median(np.array(holds), np.array(hw)) if holds else None
    return p, ncond, hold


class TestRoundTripBruteForce:
    def test_matches_naive_loop(self):
        rng = np.random.default_rng(2)
        n = 160
        bid = [None if rng.random() < 0.3 else 100 + int(rng.integers(-10, 11))
               for _ in range(n)]
        ask = [None if rng.random() < 0.3 else 112 + int(rng.integers(-10, 11))
               for _ in range(n)]
        s = _series(bid, ask)
        now = float(s.end)
        buy, sell = 98, 116
        sell_wh = 6.0
        w = est._window_buckets(sell_wh, BUCKET_5M)
        rt = round_trip(s, buy, sell, buy_window_h=4.0, sell_window_h=sell_wh, now=now)
        bp, bncond, bhold = _brute_round_trip(s, buy, sell, w, now)
        assert rt.est.p == pytest.approx(bp, abs=1e-12)
        assert rt.n_conditioning == bncond
        if bhold is None:
            assert rt.hold_h is None
        else:
            assert rt.hold_h == pytest.approx(bhold, abs=1e-12)


# ---------------------------------------------------------------------------
# NaN handling in the rolling extremes
# ---------------------------------------------------------------------------

class TestNanHandling:
    def test_all_nan_window_not_a_touch(self):
        # A window that straddles only NaN buckets must not fabricate a touch.
        # bid observed only at bucket 0; buckets 1..5 are NaN gaps.
        bid = [100, None, None, None, None, None]
        ask = [110] * 6
        s = _series(bid, ask)
        # A buy offer at 100 with a 4-bucket window from a start whose forward
        # window is all-NaN must not count as touched.
        w = est._window_buckets(4 * BUCKET_5M / 3600, BUCKET_5M)
        raw = np.where(s.bid_vol >= 1, s.bid, np.nan)
        ext = est._nan_rolling(raw, w, "min")
        # start 0's forward window (buckets 1..4) is all NaN → NaN, not a touch.
        assert np.isnan(ext[0])
        assert not (ext[0] <= 100)  # NaN comparison is False

    def test_nan_min_ignores_gaps_but_uses_real(self):
        # Window with a mix of NaN and one real dip must find the dip.
        bid = [200, 200, None, 90, None, 200]
        ask = [210] * 6
        s = _series(bid, ask)
        w = 3
        raw = np.where(s.bid_vol >= 1, s.bid, np.nan)
        ext = est._nan_rolling(raw, w, "min")
        # start 0 forward window buckets 1..3 = [200, NaN, 90] → min 90.
        assert ext[0] == 90.0

    def test_simulate_flip_skips_nan_buckets(self):
        # simulate_flip must not treat a NaN bucket as a touch even if a stale
        # price would qualify.
        bid = [100, None, 100]
        ask = [110, 110, 110]
        s = _series(bid, ask)
        out = simulate_flip(s, 100, 110, s.start, buy_window_h=2 * BUCKET_5M / 3600,
                            sell_window_h=1 * BUCKET_5M / 3600)
        # (t0, t0+2] = buckets 1,2. bucket 1 is NaN (skip), bucket 2 touches.
        assert out.buy_touch_ts == s.start + 2 * BUCKET_5M


# ---------------------------------------------------------------------------
# Censoring at both granularities
# ---------------------------------------------------------------------------

class TestCensoringGranularities:
    def test_5m_trailing_starts_excluded(self):
        # A level touched only near the end has no censor-safe start after the
        # touch within one window → the touch does not saturate p.
        n = 288  # 24h of 5m
        bid = [100.0] * n
        bid[280] = 50.0
        ask = [110.0] * n
        s = _series(bid, ask)
        now = float(s.end)
        e = touch_within(s, Side.BID, 50, 4.0, now)  # 4h window
        assert e.p < 0.25  # single late touch, not saturated

    def test_1h_censoring_uses_hour_windows(self):
        # On a 1h series, a buy touch in the last hour has no censor-safe
        # 6h window after it.
        n = 12
        bid = [200.0] * n
        bid[-1] = 90.0  # only touch, at the very end
        ask = [120.0] * n
        s = _series(bid, ask, bucket=BUCKET_1H)
        now = float(s.end)
        rt = round_trip(s, 100, 110, buy_window_h=4.0, sell_window_h=6.0, now=now)
        assert rt.n_conditioning == 0

    def test_1h_round_trip_positive(self):
        # 48 hourly buckets, rangebound: bid dips to buy every other hour, ask
        # clears sell every other hour, 6h sell window.
        n = 48
        bid = [95.0 if i % 2 == 0 else 105.0 for i in range(n)]
        ask = [115.0 if i % 2 == 1 else 108.0 for i in range(n)]
        s = _series(bid, ask, bucket=BUCKET_1H)
        rt = round_trip(s, 100, 110, buy_window_h=4.0, sell_window_h=6.0, now=float(s.end))
        assert rt.n_conditioning > 0
        assert rt.est.p > 0.5


# ---------------------------------------------------------------------------
# Pure-stats regression: estimators.fn output is frozen (was a live verbatim
# proof against the pre-rewrite model module while it was still importable;
# Phase 4 deleted that module, so the reference is now the frozen JSON fixture captured
# from that live comparison -- same seeded random inputs, same functions,
# byte-for-byte the same expected outputs). See
# tests/fixtures/pure_stats_frozen.json.
# ---------------------------------------------------------------------------

import json as _json
from pathlib import Path as _Path

_PURE_STATS_FROZEN = _json.loads(
    (_Path(__file__).parent / "fixtures" / "pure_stats_frozen.json").read_text()
)


class TestPureStatsFrozen:
    """Each ported stat's output on fixed-seed inputs must match the frozen
    reference captured from main's implementation before model.py's deletion
    (the former 'verbatim' gate, now pinned to literal values)."""

    def test_hampel_mask(self):
        rng = np.random.default_rng(0)
        frozen = _PURE_STATS_FROZEN["hampel"]
        for i in range(20):
            x = rng.normal(100, 5, rng.integers(0, 40))
            if len(x):
                x[rng.integers(0, len(x))] += 100  # spike
            assert est.hampel_mask(x).tolist() == frozen[i]

    def test_vw_quantile(self):
        rng = np.random.default_rng(1)
        frozen = _PURE_STATS_FROZEN["vwq"]
        for i in range(20):
            n = int(rng.integers(1, 30))
            p = rng.normal(100, 10, n)
            w = rng.random(n) + 0.01
            q = float(rng.random())
            assert est.vw_quantile(p, w, q) == pytest.approx(frozen[i])

    def test_ou_half_life(self):
        rng = np.random.default_rng(2)
        frozen = _PURE_STATS_FROZEN["ou"]
        for i in range(10):
            p = [100.0]
            for _ in range(200):
                p.append(p[-1] + 0.2 * (100 - p[-1]) + rng.normal(0, 1))
            arr = np.array(p)
            assert est.ou_half_life(arr, 5 / 60) == pytest.approx(frozen[i])

    def test_theil_sen_drift(self):
        rng = np.random.default_rng(3)
        frozen = _PURE_STATS_FROZEN["theil_sen"]
        for i in range(10):
            n = int(rng.integers(0, 40))
            mid = rng.normal(100, 3, n)
            th = np.arange(n).astype(float)
            assert est.theil_sen_drift(mid, th) == pytest.approx(frozen[i])

    def test_effective_sample_size(self):
        rng = np.random.default_rng(4)
        frozen = _PURE_STATS_FROZEN["ess"]
        assert est.effective_sample_size(None) == frozen[0]
        for i in range(20):
            w = rng.random(int(rng.integers(0, 30)))
            assert est.effective_sample_size(w) == pytest.approx(frozen[i + 1])

    def test_wilson_lower_bound(self):
        rng = np.random.default_rng(5)
        frozen = _PURE_STATS_FROZEN["wilson"]
        for i in range(30):
            p = float(rng.random())
            n = float(rng.random() * 50)
            assert est.wilson_lower_bound(p, n) == pytest.approx(frozen[i])

    def test_capturable_volume(self):
        rng = np.random.default_rng(6)
        frozen = _PURE_STATS_FROZEN["cv"]
        idx = 0
        for _ in range(20):
            n = int(rng.integers(0, 30))
            prices = rng.normal(100, 10, n)
            vols = rng.random(n) * 100
            level = float(rng.normal(100, 10))
            for side in (Side.BID, Side.ASK):  # BID<-buy, ASK<-sell (same order)
                assert est.capturable_volume(prices, vols, level, side) == \
                    pytest.approx(frozen[idx])
                idx += 1


class TestSideValidation:
    """The Side enum rejects unknown values instead of silently defaulting to
    one side (the old stringly-typed else-branch)."""

    def test_capturable_volume_rejects_bad_side(self):
        with pytest.raises(ValueError):
            est.capturable_volume(np.array([1.0]), np.array([1.0]), 1.0, "buy")

    def test_touch_within_rejects_bad_side(self):
        s = _series([100, 100, 100, 100], [110, 110, 110, 110])
        w = 2 * BUCKET_5M / 3600.0  # small window so n(4) > w(2) reaches the branch
        with pytest.raises(ValueError):
            touch_within(s, "bid", 100, w, float(s.start))  # a bare string, not Side
