import numpy as np
import pytest

from flip.model import (
    capturable_volume,
    censor_safe_grid,
    decay_weights,
    effective_sample_size,
    fill_probability,
    ge_tax,
    grid_decay_total,
    hampel_mask,
    ou_half_life,
    overlap_capped_n_eff,
    round_trip_fraction,
    touch_fraction,
    vw_quantile,
    wilson_lower_bound,
    window_touch_fraction,
)

BUCKET_5M = 300


class TestGeTax:
    def test_normal(self):
        assert ge_tax(1000, 1) == 20

    def test_rounds_down(self):
        assert ge_tax(199, 1) == 3  # 3.98 → 3

    def test_below_min_price_untaxed(self):
        assert ge_tax(49, 1) == 0
        assert ge_tax(50, 1) == 1

    def test_cap(self):
        assert ge_tax(1_000_000_000, 1) == 5_000_000

    def test_exempt(self):
        assert ge_tax(10_000_000, 13190, exempt_ids={13190}) == 0


class TestVwQuantile:
    def test_uniform_weights_median(self):
        p = np.array([1.0, 2.0, 3.0, 4.0, 5.0])
        w = np.ones(5)
        assert vw_quantile(p, w, 0.5) == 3.0

    def test_heavy_weight_dominates(self):
        p = np.array([100.0, 200.0])
        w = np.array([98.0, 2.0])
        # 98% of volume traded at 100, so any q <= 0.98 lands on 100
        assert vw_quantile(p, w, 0.5) == 100.0
        assert vw_quantile(p, w, 0.99) == 200.0

    def test_unsorted_input(self):
        p = np.array([5.0, 1.0, 3.0])
        w = np.ones(3)
        assert vw_quantile(p, w, 0.1) == 1.0
        assert vw_quantile(p, w, 1.0) == 5.0


class TestHampel:
    def test_spike_removed(self):
        vals = np.array([100.0, 101, 99, 100, 500, 101, 100, 99, 100, 101, 100, 99, 100])
        mask = hampel_mask(vals, window=12, k=3)
        assert not mask[4]
        assert mask.sum() == len(vals) - 1

    def test_level_shift_kept(self):
        # genuine regime change: not a single outlier, should mostly survive
        vals = np.array([100.0] * 10 + [110.0] * 10)
        mask = hampel_mask(vals, window=6, k=3)
        assert mask[:8].all() and mask[-8:].all()

    def test_empty(self):
        assert hampel_mask(np.array([])).shape == (0,)


class TestOuHalfLife:
    def test_mean_reverting_series(self):
        rng = np.random.default_rng(42)
        p = [100.0]
        for _ in range(500):
            p.append(p[-1] + 0.3 * (100 - p[-1]) + rng.normal(0, 1))
        hl = ou_half_life(np.array(p), bucket_hours=5 / 60)
        assert hl is not None
        # theoretical: -ln2/ln(0.7) ≈ 1.94 buckets ≈ 0.16h
        assert 0.05 < hl < 0.5

    def test_random_walk_rejected(self):
        rng = np.random.default_rng(7)
        p = np.cumsum(rng.normal(0, 1, 500)) + 1000
        hl = ou_half_life(p, bucket_hours=5 / 60)
        assert hl is None or hl > 4  # either rejected or uselessly slow

    def test_trending_rejected(self):
        p = np.linspace(100, 200, 100) + np.random.default_rng(1).normal(0, 0.5, 100)
        assert ou_half_life(p, bucket_hours=5 / 60) is None

    def test_too_short(self):
        assert ou_half_life(np.array([1.0, 2.0, 3.0]), 1.0) is None


class TestFillProbability:
    def test_zero_touch(self):
        assert fill_probability(0.0, 48, 0.6) == 0.0

    def test_certain_touch(self):
        assert fill_probability(1.0, 48, 0.6) == 1.0

    def test_rho_haircut_reduces(self):
        full = fill_probability(0.1, 48, 1.0)
        cut = fill_probability(0.1, 48, 0.6)
        assert cut < full

    def test_monotone_in_touch_prob(self):
        assert fill_probability(0.2, 48, 0.6) > fill_probability(0.1, 48, 0.6)


