import pytest

from flip.config import Config
from flip.pipeline import (
    Candidate,
    allocate,
    categorize,
    clean_series,
    evaluate_item,
    prefilter,
)


def make_5m_series(now, hours=24, low=100, high=110, low_vol=50, high_vol=50):
    """Dense synthetic 5m series ending at `now`."""
    out = []
    n = int(hours * 12)
    for i in range(n):
        out.append({
            "timestamp": int(now - (n - i) * 300),
            "avgLowPrice": low, "lowPriceVolume": low_vol,
            "avgHighPrice": high, "highPriceVolume": high_vol,
        })
    return out


class TestCategorize:
    def test_families(self):
        assert categorize("Ranarr seed") == "seed"
        assert categorize("Grimy ranarr weed") == "herb"
        assert categorize("Nature rune") == "rune"
        assert categorize("Prayer potion(4)") == "potion"

    def test_unknown_is_uncapped(self):
        assert categorize("Abyssal whip") is None


class TestPrefilter:
    CFG = Config(available_gold=10_000_000)

    def _mapping(self, **kw):
        return [{"id": 1, "name": "Test", "limit": 100, "members": True, **kw}]

    def test_passes_good_item(self):
        one_hour = {"1": {"avgHighPrice": 110, "avgLowPrice": 100,
                          "highPriceVolume": 500, "lowPriceVolume": 500}}
        assert len(prefilter(self._mapping(), one_hour, self.CFG)) == 1

    def test_rejects_thin_spread(self):
        one_hour = {"1": {"avgHighPrice": 102, "avgLowPrice": 100,
                          "highPriceVolume": 500, "lowPriceVolume": 500}}
        assert prefilter(self._mapping(), one_hour, self.CFG) == []

    def test_rejects_low_edge_flow(self):
        # 20/h at ~8gp net edge = 156 gp/h of capturable edge — not worth a slot
        one_hour = {"1": {"avgHighPrice": 110, "avgLowPrice": 100,
                          "highPriceVolume": 10, "lowPriceVolume": 10}}
        assert prefilter(self._mapping(), one_hour, self.CFG) == []

    def test_rejects_dead_item(self):
        one_hour = {"1": {"avgHighPrice": 50_000, "avgLowPrice": 40_000,
                          "highPriceVolume": 1, "lowPriceVolume": 1}}
        cfg = Config(available_gold=10_000_000, min_hourly_volume=5)
        assert prefilter(self._mapping(limit=70), one_hour, cfg) == []

    def test_passes_wide_spread_low_volume(self):
        # Mind Shield pattern: ~20/h, buy 40k → sell 50k, limit 70
        one_hour = {"1": {"avgHighPrice": 50_000, "avgLowPrice": 40_000,
                          "highPriceVolume": 10, "lowPriceVolume": 10}}
        out = prefilter(self._mapping(limit=70), one_hour, self.CFG)
        assert len(out) == 1
        assert out[0]["spread_1h"] == pytest.approx(0.25)

    def test_rejects_no_limit(self):
        one_hour = {"1": {"avgHighPrice": 110, "avgLowPrice": 100,
                          "highPriceVolume": 500, "lowPriceVolume": 500}}
        assert prefilter(self._mapping(limit=None), one_hour, self.CFG) == []

    def test_rejects_members_item_on_f2p(self):
        cfg = Config(available_gold=10_000_000, members=False)
        one_hour = {"1": {"avgHighPrice": 110, "avgLowPrice": 100,
                          "highPriceVolume": 500, "lowPriceVolume": 500}}
        assert prefilter(self._mapping(members=True), one_hour, cfg) == []

    def test_rejects_oversized_position(self):
        cfg = Config(available_gold=10_000)
        one_hour = {"1": {"avgHighPrice": 110, "avgLowPrice": 100,
                          "highPriceVolume": 500, "lowPriceVolume": 500}}
        assert prefilter(self._mapping(), one_hour, cfg) == []

    def test_blacklist(self):
        cfg = Config(available_gold=10_000_000, blacklist_ids=[1])
        one_hour = {"1": {"avgHighPrice": 110, "avgLowPrice": 100,
                          "highPriceVolume": 500, "lowPriceVolume": 500}}
        assert prefilter(self._mapping(), one_hour, cfg) == []


