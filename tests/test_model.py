import numpy as np
import pytest

from flip.model import (
    capturable_volume,
    decay_weights,
    fill_probability,
    ge_tax,
    grid_decay_total,
    hampel_mask,
    ou_half_life,
    touch_fraction,
    vw_quantile,
)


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