class TestCapturableVolume:
    PRICES = np.array([100.0, 102, 98, 105])
    VOLS = np.array([10.0, 20, 30, 40])

    def test_buy_side_at_or_below(self):
        # buy offer at 100 only intercepts flow from buckets with avgLow <= 100
        assert capturable_volume(self.PRICES, self.VOLS, 100, "buy") == 40.0

    def test_sell_side_at_or_above(self):
        assert capturable_volume(self.PRICES, self.VOLS, 102, "sell") == 60.0

    def test_aggressive_level_captures_less(self):
        loose = capturable_volume(self.PRICES, self.VOLS, 105, "buy")
        tight = capturable_volume(self.PRICES, self.VOLS, 98, "buy")
        assert tight < loose

    def test_empty(self):
        assert capturable_volume(np.array([]), np.array([]), 100, "buy") == 0.0


class TestTouchFraction:
    def test_buy_side(self):
        prices = np.array([100.0, 102, 98, 105])
        # buy offer at 100 hit when avgLow <= 100 → 2 of 10 window buckets
        assert touch_fraction(prices, 100, "buy", 10) == pytest.approx(0.2)

    def test_sell_side(self):
        prices = np.array([100.0, 102, 98, 105])
        assert touch_fraction(prices, 102, "sell", 10) == pytest.approx(0.2)

    def test_empty_window(self):
        assert touch_fraction(np.array([]), 100, "buy", 0) == 0.0

    def test_uniform_weights_match_unweighted(self):
        prices = np.array([100.0, 102, 98, 105])
        weighted = touch_fraction(prices, 100, "buy", 10,
                                  weights=np.ones(4), total_weight=10.0)
        assert weighted == pytest.approx(touch_fraction(prices, 100, "buy", 10))

    def test_recent_touches_count_more(self):
        prices = np.array([100.0, 100.0])
        # same touch, but one bucket carries 4x the recency weight
        heavy = touch_fraction(prices[:1], 100, "buy", 10,
                               weights=np.array([4.0]), total_weight=10.0)
        light = touch_fraction(prices[:1], 100, "buy", 10,
                               weights=np.array([1.0]), total_weight=10.0)
        assert heavy == 4 * light


class TestDecayWeights:
    def test_now_is_full_weight(self):
        now = 1_000_000.0
        w = decay_weights(np.array([now]), now, 8.0)
        assert w[0] == pytest.approx(1.0)

    def test_half_life(self):
        now = 1_000_000.0
        ts = np.array([now, now - 8 * 3600, now - 16 * 3600])
        w = decay_weights(ts, now, 8.0)
        assert w == pytest.approx([1.0, 0.5, 0.25])

    def test_disabled_is_uniform(self):
        now = 1_000_000.0
        ts = np.array([now, now - 24 * 3600])
        assert decay_weights(ts, now, 0.0).tolist() == [1.0, 1.0]

    def test_grid_total_disabled(self):
        assert grid_decay_total(288, 5 / 60, 0.0) == 288.0

    def test_grid_total_below_bucket_count(self):
        # decayed grid always weighs less than the raw count
        total = grid_decay_total(288, 5 / 60, 8.0)
        assert 0 < total < 288

    def test_recency_shifts_quantile(self):
        # 12h at 100 followed by 12h at 150: the flat-window Q20 sits in the old
        # regime; with an 2h half-life the recent regime dominates.
        now = 1_000_000.0
        n = 144
        ts = np.array([now - (2 * n - i) * 300 for i in range(2 * n)], dtype=float)
        prices = np.array([100.0] * n + [150.0] * n)
        vols = np.ones(2 * n)
        assert vw_quantile(prices, vols, 0.2) == 100.0
        w = decay_weights(ts, now, 2.0)
        assert vw_quantile(prices, vols * w, 0.2) == 150.0