class TestCleanSeries:
    def test_full_coverage(self):
        now = 1_752_000_000
        cfg = Config()
        cleaned = clean_series(make_5m_series(now), cfg, now=now)
        assert cleaned.coverage_bid == pytest.approx(1.0)
        assert cleaned.coverage_ask == pytest.approx(1.0)
        assert len(cleaned.mid) == cleaned.total_buckets

    def test_null_buckets_not_forward_filled(self):
        now = 1_752_000_000
        series = make_5m_series(now)
        for b in series[::2]:
            b["avgLowPrice"] = None
        cleaned = clean_series(series, Config(), now=now)
        assert cleaned.coverage_bid == pytest.approx(0.5, abs=0.01)
        assert cleaned.coverage_ask == pytest.approx(1.0)

    def test_volume_concentration_detected(self):
        now = 1_752_000_000
        series = make_5m_series(now, low_vol=1, high_vol=1)
        series[100]["lowPriceVolume"] = 100_000
        cleaned = clean_series(series, Config(), now=now)
        assert cleaned.max_bucket_vol_frac > 0.9


class TestImpactFreeSizing:
    """qty floor for small orders (impact_free_units) vs participation sizing."""

    NOW = 1_752_000_000

    def _evaluate(self, cfg, low_vol, high_vol, limit=8):
        # Wide 4k spread so the item survives edge/tax checks regardless of vol.
        series = make_5m_series(self.NOW, low=40_000, high=44_000,
                                low_vol=low_vol, high_vol=high_vol)
        cleaned = clean_series(series, cfg, now=self.NOW)
        item = {"id": 1, "name": "Test shield", "limit": limit}
        latest = {"high": 44_000, "highTime": self.NOW,
                  "low": 40_000, "lowTime": self.NOW}
        return evaluate_item(item, cleaned, [], latest, cfg, now=self.NOW)

    def test_low_flow_gear_gets_full_flow_not_zero(self):
        # 1 unit/bucket = 12 units of flow per 1h horizon; participation 0.01
        # → 0.12 → int 0 pre-floor. With the floor, size to min(flow=12, 8)=8,
        # capped at limit 8.
        cfg = Config(participation=0.01, impact_free_units=8, horizon_hours=1.0)
        cand = self._evaluate(cfg, low_vol=1, high_vol=1)
        assert cand.qty == 8
        assert ("min_qty", True, "qty=8") in cand.checks

    def test_floor_disabled_restores_participation_only(self):
        cfg = Config(participation=0.01, impact_free_units=0, horizon_hours=1.0)
        cand = self._evaluate(cfg, low_vol=1, high_vol=1)
        assert cand.qty == 0
        assert ("min_qty", False, "qty=0") in cand.checks

    def test_commodity_sizing_unchanged(self):
        # 50/bucket = 600 units over the 1h horizon; participation 0.1 → 60
        # dominates the 8-unit floor.
        cfg = Config(participation=0.10, impact_free_units=8, horizon_hours=1.0,
                     recency_half_life_hours=0)
        cand = self._evaluate(cfg, low_vol=50, high_vol=50, limit=1000)
        assert cand.qty == 60

    def test_no_flow_still_sizes_zero(self):
        # Volume-0 buckets are dropped in cleaning: no capturable flow at all,
        # so the floor must not conjure size out of nothing.
        cfg = Config(participation=0.10, impact_free_units=8, min_coverage=0.0)
        series = make_5m_series(self.NOW, low=40_000, high=44_000,
                                low_vol=0, high_vol=0)
        cleaned = clean_series(series, Config(), now=self.NOW)
        item = {"id": 1, "name": "Test shield", "limit": 8}
        cand = evaluate_item(item, cleaned, [], None, cfg, now=self.NOW)
        assert cand.qty == 0


