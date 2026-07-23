import pytest

from flip.config import Config
from flip.pipeline import Candidate, allocate, categorize, clean_series, prefilter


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


class TestAllocate:
    def _cand(self, i, e_profit, buy=100, qty=100, category=None):
        return Candidate(id=i, name=f"item{i}", limit=qty, buy_price=buy, qty=qty,
                         e_profit=e_profit, net_unit=10, category=category)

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