def _regular(n, start=0.0, bucket=BUCKET_5M):
    """n consecutive 5m timestamps starting at `start`."""
    return np.array([start + i * bucket for i in range(n)], dtype=float)


class TestWindowTouchFraction:
    def test_brute_force_match(self):
        # A dense regular series; brute-force count of censor-safe starts whose
        # forward 4-bucket window touches the level must match the estimator.
        ts = _regular(20)
        prices = np.array([10.0, 10, 10, 5, 10, 10, 10, 10, 10, 10,
                           10, 10, 10, 10, 10, 10, 10, 10, 10, 10])
        window = 4
        p_hat, n = window_touch_fraction(prices, ts, 5, "buy", window, BUCKET_5M)
        # censor-safe starts: t such that t + 4 buckets <= last ts. Last ts
        # index 19; start indices 0..15 (16 starts). A start touches 5 if the
        # single low print at index 3 falls in (start, start+4]: starts at
        # index -1..2 → indices 0,1,2 among valid starts qualify (start<3<=start+4).
        starts = censor_safe_grid(ts, window, BUCKET_5M)
        assert n == len(starts)
        hit_ts = ts[prices <= 5]
        horizon = window * BUCKET_5M
        brute = np.mean([
            bool(np.any((hit_ts > t) & (hit_ts <= t + horizon))) for t in starts
        ])
        assert p_hat == pytest.approx(brute)

    def test_single_touch_in_24h_is_not_saturated(self):
        # A level touched once over a 24h 5m series with a 4h window must yield
        # a small P, not ~1 (the old compounding bug).
        n = 288  # 24h of 5m
        ts = _regular(n)
        prices = np.full(n, 100.0)
        prices[100] = 50.0  # single touch of the buy level
        window = 48  # 4h in 5m buckets
        p_hat, _ = window_touch_fraction(prices, ts, 50, "buy", window, BUCKET_5M)
        assert p_hat < 0.25

    def test_censoring_excludes_trailing_starts(self):
        # Starts within one window of the end are not counted (as failures or
        # otherwise); n_starts reflects only censor-safe positions.
        ts = _regular(10)
        prices = np.full(10, 100.0)
        window = 4
        _, n = window_touch_fraction(prices, ts, 90, "buy", window, BUCKET_5M)
        assert n == 6  # indices 0..5 have a full 4-window after them

    def test_empty(self):
        p, n = window_touch_fraction(np.array([]), np.array([]), 5, "buy", 4, BUCKET_5M)
        assert (p, n) == (0.0, 0)

    def test_sell_side(self):
        ts = _regular(12)
        prices = np.full(12, 100.0)
        prices[5] = 150.0
        p, _ = window_touch_fraction(prices, ts, 150, "sell", 4, BUCKET_5M)
        assert p > 0


class TestRoundTripFraction:
    def _rangebound(self, n=40):
        # bid oscillates below buy often, ask above sell often, no trend.
        ts = _regular(n)
        bid = np.array([95.0 if i % 2 == 0 else 105.0 for i in range(n)])
        ask = np.array([115.0 if i % 2 == 1 else 108.0 for i in range(n)])
        return ts, bid, ask

    def test_downtrend_kills_conditional(self):
        # Bid touches buy late; ask only cleared the sell level early. After each
        # (late) buy touch the ask never reaches sell again → p ≈ 0, even though
        # each side's marginal touch fraction is high.
        n = 40
        ts = _regular(n)
        # Ask high early then falls; bid falls to buy level only in the back half.
        ask = np.array([200.0] * 20 + [90.0] * 20)
        bid = np.array([120.0] * 20 + [95.0] * 20)
        p, ncond = round_trip_fraction(bid, ts, ask, ts, 100, 150, 4, BUCKET_5M)
        assert ncond > 0
        assert p == pytest.approx(0.0)

    def test_rangebound_conditional_positive(self):
        ts, bid, ask = self._rangebound()
        p, ncond = round_trip_fraction(bid, ts, ask, ts, 100, 110, 4, BUCKET_5M)
        assert ncond > 0
        assert p > 0.5

    def test_empty_conditioning(self):
        ts = _regular(20)
        bid = np.full(20, 200.0)  # never touches buy=100
        ask = np.full(20, 120.0)
        p, ncond = round_trip_fraction(bid, ts, ask, ts, 100, 110, 4, BUCKET_5M)
        assert (p, ncond) == (0.0, 0)

    def test_censoring_conditioning(self):
        # Bid touches buy only in the last bucket → no censor-safe conditioning.
        ts = _regular(20)
        bid = np.full(20, 200.0)
        bid[-1] = 90.0
        ask = np.full(20, 120.0)
        _, ncond = round_trip_fraction(bid, ts, ask, ts, 100, 110, 4, BUCKET_5M)
        assert ncond == 0