class TestLcbWiring:
    """Phase 2: evaluate_item ranks on LCB values, keeps point estimates."""

    NOW = 1_752_000_000

    def _cand(self, cfg):
        series = make_5m_series(self.NOW, low=40_000, high=44_000,
                                low_vol=5, high_vol=5)
        cleaned = clean_series(series, cfg, now=self.NOW)
        item = {"id": 1, "name": "Test shield", "limit": 100}
        latest = {"high": 44_000, "highTime": self.NOW,
                  "low": 40_000, "lowTime": self.NOW}
        return evaluate_item(item, cleaned, [], latest, cfg, now=self.NOW)

    def test_lcb_not_above_point_estimate(self):
        cfg = Config(participation=0.1, impact_free_units=8, horizon_hours=1.0,
                     min_profit_per_slot=0)
        c = self._cand(cfg)
        assert c.buy_price  # scored
        assert c.p_fill_buy_lcb <= c.p_fill_buy
        assert c.p_fill_sell_lcb <= c.p_fill_sell

    def test_e_profit_uses_lcb_not_point(self):
        # The journaled ranking value is the LCB-based EV, which is <= the EV
        # a naive point-estimate product would give (LCB <= p_hat, both sides).
        cfg = Config(participation=0.1, impact_free_units=8, horizon_hours=1.0,
                     min_profit_per_slot=0)
        c = self._cand(cfg)
        point_ev = c.net_unit * c.qty * c.p_fill_buy * c.p_fill_sell
        assert c.e_profit <= point_ev + 1e-6
        # And it equals the LCB product (within the chosen-q best).
        assert c.e_profit == pytest.approx(
            c.net_unit * c.qty * c.p_fill_buy_lcb * c.p_fill_sell_lcb, rel=1e-6)

    def test_n_eff_populated_and_capped(self):
        # 24h span, 1h window → n_eff capped at 24 non-overlapping windows.
        cfg = Config(participation=0.1, impact_free_units=8, horizon_hours=1.0,
                     min_profit_per_slot=0)
        c = self._cand(cfg)
        assert 0 < c.n_eff_buy <= 24.0 + 1e-6


class TestSparseOUFallback:
    """Mean-reversion fit falls back to 1h mids when 5m mids are sparse."""

    NOW = 1_752_000_000

    def _sparse_cleaned(self, cfg):
        # Bid and ask never share a bucket → zero 5m mids, always sparse.
        series = []
        n = int(24 * 12)
        for i in range(n):
            b = {"timestamp": int(self.NOW - (n - i) * 300),
                 "avgLowPrice": None, "lowPriceVolume": 0,
                 "avgHighPrice": None, "highPriceVolume": 0}
            if i % 2 == 0:
                b["avgLowPrice"], b["lowPriceVolume"] = 40_000, 2
            else:
                b["avgHighPrice"], b["highPriceVolume"] = 44_000, 2
            series.append(b)
        return clean_series(series, cfg, now=self.NOW)

    def _series_1h(self, mids):
        return [{"timestamp": int(self.NOW - (len(mids) - i) * 3600),
                 "avgHighPrice": m + 1000, "avgLowPrice": m - 1000,
                 "highPriceVolume": 10, "lowPriceVolume": 10}
                for i, m in enumerate(mids)]

    def _evaluate(self, cfg, series_1h):
        cleaned = self._sparse_cleaned(cfg)
        assert len(cleaned.mid) == 0
        item = {"id": 1, "name": "Test shield", "limit": 70}
        latest = {"high": 44_000, "highTime": self.NOW,
                  "low": 40_000, "lowTime": self.NOW}
        return evaluate_item(item, cleaned, series_1h, latest, cfg, now=self.NOW)

    def test_sparse_rangebound_passes_on_1h_fit(self):
        # Mean-reverting hourly mids: 6h-period oscillation around 42k
        # (AR(1) fit sees β = cos ω − 1 ≈ −0.5; pure ping-pong would give
        # β = −2, which ou_half_life rightly rejects as degenerate).
        import math
        mids = [42_000 + 1500 * math.sin(2 * math.pi * i / 6) for i in range(48)]
        cand = self._evaluate(Config(), self._series_1h(mids))
        checks = dict((n, (ok, d)) for n, ok, d in cand.checks)
        ok, detail = checks["mean_reversion"]
        assert ok and "1h fit" in detail
        assert cand.half_life_h is not None

    def test_sparse_trending_still_rejected(self):
        # Steady 0.5%/h decline: no reversion on the 1h fit either.
        mids = [50_000 - 250 * i for i in range(48)]
        cand = self._evaluate(Config(), self._series_1h(mids))
        checks = dict((n, (ok, d)) for n, ok, d in cand.checks)
        ok, detail = checks["mean_reversion"]
        assert not ok and "1h fit" in detail

    def test_dense_5m_still_uses_5m_fit(self):
        cfg = Config()
        series = make_5m_series(self.NOW, low=40_000, high=44_000,
                                low_vol=5, high_vol=5)
        # Oscillate the levels (6-bucket period) so the 5m mid mean-reverts.
        import math
        for i, b in enumerate(series):
            bump = int(500 * math.sin(2 * math.pi * i / 6))
            b["avgLowPrice"] += bump
            b["avgHighPrice"] += bump
        cleaned = clean_series(series, cfg, now=self.NOW)
        assert len(cleaned.mid) >= cfg.ou_sparse_min_mids
        item = {"id": 1, "name": "Test shield", "limit": 70}
        latest = {"high": 44_000, "highTime": self.NOW,
                  "low": 40_000, "lowTime": self.NOW}
        cand = evaluate_item(item, cleaned, [], latest, cfg, now=self.NOW)
        checks = dict((n, (ok, d)) for n, ok, d in cand.checks)
        ok, detail = checks["mean_reversion"]
        assert ok and "5m fit" in detail