BUCKET_1H = 3600


class TestRoundTripFraction1h:
    """Phase 3: the round-trip estimator runs on the 1h series for long sell
    windows. The math is bucket_seconds-agnostic, so a rangebound 1h series with
    a wide sell window should give a positive conditional and a plausible hold."""

    def test_1h_granularity_round_trip(self):
        # 48 hourly buckets, rangebound: bid dips to buy every other hour, ask
        # clears sell every other hour. sell window 6h = 6 hourly buckets.
        n = 48
        ts = _regular(n, bucket=BUCKET_1H)
        bid = np.array([95.0 if i % 2 == 0 else 105.0 for i in range(n)])
        ask = np.array([115.0 if i % 2 == 1 else 108.0 for i in range(n)])
        p, ncond = round_trip_fraction(bid, ts, ask, ts, 100, 110, 6, BUCKET_1H)
        assert ncond > 0
        assert p > 0.5

    def test_1h_censoring_uses_hour_windows(self):
        # A buy touch in the last hour has no censor-safe 6h window after it.
        n = 12
        ts = _regular(n, bucket=BUCKET_1H)
        bid = np.full(n, 200.0)
        bid[-1] = 90.0  # only touch, at the very end
        ask = np.full(n, 120.0)
        _, ncond = round_trip_fraction(bid, ts, ask, ts, 100, 110, 6, BUCKET_1H)
        assert ncond == 0


class TestExpectedHoldHours:
    def test_median_hold_over_successes(self):
        from flip.model import expected_hold_hours
        # Every buy touch is followed by a sell touch exactly 2 hours later.
        n = 24
        ts = _regular(n, bucket=BUCKET_1H)
        bid = np.array([95.0 for _ in range(n)])   # always touches buy
        ask = np.full(n, 90.0)
        # ask clears sell (=110) 2 buckets after each start; make asks high on
        # even+2 pattern: simplest is ask high everywhere so first hit is +1h.
        ask = np.full(n, 115.0)
        hold = expected_hold_hours(bid, ts, ask, ts, 100, 110, 6, BUCKET_1H)
        # First sell touch is the next bucket (1h) after each buy touch.
        assert hold == pytest.approx(1.0)

    def test_none_when_no_success(self):
        from flip.model import expected_hold_hours
        n = 24
        ts = _regular(n, bucket=BUCKET_1H)
        bid = np.full(n, 95.0)     # touches buy
        ask = np.full(n, 90.0)     # never clears sell=110
        hold = expected_hold_hours(bid, ts, ask, ts, 100, 110, 6, BUCKET_1H)
        assert hold is None

    def test_none_when_empty_conditioning(self):
        from flip.model import expected_hold_hours
        n = 20
        ts = _regular(n, bucket=BUCKET_1H)
        bid = np.full(n, 200.0)    # never touches buy
        ask = np.full(n, 115.0)
        assert expected_hold_hours(bid, ts, ask, ts, 100, 110, 6, BUCKET_1H) is None


class TestEffectiveSampleSize:
    def test_uniform_weights_recover_n(self):
        # Kish ESS of n equal weights is exactly n.
        for n in (1, 5, 20):
            w = np.ones(n)
            assert effective_sample_size(w) == pytest.approx(float(n))

    def test_one_dominant_weight_collapses_to_one(self):
        # A single huge weight dwarfing the rest → ESS ≈ 1.
        w = np.array([1e6, 1.0, 1.0, 1.0])
        assert effective_sample_size(w) == pytest.approx(1.0, abs=1e-3)

    def test_empty_and_zero(self):
        assert effective_sample_size(None) == 0.0
        assert effective_sample_size(np.array([])) == 0.0
        assert effective_sample_size(np.zeros(4)) == 0.0


class TestWilsonLowerBound:
    def test_n_eff_zero_is_zero(self):
        assert wilson_lower_bound(1.0, 0) == 0.0
        assert wilson_lower_bound(0.5, 0.0) == 0.0

    def test_lcb_below_point_estimate(self):
        # The lower bound never exceeds p_hat and strictly shrinks it for p<1.
        assert wilson_lower_bound(0.8, 10) < 0.8

    def test_p_hat_one_small_n(self):
        # Standard Wilson score LCB with the frozen z=1.0 constant: p_hat=1,
        # n_eff=5 → 0.833. (The plan's "≈0.68" illustration assumes a smaller
        # effective sample; the binding constraint is z=1.0 in code — see the
        # Phase 2 log entry. The property the phase needs is that a saturated
        # p_hat with a small n_eff is haircut well below 1.0, which holds.)
        assert wilson_lower_bound(1.0, 5) == pytest.approx(0.833, abs=0.01)
        assert wilson_lower_bound(1.0, 5) < 0.9
        # ~0.68 is reached near n_eff=2 at z=1.0.
        assert wilson_lower_bound(1.0, 2) == pytest.approx(0.667, abs=0.01)

    def test_more_data_tighter_bound(self):
        # Same p_hat, larger n_eff → LCB closer to p_hat.
        assert wilson_lower_bound(0.9, 50) > wilson_lower_bound(0.9, 5)


class TestOverlapCap:
    def test_cap_binds_when_windows_overlap(self):
        # 24h span, 4h window → at most 6 non-overlapping windows even if the
        # Kish ESS (many overlapping 5m starts) is far larger.
        w = np.ones(288)  # e.g. one per 5m over 24h — huge Kish ESS
        n_eff = overlap_capped_n_eff(w, span_hours=24.0, window_hours=4.0)
        assert n_eff <= 6.0
        assert n_eff == pytest.approx(6.0)

    def test_kish_binds_when_below_cap(self):
        # Two effective observations, span allows 6 → Kish (2) wins.
        w = np.ones(2)
        n_eff = overlap_capped_n_eff(w, span_hours=24.0, window_hours=4.0)
        assert n_eff == pytest.approx(2.0)

    def test_lcb_at_capped_n(self):
        # The point of the cap: a p_hat saturated at 1.0 over 24h of 5m starts
        # is NOT ranked as certain — the overlap cap holds n_eff to 6, so the
        # Wilson LCB is well below 1.0 (the anti-saturation mechanism).
        w = np.ones(288)
        n_eff = overlap_capped_n_eff(w, 24.0, 4.0)
        assert n_eff == pytest.approx(6.0)
        assert wilson_lower_bound(1.0, n_eff) < 0.9


class TestLcbRanking:
    def test_higher_n_eff_ranks_first(self):
        # Same point estimate, different effective sample sizes: the item with
        # more information has the higher LCB and therefore ranks first.
        p_hat = 0.9
        lcb_small = wilson_lower_bound(p_hat, overlap_capped_n_eff(np.ones(288), 24.0, 4.0))
        lcb_tiny = wilson_lower_bound(p_hat, overlap_capped_n_eff(np.ones(288), 8.0, 4.0))
        assert lcb_small > lcb_tiny