class TestSlotHourRanking:
    """Phase 3: allocation ranks by gp/slot-hour, and a slow fat flip can lose
    to a fast modest one even with higher raw E[profit]."""

    def _cand(self, i, e_profit, score, buy=100, qty=100):
        return Candidate(id=i, name=f"item{i}", limit=qty, buy_price=buy, qty=qty,
                         e_profit=e_profit, score=score, net_unit=10)

    def test_slot_hour_score_flips_order(self):
        cfg = Config(n_slots=2, min_profit_per_slot=0)
        # Slow fat: 300k profit but a 30h slot → 10k/slot-hr.
        slow = self._cand(1, e_profit=300_000, score=300_000 / 30)
        # Fast modest: 120k profit but a 3h slot → 40k/slot-hr.
        fast = self._cand(2, e_profit=120_000, score=120_000 / 3)
        picked = allocate([slow, fast], cfg)
        # Fast wins the top slot despite lower raw E[profit].
        assert picked[0].id == 2
        # Under a raw-E[profit] ranking the order would have been reversed.
        assert slow.e_profit > fast.e_profit


class TestExpectedSlotHours:
    """Phase 3: the slot-hour denominator's failure branch dominates when the
    sell is unlikely, penalising uncertain sellers in the ranking."""

    NOW = 1_752_000_000

    def _cand(self, cfg):
        # Wide-spread thin book: bid dips low sometimes, ask spikes high rarely
        # so the round trip is uncertain (low p_sell) — the failed-sell branch
        # then dominates the slot-hour estimate.
        series = make_5m_series(self.NOW, low=40_000, high=48_000,
                                low_vol=3, high_vol=1)
        cleaned = clean_series(series, cfg, now=self.NOW)
        item = {"id": 1, "name": "Test shield", "limit": 100}
        latest = {"high": 48_000, "highTime": self.NOW,
                  "low": 40_000, "lowTime": self.NOW}
        return evaluate_item(item, cleaned, [], latest, cfg, now=self.NOW)

    def test_failed_sell_branch_dominates_at_low_p_sell(self):
        cfg = Config(participation=0.1, impact_free_units=8, horizon_hours=4.0,
                     sell_window_hours=36.0, min_profit_per_slot=0)
        c = self._cand(cfg)
        assert c.buy_price  # scored
        # slot_hours = horizon/2 + p_sell_lcb*hold + (1-p_sell_lcb)*sell_window.
        # The full-window failure branch must be a large part of the total when
        # p_sell_lcb is low; check it against a reconstruction.
        hold = c.expected_hold_h if c.expected_hold_h is not None else cfg.sell_window_hours
        expected = (cfg.horizon_hours / 2
                    + c.p_fill_sell_lcb * hold
                    + (1 - c.p_fill_sell_lcb) * cfg.sell_window_hours)
        assert c.slot_hours == pytest.approx(expected, rel=1e-6)
        # With a low p_sell_lcb the failure branch alone exceeds half the slot.
        if c.p_fill_sell_lcb < 0.5:
            fail_branch = (1 - c.p_fill_sell_lcb) * cfg.sell_window_hours
            assert fail_branch > c.slot_hours / 2


class TestHalfLifeGate:
    """Phase 3: the mean-reversion half-life gate is retargeted from horizon to
    the (longer) sell window, so items that revert slower than the 4h buy window
    but inside the 36h sell window are no longer rejected."""

    NOW = 1_752_000_000

    def _sparse_cleaned(self, cfg):
        # Bid and ask never share a bucket → zero 5m mids → OU fits on 1h mids.
        series = []
        n = int(24 * 12)
        for i in range(n):
            b = {"timestamp": int(self.NOW - (n - i) * 300),
                 "avgLowPrice": None, "lowPriceVolume": 0,
                 "avgHighPrice": None, "highPriceVolume": 0}
            if i % 2 == 0:
                b["avgLowPrice"], b["lowPriceVolume"] = 40_000, 3
            else:
                b["avgHighPrice"], b["highPriceVolume"] = 44_000, 3
            series.append(b)
        return clean_series(series, cfg, now=self.NOW)

    def _series_1h(self, mids):
        return [{"timestamp": int(self.NOW - (len(mids) - i) * 3600),
                 "avgHighPrice": m + 1000, "avgLowPrice": m - 1000,
                 "highPriceVolume": 10, "lowPriceVolume": 10}
                for i, m in enumerate(mids)]

    def test_gate_uses_sell_window(self):
        import math
        # A slow mean-reverting hourly mid: a long period gives a half-life
        # above the 4h buy window but below the 36h sell window.
        mids = [42_000 + 1500 * math.sin(2 * math.pi * i / 20) for i in range(48)]
        cfg = Config(horizon_hours=4.0, sell_window_hours=36.0)
        cleaned = self._sparse_cleaned(cfg)
        assert len(cleaned.mid) == 0
        item = {"id": 1, "name": "Mind shield", "limit": 70}
        latest = {"high": 44_000, "highTime": self.NOW,
                  "low": 40_000, "lowTime": self.NOW}
        cand = evaluate_item(item, cleaned, self._series_1h(mids), latest, cfg,
                             now=self.NOW)
        checks = dict((n, (ok, d)) for n, ok, d in cand.checks)
        # A half-life was fit and the gate detail references the sell window.
        assert cand.half_life_h is not None
        assert "half_life" in checks
        ok, detail = checks["half_life"]
        assert "sell window" in detail
        # The half-life is above the 4h buy window (would fail the old gate)…
        assert cand.half_life_h > cfg.horizon_hours
        # …but at/below the 36h sell window, so the retargeted gate passes.
        assert cand.half_life_h <= cfg.sell_window_hours
        assert ok


class TestAllocate:
    def _cand(self, i, e_profit, buy=100, qty=100, category=None, score=None):
        # Allocation ranks by gp/slot-hour (score); default it to e_profit so
        # profit-ordered fixtures keep their intended order.
        return Candidate(id=i, name=f"item{i}", limit=qty, buy_price=buy, qty=qty,
                         e_profit=e_profit,
                         score=e_profit if score is None else score,
                         net_unit=10, category=category)

    def test_slots_respected(self):
        cfg = Config(n_slots=2, min_profit_per_slot=0)
        cands = [self._cand(i, e_profit=1000 - i) for i in range(5)]
        assert len(allocate(cands, cfg)) == 2

    def test_sorted_by_profit(self):
        cfg = Config(n_slots=2, min_profit_per_slot=0)
        cands = [self._cand(1, 100), self._cand(2, 300), self._cand(3, 200)]
        picked = allocate(cands, cfg)
        assert [c.id for c in picked] == [2, 3]

    def test_budget_scales_qty(self):
        # budget = 10k * 0.85 = 8500; item costs 100*100 = 10000 → scale to 85
        cfg = Config(available_gold=10_000, n_slots=8, min_profit_per_slot=0)
        picked = allocate([self._cand(1, 5000)], cfg)
        assert picked[0].qty == 85

    def test_category_cap(self):
        cfg = Config(n_slots=8, min_profit_per_slot=0, max_per_category=2)
        cands = [self._cand(i, 1000 - i, category="seed") for i in range(4)]
        cands.append(self._cand(99, 1, category=None))
        picked = allocate(cands, cfg)
        assert sum(1 for c in picked if c.category == "seed") == 2

    def test_cash_reserve_kept(self):
        cfg = Config(available_gold=100_000, n_slots=8, min_profit_per_slot=0,
                     cash_reserve_frac=0.15)
        cands = [self._cand(i, 1000, buy=100, qty=300) for i in range(5)]
        picked = allocate(cands, cfg)
        assert sum(c.capital for c in picked) <= 85_000
