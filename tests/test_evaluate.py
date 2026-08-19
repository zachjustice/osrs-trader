"""Phase 2 evaluation layer: flip.evaluate vs the pre-rewrite pipeline module.

Phase 4 deleted the pre-rewrite pipeline/model modules, so the parity
reference here is FROZEN LITERAL values captured by running the pre-rewrite
module's ACTUAL evaluate_item / sizing / advise_sell once (while it was still
importable) under the FROZEN effective config that produced the Phase 0
goldens -- see ``_MAIN_EVAL`` / ``_MAIN_ADVISE_SELL`` below. Components that
are computed identically (levels/quantiles on cleaned data, net_unit/tax,
size_qty) are asserted EXACT; tolerance is applied ONLY where the plan names
a divergence:
  - #1: fill probabilities score RAW buckets -> p_buy point matches, but its
        LCB / n_eff_buy differ slightly (raw vs cleaned start population).
  - #3: long-window (>12h) sell estimate uses to_1h().clean(), so the 1h OU
        half-life and the 1h round-trip differ slightly vs _clean_1h_side.
  - #6: advise_holding uses touch_within (structural parity, not numeric).

Also covers check-table completeness, allocation immutability, and the
sell-series policy on both sides of the 12h boundary + the refit trigger.
"""

from __future__ import annotations

import sqlite3
from collections import namedtuple
from dataclasses import FrozenInstanceError, replace
from pathlib import Path

import numpy as np
import pytest

from flip.config import Config
from flip import evaluate as ev
from flip.series import MarketSeries

SNAPSHOT = Path("data/snapshots/rewrite-baseline.db")
BUCKET_5M = 300
FIRE_RUNE = (554, "Fire rune", 25_000)      # dense commodity
MIND_SHIELD = (9731, "Mind shield", 70)     # thin, real data
BRONZE_DAGGER = (1221, "Bronze dagger(p)", 70)  # rejected, ~no data

Holding = namedtuple("Holding", ["id", "qty", "avg_cost"])

# Frozen literal reference values, captured by running the pre-rewrite
# pipeline module's ACTUAL evaluate_item(...) once per fixture under
# frozen_cfg() before Phase 4 deleted that module. `now` is each fixture's own
# rows[-1]["timestamp"] under the frozen snapshot -- reproduce by re-running
# the same call on data/snapshots/rewrite-baseline.db if these ever need
# regenerating (they must not drift; the snapshot is frozen).
_MainEval = namedtuple(
    "_MainEval",
    ["now", "rejected", "q", "buy_price", "sell_price", "net_unit", "qty",
     "p_fill_buy", "p_fill_sell", "n_eff_sell", "n_eff_buy",
     "p_fill_buy_lcb", "expected_hold_h", "slot_hours", "e_profit"],
)

_MAIN_EVAL = {
    554: _MainEval(
        now=1786238400.0, rejected=None, q=0.1, buy_price=5, sell_price=6,
        net_unit=1, qty=25000, p_fill_buy=1.0, p_fill_sell=0.368773219149566,
        n_eff_sell=15.305555555555555, n_eff_buy=4.979166666666667,
        p_fill_buy_lcb=0.832752613240418, expected_hold_h=10.0,
        slot_hours=31.316235090932512, e_profit=5351.848744529379,
    ),
    9731: _MainEval(
        now=1786238400.0, rejected=None, q=0.2, buy_price=33500,
        sell_price=40846, net_unit=6530, qty=6, p_fill_buy=1.0,
        p_fill_sell=1.0, n_eff_sell=7.977089302446559,
        n_eff_buy=4.791666666666667, p_fill_buy_lcb=0.827338129496403,
        expected_hold_h=2.0, slot_hours=7.787419157202084,
        e_profit=28804.237304992505,
    ),
    1221: _MainEval(
        now=1784652600.0, rejected="coverage", q=None, buy_price=None,
        sell_price=None, net_unit=None, qty=None, p_fill_buy=None,
        p_fill_sell=None, n_eff_sell=None, n_eff_buy=None,
        p_fill_buy_lcb=None, expected_hold_h=None, slot_hours=None,
        e_profit=None,
    ),
}

# main's advise_sell(Holding(554, 5000, 4.0), ...) under frozen_cfg(), same
# `now` as the FIRE_RUNE row above.
_MAIN_ADVISE_SELL_FIRE_RUNE = dict(no_data=False, underwater=False, id=554, qty=5000)


# --- frozen effective config (the config.yaml that produced the goldens) ----

def frozen_cfg(**over) -> Config:
    # The operator surface only (flip.config.OPERATOR_KEYS). All the former
    # strategy AND tax knobs are now module constants in flip.evaluate /
    # flip.estimators / flip.series / flip.tax -- nothing reads them off Config.
    base = dict(
        available_gold=8_500_000, n_slots=8, members=True,
        horizon_hours=4.0, sell_window_hours=36.0,
        min_profit_per_slot=5_000, shortlist_size=20,
    )
    base.update(over)
    return Config(**base)


class TestPrefilterNetMargin:
    """The prefilter margin floor is the operator key `cfg.min_net_margin`:
    after-tax take-home (edge_gp) as a fraction of the buy price, NOT the
    pre-tax gross spread the old MIN_EDGE constant compared against."""

    # low=1000, high=1030 -> gross spread 3% (under the old 4% gross floor), but
    # net margin edge_gp/low = (30 - 1030*0.02)/1000 = 9.4/1000 = 0.94%.
    # Clears every OTHER prefilter gate: vol=3000 >= MIN_HOURLY_VOLUME(5),
    # vol*edge_gp = 28_200 >= MIN_HOURLY_EDGE_GP(25_000), limit>0, members ok.
    _MAPPING = [{"id": 999, "name": "Thin margin", "limit": 1000, "members": True}]
    _ONE_HOUR = {"999": {"avgHighPrice": 1030, "avgLowPrice": 1000,
                         "highPriceVolume": 1500, "lowPriceVolume": 1500}}

    def _ids(self, cfg):
        return [c["id"] for c in ev.prefilter(self._MAPPING, self._ONE_HOUR, cfg)]

    def test_default_floor_cuts_thin_net_margin(self):
        # default min_net_margin = 0.01 (Change 5, 2026-08-15); 0.94% net
        # take-home is below it -> cut.
        assert 999 not in self._ids(frozen_cfg())

    def test_low_margin_profile_keeps_it(self):
        # operator lowers the floor to 0.5% -> the same item now passes.
        assert 999 in self._ids(frozen_cfg(min_net_margin=0.005))


class TestPrefilterVelocityMargin:
    """Change 5 (2026-08-15): the per-unit min_net_margin floor is a drift
    buffer, not a throughput tax -- MIN_HOURLY_EDGE_GP already floors gp/hr
    throughput, so a liquid item with a thin-but-real per-unit margin (like
    Helm of neitiznot: 1.6% margin, 324 sells/hr) should clear the default
    floor, while a genuinely too-thin margin still gets cut."""

    # low=50000, high=51837 -> edge_gp = 1837 - 51837*0.02 = 800.26, margin
    # 1.60% (mirrors the Helm of neitiznot retro numbers). vol=350/hr clears
    # MIN_HOURLY_EDGE_GP (edge_flow ~280k).
    _LIQUID_THIN = [{"id": 111, "name": "Liquid thin margin", "limit": 100,
                      "members": True}]
    _LIQUID_THIN_1H = {"111": {"avgHighPrice": 51837, "avgLowPrice": 50000,
                                "highPriceVolume": 200, "lowPriceVolume": 150}}

    # low=50000, high=51173 -> edge_gp = 1173 - 51173*0.02 = 149.5, margin
    # 0.30% -- too thin to survive normal price noise. vol=2000/hr still
    # clears MIN_HOURLY_EDGE_GP (edge_flow ~299k) on its own.
    _NOISE_THIN = [{"id": 112, "name": "Noise thin margin", "limit": 100,
                     "members": True}]
    _NOISE_THIN_1H = {"112": {"avgHighPrice": 51173, "avgLowPrice": 50000,
                               "highPriceVolume": 1200, "lowPriceVolume": 800}}

    def _ids(self, mapping, one_hour, cfg):
        return [c["id"] for c in ev.prefilter(mapping, one_hour, cfg)]

    def test_liquid_thin_margin_passes_default_floor(self):
        assert 111 in self._ids(self._LIQUID_THIN, self._LIQUID_THIN_1H, frozen_cfg())

    def test_liquid_thin_margin_would_have_failed_old_2pct_floor(self):
        assert 111 not in self._ids(self._LIQUID_THIN, self._LIQUID_THIN_1H,
                                     frozen_cfg(min_net_margin=0.02))

    def test_noise_thin_margin_still_cut_at_default_floor(self):
        assert 112 not in self._ids(self._NOISE_THIN, self._NOISE_THIN_1H, frozen_cfg())


class _FakeStore:
    """Duck-typed MarketStore for the multi-hour prefilter: returns a fixed
    `{item_id: [(high, low, vol), ...]}` from `hourly_metrics`, ignoring the
    window args (the prefilter only reads the returned rows)."""

    def __init__(self, hourly):
        self._hourly = hourly

    def hourly_metrics(self, start_ts, end_ts, item_ids=None):
        return self._hourly


class TestMultiHourPrefilter:
    """Change 1 (2026-08-15): with a market store, the prefilter judges an item's
    persistence over a window of recent hours instead of one live /1h snapshot."""

    # A passing hour: high=1100/low=1000/vol=1500 -> edge_gp=78, edge_flow=117k
    # (>= MIN_HOURLY_EDGE_GP 25k), margin 7.8% (>= 2%), vol 1500 (>= 5).
    _GOOD = (1100, 1000, 1500)
    # A failing hour: thin volume, no capturable edge-flow.
    _BAD = (1100, 1000, 1)
    _MAPPING = [{"id": 42, "name": "Persistent", "limit": 100, "members": True}]
    # A live /1h snapshot that WOULD pass the single-snapshot gate on its own.
    _GOOD_1H = {"42": {"avgHighPrice": 1100, "avgLowPrice": 1000,
                       "highPriceVolume": 1000, "lowPriceVolume": 500}}

    def _ids(self, cfg, store, one_hour=None):
        oh = self._GOOD_1H if one_hour is None else one_hour
        return [c["id"] for c in ev.prefilter(self._MAPPING, oh, cfg, store=store)]

    def test_persistent_item_kept(self):
        store = _FakeStore({42: [self._GOOD] * 100})
        assert 42 in self._ids(frozen_cfg(), store)

    def test_lucky_hour_item_cut_despite_good_snapshot(self):
        # Good in only 10 of 100 hours (< PREFILTER_PASS_FRACTION) -> cut, even
        # though its live /1h snapshot alone would sail through the old gate.
        store = _FakeStore({42: [self._GOOD] * 10 + [self._BAD] * 90})
        assert 42 not in self._ids(frozen_cfg(), store)
        # Prove the fallback gate WOULD have admitted it (regression on the miss).
        assert 42 in [c["id"] for c in ev.prefilter(
            self._MAPPING, self._GOOD_1H, frozen_cfg())]  # no store -> 1h path

    def test_exactly_pass_fraction_is_kept(self):
        # 50/100 good == PREFILTER_PASS_FRACTION (0.5); the gate is `>=`.
        store = _FakeStore({42: [self._GOOD] * 50 + [self._BAD] * 50})
        assert 42 in self._ids(frozen_cfg(), store)

    def test_thin_history_falls_back_to_live_1h(self):
        # Only 10 hours of data (< PREFILTER_MIN_HISTORY_HOURS 24) -> the store
        # rows are ignored and the live /1h gate decides. Here the store rows are
        # ALL bad but the 1h snapshot is good, so the fallback keeps it.
        store = _FakeStore({42: [self._BAD] * 10})
        assert 42 in self._ids(frozen_cfg(), store)

    def test_thin_history_with_no_snapshot_is_dropped_not_crashed(self):
        # Thin history AND absent from the live snapshot -> fallback finds no /1h
        # row and drops it (short history alone never keeps it, never crashes).
        store = _FakeStore({42: [self._BAD] * 10})
        assert self._ids(frozen_cfg(), store, one_hour={}) == []

    def test_no_store_preserves_single_snapshot_behavior(self):
        # store=None routes every item through the original gate unchanged.
        assert 42 in [c["id"] for c in ev.prefilter(
            self._MAPPING, self._GOOD_1H, frozen_cfg())]

    def test_median_extras_ignore_failing_hours(self):
        # Review follow-up: the emitted spread_1h/vol_1h/edge_flow used to be a
        # median over ALL rows (including failing, zero-edge hours), which drags
        # the ranking value toward 0 even though the item persistently passes.
        # 60 good hours (pass) + 40 bad hours (fail, edge_flow=0) -> 60/100 = 0.6
        # >= PREFILTER_PASS_FRACTION, so the item is kept, but the emitted
        # edge_flow/vol_1h must reflect ONLY the 60 good hours, not be dragged
        # down by the 40 zero-edge bad hours.
        store = _FakeStore({42: [self._GOOD] * 60 + [self._BAD] * 40})
        out = ev.prefilter(self._MAPPING, self._GOOD_1H, frozen_cfg(), store=store)
        assert len(out) == 1
        good_high, good_low, good_vol_raw = self._GOOD
        good_edge_gp = good_high - good_low - good_high * 0.02
        good_edge_flow = good_vol_raw * good_edge_gp
        assert out[0]["edge_flow"] == pytest.approx(good_edge_flow)
        assert out[0]["vol_1h"] == pytest.approx(good_vol_raw)

    def test_prefilter_path_marked_multi_on_persistence_pass(self):
        store = _FakeStore({42: [self._GOOD] * 100})
        out = ev.prefilter(self._MAPPING, self._GOOD_1H, frozen_cfg(), store=store)
        assert out[0]["prefilter_path"] == "multi"

    def test_prefilter_path_marked_1h_on_thin_history_fallback(self):
        # Thin history (< PREFILTER_MIN_HISTORY_HOURS) -> falls back to the live
        # 1h gate, which must mark prefilter_path as "1h", not "multi".
        store = _FakeStore({42: [self._BAD] * 10})
        out = ev.prefilter(self._MAPPING, self._GOOD_1H, frozen_cfg(), store=store)
        assert out[0]["prefilter_path"] == "1h"

    def test_prefilter_path_marked_1h_when_no_store(self):
        out = ev.prefilter(self._MAPPING, self._GOOD_1H, frozen_cfg())
        assert out[0]["prefilter_path"] == "1h"


class TestPrefilterDefaultBuyLimit:
    """Change 4 (2026-08-15): a missing `limit` in the mapping is "unknown", not
    "untradeable" -- the prefilter no longer hard-drops it, it assigns
    DEFAULT_BUY_LIMIT and lets the item through to the persistence/margin gates
    like any other. A present-but-invalid (negative) limit still drops."""

    # Clears every other gate: vol=1500 >= MIN_HOURLY_VOLUME, edge_flow ~117k >=
    # MIN_HOURLY_EDGE_GP, margin 7.8% >= min_net_margin. Mirrors _GOOD in
    # TestMultiHourPrefilter.
    _ONE_HOUR = {"77": {"avgHighPrice": 1100, "avgLowPrice": 1000,
                        "highPriceVolume": 1000, "lowPriceVolume": 500}}

    def test_missing_limit_key_is_kept_with_default(self):
        mapping = [{"id": 77, "name": "No limit field", "members": True}]
        out = ev.prefilter(mapping, self._ONE_HOUR, frozen_cfg())
        assert [c["id"] for c in out] == [77]
        assert out[0]["limit"] == ev.DEFAULT_BUY_LIMIT

    def test_null_limit_is_kept_with_default(self):
        mapping = [{"id": 77, "name": "Null limit", "limit": None, "members": True}]
        out = ev.prefilter(mapping, self._ONE_HOUR, frozen_cfg())
        assert [c["id"] for c in out] == [77]
        assert out[0]["limit"] == ev.DEFAULT_BUY_LIMIT

    def test_zero_limit_is_kept_with_default(self):
        mapping = [{"id": 77, "name": "Zero limit", "limit": 0, "members": True}]
        out = ev.prefilter(mapping, self._ONE_HOUR, frozen_cfg())
        assert [c["id"] for c in out] == [77]
        assert out[0]["limit"] == ev.DEFAULT_BUY_LIMIT

    def test_negative_limit_still_dropped(self):
        mapping = [{"id": 77, "name": "Negative limit", "limit": -5, "members": True}]
        assert ev.prefilter(mapping, self._ONE_HOUR, frozen_cfg()) == []

    def test_blacklisted_missing_limit_still_dropped(self):
        mapping = [{"id": 77, "name": "Blacklisted, no limit", "members": True}]
        cfg = frozen_cfg(blacklist_ids=[77])
        assert ev.prefilter(mapping, self._ONE_HOUR, cfg) == []

    def test_present_limit_still_passes_through_unchanged(self):
        mapping = [{"id": 77, "name": "Has limit", "limit": 250, "members": True}]
        out = ev.prefilter(mapping, self._ONE_HOUR, frozen_cfg())
        assert out[0]["limit"] == 250


def _load_rows(item_id: int) -> list[dict]:
    if not SNAPSHOT.exists():
        pytest.skip(f"frozen snapshot absent: {SNAPSHOT}")
    conn = sqlite3.connect(SNAPSHOT)
    try:
        cur = conn.execute(
            """SELECT ts, avg_high_price, avg_low_price,
                      high_price_volume, low_price_volume
               FROM five_minute WHERE item_id = ? ORDER BY ts ASC""",
            (item_id,),
        )
        return [
            {"timestamp": ts, "avgHighPrice": ah, "avgLowPrice": al,
             "highPriceVolume": hv, "lowPriceVolume": lv}
            for ts, ah, al, hv, lv in cur.fetchall()
        ]
    finally:
        conn.close()


def _new_eval(fixture, cfg, now=None):
    item_id, name, limit = fixture
    rows = _load_rows(item_id)
    now = now if now is not None else float(rows[-1]["timestamp"])
    s5m = MarketSeries.from_db(rows, rows[0]["timestamp"], rows[-1]["timestamp"], BUCKET_5M)
    meta = ev.ItemMeta(item_id, name, limit, True)
    return ev.evaluate(meta, s5m, s5m.to_1h(), None, cfg, now=now), rows, now, s5m


def _main_eval(fixture, cfg, now):
    """Frozen literal reference for main's evaluate_item on this fixture
    (captured pre-Phase-4-deletion; see _MAIN_EVAL above). `cfg`/`now` are
    accepted for call-site symmetry with the old live-call version but are
    not used to recompute anything -- the frozen values are the golden."""
    item_id, _name, _limit = fixture
    return _MAIN_EVAL[item_id]


# ---------------------------------------------------------------------------
# Quote-math parity (exact where identical; tolerance only per divergence)
# ---------------------------------------------------------------------------

class TestQuoteMathParity:
    @pytest.mark.parametrize("fixture", [FIRE_RUNE, MIND_SHIELD])
    def test_levels_net_qty_exact(self, fixture):
        cfg = frozen_cfg()
        new, _rows, now, _ = _new_eval(fixture, cfg)
        old = _main_eval(fixture, cfg, now)
        assert new.rejected is None and old.rejected is None
        b = new.best
        # EXACT: levels (cleaned quantiles) and tax/net. `qty` is NO LONGER a
        # parity value — Change 3 (2026-08-15) re-sizes on a conservative Q25
        # volume instead of main's mean flow, so it diverges by design (covered
        # by TestConservativeSizing). Levels/net are untouched by that change.
        assert b.q == old.q
        assert b.buy == old.buy_price
        assert b.sell == old.sell_price
        assert b.net_unit == old.net_unit

    @pytest.mark.parametrize("fixture", [FIRE_RUNE, MIND_SHIELD])
    def test_point_estimates_exact(self, fixture):
        cfg = frozen_cfg()
        new, _rows, now, _ = _new_eval(fixture, cfg)
        old = _main_eval(fixture, cfg, now)
        b = new.best
        # p_buy/p_sell POINT estimates match to ~1e-9 (Rule 3 divergence #1
        # touches the START POPULATION's n_eff, not the point fraction, which
        # main also computes on raw touches for these items).
        assert abs(b.p_buy.p - old.p_fill_buy) < 1e-9
        assert abs(b.rt.est.p - old.p_fill_sell) < 1e-9
        # sell-side n_eff also matches exactly (round-trip conditions on raw
        # bid touches in BOTH — the Phase 1 crux).
        assert abs(b.rt.est.n_eff - old.n_eff_sell) < 1e-9
        # hold + slot_hours identical (same series, same weights).
        if b.rt.hold_h is not None and old.expected_hold_h is not None:
            assert abs(b.rt.hold_h - old.expected_hold_h) < 1e-9
        assert abs(b.slot_hours - old.slot_hours) < 1e-6

    @pytest.mark.parametrize("fixture", [FIRE_RUNE, MIND_SHIELD])
    def test_buy_lcb_divergence_is_small(self, fixture):
        """Divergence #1: p_buy.lcb / n_eff_buy differ (raw vs cleaned start
        population). The gap is tiny — a fraction of one effective observation
        on the buy-side span/window cap."""
        cfg = frozen_cfg()
        new, _rows, now, _ = _new_eval(fixture, cfg)
        old = _main_eval(fixture, cfg, now)
        b = new.best
        assert abs(b.p_buy.n_eff - old.n_eff_buy) < 0.05
        assert abs(b.p_buy.lcb - old.p_fill_buy_lcb) < 0.01
        # PER-UNIT e_profit inherits only the tiny buy-lcb divergence. (Total
        # e_profit also moves with the Change-3 qty re-sizing, so normalize out
        # qty to isolate the lcb gap this test is about.)
        new_per_unit = b.e_profit / b.qty
        old_per_unit = old.e_profit / old.qty
        assert abs(new_per_unit - old_per_unit) / max(old_per_unit, 1) < 0.01

    def test_shortlist_ordering_matches_golden_items(self):
        """The best quote reproduces main's accept/reject and q selection for
        the golden items, modulo the listed divergences."""
        cfg = frozen_cfg()
        for fixture in (FIRE_RUNE, MIND_SHIELD, BRONZE_DAGGER):
            new, _rows, now, _ = _new_eval(fixture, cfg)
            old = _main_eval(fixture, cfg, now)
            assert (new.rejected is None) == (old.rejected is None), fixture
            if new.rejected is not None:
                assert new.rejected == old.rejected, fixture
            else:
                assert new.best.q == old.q, fixture


# ---------------------------------------------------------------------------
# Change 3 (2026-08-15): conservative-volume sizing. size_qty now sizes on a
# low quantile (Q25) of per-bucket capturable volume, not main's mean flow, so
# the qty is NO LONGER a parity value against main.
# ---------------------------------------------------------------------------

class TestConservativeSizing:
    @pytest.mark.parametrize("fixture", [FIRE_RUNE, MIND_SHIELD])
    def test_size_qty_matches_the_chosen_quote(self, fixture):
        cfg = frozen_cfg()
        new, rows, now, s5m = _new_eval(fixture, cfg)
        b = new.best
        # Recompute size_qty directly on the same cleaned/lookback series at the
        # chosen levels: it reproduces the Quote's qty AND full_flow (the Sizing
        # is the sole producer of both).
        cutoff = now - ev.LOOKBACK_HOURS * 3600
        clean = s5m.slice(int(cutoff), int(now)).clean()
        direct = ev.size_qty(clean, b.buy, b.sell, cfg.horizon_hours, now, cfg,
                             limit=fixture[2])
        assert direct.qty == b.qty >= 1
        assert direct.full_flow == b.full_flow > 0

    def test_conservative_flow_is_a_low_quantile_haircut(self):
        # Hand-checkable: right-skewed per-bucket volumes. The Q25 flow keys off
        # the LOW quantile (1), never the mean (26.5) — a conservative haircut.
        from flip.series import Side
        prices = np.array([100.0, 100.0, 100.0, 100.0])  # all at/under the buy
        vols = np.array([1.0, 2.0, 3.0, 100.0])          # heavy right tail
        w = np.ones(4)
        flow = ev._conservative_flow(prices, vols, w, level=100, side=Side.BID,
                                     w_grid=4.0, buckets_in_horizon=10.0)
        # Q25 of the volume = 1, freq = 4/4 = 1 -> 1 * 1 * 10.
        assert flow == pytest.approx(10.0)
        mean_flow = float((vols * w).sum()) / 4.0 * 10.0
        assert flow < mean_flow          # strictly below the mean-based flow

    def test_no_flow_at_level_sizes_to_zero(self):
        # Every bucket trades ABOVE the buy price -> nothing capturable -> 0.0,
        # which the liquidity gate then rejects (junk with no flow drops out).
        from flip.series import Side
        prices = np.array([200.0, 200.0, 200.0])
        vols = np.array([5.0, 5.0, 5.0])
        flow = ev._conservative_flow(prices, vols, np.ones(3), level=100,
                                     side=Side.BID, w_grid=3.0,
                                     buckets_in_horizon=10.0)
        assert flow == 0.0

    def test_sizing_and_replay_fill_rates_are_split(self):
        # Change 3 split the old single PARTICIPATION knob into two independent
        # constants; the sizing share must NOT be the replay fill rate.
        from flip import estimators as est
        assert est.QUEUE_SHARE != est.REPLAY_FILL_RATE
        # Volume flow half-life is matched to the buy window, distinct from the
        # 1h price-level half-life.
        assert ev.VOLUME_HALF_LIFE_H == frozen_cfg().horizon_hours
        assert ev.VOLUME_HALF_LIFE_H != ev.LEVEL_HALF_LIFE_H


# ---------------------------------------------------------------------------
# Explicit liquidity gate (full_flow >= MIN_FILLABLE_FLOW), named + un-buriable
# ---------------------------------------------------------------------------

class TestLiquidityGate:
    @pytest.mark.parametrize("fixture", [FIRE_RUNE, MIND_SHIELD])
    def test_default_floor_is_a_noop(self, fixture):
        # At the 1.0 default the `liquidity` check passes and changes no decision:
        # both fixtures still accept (rejected is None), matching pre-gate goldens.
        cfg = frozen_cfg()
        new, _rows, _now, _ = _new_eval(fixture, cfg)
        assert new.rejected is None
        liq = next(c for c in new.checks if c.name == "liquidity")
        assert liq.passed
        assert new.best.full_flow >= ev.MIN_FILLABLE_FLOW

    def test_gate_discriminates_on_flow_when_raised(self, monkeypatch):
        # Raising the floor rejects a low-flow item AT THE NAMED CHECK (not the
        # incidental min_qty), while a high-flow item still passes — proving the
        # gate is on full_flow, and locking the knob's behavior for a future /tune.
        monkeypatch.setattr(ev, "MIN_FILLABLE_FLOW", 100.0)
        cfg = frozen_cfg()
        fr, *_ = _new_eval(FIRE_RUNE, cfg)      # conservative flow ~412k -> passes
        ms, *_ = _new_eval(MIND_SHIELD, cfg)    # conservative flow ~4.5  -> rejects
        assert fr.rejected is None
        assert ms.best.full_flow < 100.0
        assert ms.rejected == "liquidity"


# ---------------------------------------------------------------------------
# Sell-series policy (both sides of the 12h boundary; refit on/off)
# ---------------------------------------------------------------------------

def _synthetic_series(now, n_bid_touch_5m):
    """Build a dense 5m series with a controllable number of buy-touchable bid
    buckets, so the 5m round-trip conditioning set can be pushed above/below
    RT_MIN_CONDITIONING deterministically. Bid = 100 (touchable at buy>=100),
    ask = 110 (sellable at sell<=110), spaced so each bid touch is censor-safe.
    """
    bucket_s = 300
    start = int(now) - 4000 * bucket_s
    n = 4000
    bid = np.full(n, np.nan)
    ask = np.full(n, np.nan)
    bid_vol = np.zeros(n)
    ask_vol = np.zeros(n)
    # Put bid touches early (censor-safe), ask fills right after each.
    for k in range(n_bid_touch_5m):
        i = 10 + k * 3
        bid[i] = 100.0
        bid_vol[i] = 50.0
        ask[i + 1] = 110.0
        ask_vol[i + 1] = 50.0
    # A trailing ask to define the observed ask span end far in the future.
    ask[n - 1] = 110.0
    ask_vol[n - 1] = 50.0
    return MarketSeries(start, bucket_s, bid, ask, bid_vol, ask_vol)


class TestSellSeriesPolicy:
    def test_long_window_uses_1h(self):
        """sell_window_h > 12 -> round_trip runs on the cleaned 1h series."""
        cfg = frozen_cfg(sell_window_hours=36.0)
        new, _rows, now, _ = _new_eval(FIRE_RUNE, cfg)
        # 1h conditioning is in the hundreds (1h buckets), not thousands (5m).
        assert new.best.rt.n_conditioning < 1000

    def test_short_window_uses_5m(self):
        """sell_window_h <= 12 and not starved -> 5m series (thousands of 5m
        conditioning buckets available on a dense item)."""
        cfg = frozen_cfg(sell_window_hours=6.0)
        # Score a fixed low buy level so the conditioning set is the full dense
        # bid population, confirming the 5m path (not 1h).
        rows = _load_rows(FIRE_RUNE[0])
        now = float(rows[-1]["timestamp"])
        s5m = MarketSeries.from_db(rows, rows[0]["timestamp"], rows[-1]["timestamp"], BUCKET_5M)
        from flip.estimators import round_trip
        rt5 = round_trip(s5m, 5, 6, buy_window_h=4.0, sell_window_h=6.0, now=now)
        assert rt5.n_conditioning > 1000  # a 5m result, thousands of buckets

    def test_refit_not_triggered_above_threshold(self):
        """5m conditioning >= RT_MIN_CONDITIONING -> keep the 5m estimate."""
        from flip.estimators import round_trip
        now = 1_800_000_000.0
        s = _synthetic_series(now, n_bid_touch_5m=20)  # >> 8 conditioning
        rt5 = round_trip(s, 100, 110, buy_window_h=4.0, sell_window_h=6.0, now=now)
        assert rt5.n_conditioning >= ev.RT_MIN_CONDITIONING
        # evaluate would keep this 5m result (no refit path).
        assert rt5.n_conditioning == 20

    def test_refit_triggered_below_threshold(self):
        """5m conditioning < RT_MIN_CONDITIONING -> refit on cleaned 1h.

        With only a few 5m bid touches the 5m round-trip is starved; the 1h
        rollup coalesces them into fewer, denser buckets. We assert the refit
        CHANGES the conditioning count (the policy fired), which is what
        _quote_at keys off."""
        from flip.estimators import round_trip
        now = 1_800_000_000.0
        s = _synthetic_series(now, n_bid_touch_5m=5)  # < 8 conditioning on 5m
        rt5 = round_trip(s, 100, 110, buy_window_h=4.0, sell_window_h=6.0, now=now)
        assert rt5.n_conditioning < ev.RT_MIN_CONDITIONING
        s1h_clean = s.to_1h().clean()
        rt1 = round_trip(s1h_clean, 100, 110, buy_window_h=4.0, sell_window_h=6.0, now=now)
        # The refit produced a different (coalesced) conditioning set.
        assert rt1.n_conditioning != rt5.n_conditioning


# ---------------------------------------------------------------------------
# Check-table completeness (a failing item still has all its checks)
# ---------------------------------------------------------------------------

class TestCheckTableCompleteness:
    def test_early_failure_still_has_all_checks(self):
        """Bronze dagger fails 'coverage' early, but the full audit is still
        populated up to has_data (computation never interleaves with checks)."""
        cfg = frozen_cfg()
        new, _rows, _now, _ = _new_eval(BRONZE_DAGGER, cfg)
        names = [c.name for c in new.checks]
        # The data-quality + mean-reversion checks are ALL present even though
        # coverage already failed.
        assert "coverage" in names
        assert "volume_concentration" in names
        assert "mean_reversion" in names
        assert new.rejected == "coverage"
        # Every check carries a non-empty detail string (a real audit line).
        assert all(isinstance(c.detail, str) and c.detail for c in new.checks)

    def test_facts_computed_even_when_rejected(self):
        """coverage_bid/ask and half_life are computed regardless of rejection."""
        cfg = frozen_cfg()
        new, _rows, _now, _ = _new_eval(BRONZE_DAGGER, cfg)
        assert new.coverage_bid >= 0.0 and new.coverage_ask >= 0.0
        # ou_source is always one of the two fit sources.
        assert new.ou_source in ("5m", "1h")

    def test_passing_item_full_audit(self):
        cfg = frozen_cfg()
        new, _rows, _now, _ = _new_eval(FIRE_RUNE, cfg)
        names = [c.name for c in new.checks]
        for expected in ("coverage", "volume_concentration", "mean_reversion",
                         "half_life", "positive_net", "min_qty", "min_profit",
                         "drift_guard"):
            assert expected in names, expected
        assert new.rejected is None


# ---------------------------------------------------------------------------
# Buy-limit-aware cycle profit gate (Change 2, 2026-08-15)
# ---------------------------------------------------------------------------

class TestCycleProfitGate:
    """`min_profit_per_slot` floors `Quote.cycle_profit(limit)` — the profit
    for one full buy-limit cycle (min(buy_limit, conservative_volume) x
    net_unit x P(buy).lcb x P(sell|buy).lcb) — not `e_profit`, which scales
    with the queue-share-capped `qty` (one thin shard of a cycle)."""

    def test_cycle_profit_formula(self):
        # Direct unit test of the formula, independent of the estimator stack.
        p_buy = ev.Estimate(p=1.0, n_eff=10.0)
        rt = ev.RoundTrip(est=ev.Estimate(p=1.0, n_eff=5.0), hold_h=1.0,
                          n_conditioning=10)
        q = ev.Quote(q=0.1, buy=100, sell=200, net_unit=50.0, qty=3,
                    p_buy=p_buy, rt=rt, slot_hours=4.0, full_flow=40.0)
        # limit binds (< full_flow): 20 * 50 * p_buy.lcb * rt.est.lcb
        assert q.cycle_profit(20) == pytest.approx(
            20 * 50.0 * p_buy.lcb * rt.est.lcb)
        # flow binds (< limit): 40 * 50 * p_buy.lcb * rt.est.lcb
        assert q.cycle_profit(1000) == pytest.approx(
            40.0 * 50.0 * p_buy.lcb * rt.est.lcb)

    def test_min_profit_gate_uses_cycle_profit_not_per_qty_shard(self):
        # Mind shield: qty is queue-share-capped to 4 (a thin shard of the 70
        # buy limit), so e_profit ~19.2k understates what a full cycle nets
        # (~21.5k, using the full conservative flow ~4.48 instead of the
        # rounded qty). A floor between the two only clears under the cycle
        # gate -- proving the check reads cycle_profit, not e_profit.
        cfg = frozen_cfg(min_profit_per_slot=20_000)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        b = new.best
        assert b.e_profit < 20_000 < b.cycle_profit(MIND_SHIELD[2])
        mp = next(c for c in new.checks if c.name == "min_profit")
        assert mp.passed
        assert new.rejected is None

    def test_min_profit_gate_still_rejects_below_cycle_floor(self):
        # A floor above BOTH e_profit and cycle_profit still rejects.
        cfg = frozen_cfg(min_profit_per_slot=1_000_000)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        mp = next(c for c in new.checks if c.name == "min_profit")
        assert not mp.passed
        assert new.rejected == "min_profit"

    def test_allocate_recheck_uses_cycle_profit_not_gold_scaled_qty(self):
        # A tight gold budget scales Mind shield's qty down to 1 (buy=33,500),
        # which alone would fail a floor between the scaled e_profit (~4.8k)
        # and the (qty-independent) cycle_profit (~21.5k). The allocate
        # re-check must use cycle_profit, so the row still survives.
        cfg = frozen_cfg(available_gold=40_000, min_profit_per_slot=10_000)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        assert new.best.buy * new.best.qty > cfg.available_gold  # scale-down triggers
        picked = ev.allocate([new], cfg)
        assert len(picked) == 1
        _e, out = picked[0]
        assert out.qty * out.buy <= cfg.available_gold
        assert out.e_profit < 10_000  # the scaled shard alone would fail the old check
        assert out.cycle_profit(MIND_SHIELD[2]) >= 10_000

    def test_allocate_recheck_still_drops_when_cycle_profit_too_low(self):
        cfg = frozen_cfg(available_gold=40_000, min_profit_per_slot=1_000_000)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        picked = ev.allocate([new], cfg)
        assert picked == []


class TestCapQuoteToBudget:
    """`cap_quote_to_budget` is the gold-cap-then-recheck rule shared by
    `allocate`, `allocate_live`, and `/api/quote/{item_id}` -- unit-tested
    directly here, independent of any caller."""

    def test_fits_within_budget_returns_same_object(self):
        cfg = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        out = ev.cap_quote_to_budget(new, new.best, 1_000_000_000, cfg)
        assert out is new.best  # unchanged: same object, not just equal

    def test_scales_down_and_survives_recheck(self):
        cfg = frozen_cfg(available_gold=40_000, min_profit_per_slot=10_000)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        assert new.best.buy * new.best.qty > 40_000  # scale-down triggers
        out = ev.cap_quote_to_budget(new, new.best, 40_000, cfg)
        assert out is not None and out is not new.best
        assert out.qty * out.buy <= 40_000
        assert out.cycle_profit(MIND_SHIELD[2]) >= 10_000

    def test_scales_down_and_fails_recheck_returns_none(self):
        cfg = frozen_cfg(available_gold=40_000, min_profit_per_slot=1_000_000)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        out = ev.cap_quote_to_budget(new, new.best, 40_000, cfg)
        assert out is None

    def test_budget_too_small_for_one_unit_returns_none(self):
        cfg = frozen_cfg(min_profit_per_slot=0)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        out = ev.cap_quote_to_budget(new, new.best, budget=1, cfg=cfg)
        assert out is None

    def test_zero_buy_price_guarded(self):
        # buy=0 with a negative budget would divide by zero without the
        # `if quote.buy > 0 else 0` guard.
        cfg = frozen_cfg(min_profit_per_slot=0)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        zero_buy = replace(new.best, buy=0, qty=5)
        out = ev.cap_quote_to_budget(new, zero_buy, budget=-1, cfg=cfg)
        assert out is None

    def test_limit_override_caps_qty_when_smaller_than_quote_qty(self):
        # A REMAINING buy-limit (units already bought recently subtracted
        # off) smaller than the quote's own qty must cap it, independent of
        # gold.
        cfg = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        assert new.best.qty > 2  # sanity: qty exceeds the test's tiny limit
        out = ev.cap_quote_to_budget(new, new.best, 1_000_000_000, cfg, limit=2)
        assert out is not None and out is not new.best
        assert out.qty == 2

    def test_limit_override_zero_returns_none(self):
        cfg = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        out = ev.cap_quote_to_budget(new, new.best, 1_000_000_000, cfg, limit=0)
        assert out is None

    def test_limit_override_triggers_recheck_even_without_gold_scaling(self):
        # A limit small enough to cap qty, but not small enough to make the
        # gold check bind, must still re-check cycle_profit -- the recheck is
        # not gold-scaling-only.
        cfg0 = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg0)
        capped_cycle_profit = new.best.cycle_profit(2)
        cfg = frozen_cfg(available_gold=1_000_000_000,
                          min_profit_per_slot=capped_cycle_profit + 1)
        out = ev.cap_quote_to_budget(new, new.best, 1_000_000_000, cfg, limit=2)
        assert out is None  # capped cycle_profit(2) falls just short of the floor

    def test_limit_defaults_to_item_limit_when_omitted(self):
        # Omitting `limit` must behave exactly like passing `ev.item.limit`
        # (existing `allocate`/`allocate_live` callers rely on this default).
        cfg = frozen_cfg(available_gold=40_000, min_profit_per_slot=10_000)
        new, _rows, _now, _ = _new_eval(MIND_SHIELD, cfg)
        default_out = ev.cap_quote_to_budget(new, new.best, 40_000, cfg)
        explicit_out = ev.cap_quote_to_budget(new, new.best, 40_000, cfg, limit=MIND_SHIELD[2])
        assert default_out == explicit_out


# ---------------------------------------------------------------------------
# Allocation immutability
# ---------------------------------------------------------------------------

class TestAllocateImmutability:
    def test_returns_copies_never_mutates(self):
        cfg = frozen_cfg(available_gold=100_000, n_slots=8, min_profit_per_slot=0)
        evals = []
        for fixture in (FIRE_RUNE, MIND_SHIELD):
            e, _rows, _now, _ = _new_eval(fixture, cfg)
            evals.append(e)
        # snapshot the input best-quotes (frozen dataclasses; capture qty/score)
        before = [(id(e.best), e.best.qty, e.best.score) for e in evals]
        picked = ev.allocate(evals, cfg)
        after = [(id(e.best), e.best.qty, e.best.score) for e in evals]
        # inputs unmutated: same object ids AND same values.
        assert before == after
        # Any pick that was scaled down is a NEW object, never an input best.
        input_bests = {id(e.best) for e in evals}
        input_qty_by_q = {e.best.q: e.best.qty for e in evals}
        # allocate() returns (Evaluation, Quote) pairs.
        assert all(isinstance(e, ev.Evaluation) for e, _q in picked)
        for _e, q in picked:
            if q.qty != input_qty_by_q.get(q.q):
                assert id(q) not in input_bests

    def test_quote_is_frozen(self):
        cfg = frozen_cfg()
        new, _rows, _now, _ = _new_eval(FIRE_RUNE, cfg)
        with pytest.raises(FrozenInstanceError):
            new.best.qty = 1  # type: ignore[misc]

    def test_budget_scales_qty_via_replace(self):
        # A tiny budget forces a scale-down; the returned quote is a copy with a
        # smaller qty, the input untouched.
        cfg = frozen_cfg(available_gold=10_000, n_slots=8, min_profit_per_slot=0)
        e, _rows, _now, _ = _new_eval(FIRE_RUNE, cfg)
        original_qty = e.best.qty
        picked = ev.allocate([e], cfg)
        assert e.best.qty == original_qty  # input unchanged
        if picked:
            _e, quote = picked[0]
            assert quote.buy * quote.qty <= cfg.available_gold


class TestAllocateBrowseMode:
    """Browse leaderboard: rank by gp/slot-hr, size each row vs full gold,
    no n_slots cap and no cross-item budget deduction (CHANGELOG 2026-08-13)."""

    def test_no_n_slots_cap_and_ranked_by_score(self):
        cfg = frozen_cfg(n_slots=2, shortlist_size=20, min_profit_per_slot=0)
        e, _r, _n, _ = _new_eval(FIRE_RUNE, cfg)
        picked = ev.allocate([e] * 5, cfg)  # 5 accepted, n_slots=2
        assert len(picked) == 5  # n_slots no longer caps the leaderboard
        scores = [q.score for _e, q in picked]
        assert scores == sorted(scores, reverse=True)

    def test_no_cross_item_budget_deduction(self):
        # Two items whose COMBINED cost exceeds gold but each fits alone: both
        # appear at full buy-limit qty. The old greedy allocator would have
        # deducted the first pick's cost and scaled or dropped the second.
        e_fr, _r, _n, _ = _new_eval(FIRE_RUNE, frozen_cfg(min_profit_per_slot=0))
        e_ms, _r2, _n2, _ = _new_eval(MIND_SHIELD, frozen_cfg(min_profit_per_slot=0))
        cost_fr = e_fr.best.buy * e_fr.best.qty
        cost_ms = e_ms.best.buy * e_ms.best.qty
        # fits either alone, not both together:
        gold = max(cost_fr, cost_ms) + min(cost_fr, cost_ms) // 2
        cfg = frozen_cfg(available_gold=gold, min_profit_per_slot=0)
        picked = {e.item.id: q for e, q in ev.allocate([e_fr, e_ms], cfg)}
        assert picked[FIRE_RUNE[0]].qty == e_fr.best.qty   # full, not scaled
        assert picked[MIND_SHIELD[0]].qty == e_ms.best.qty  # full, not scaled

    def test_recent_buys_caps_qty_when_passed(self):
        # allocate() itself supports recent_buys (used internally by
        # allocate_live's ranking pass, §2.6.1) -- passing it directly here
        # proves the cap composes correctly even though the plain browse
        # leaderboard never passes it (recent_buys=None, full item limit).
        cfg = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0)
        e, _r, _n, _ = _new_eval(MIND_SHIELD, cfg)
        assert e.best.qty > 2
        picked = ev.allocate([e], cfg, recent_buys={MIND_SHIELD[0]: MIND_SHIELD[2] - 2})
        assert len(picked) == 1
        assert picked[0][1].qty == 2

    def test_recent_buys_none_default_uses_full_item_limit(self):
        cfg = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0)
        e, _r, _n, _ = _new_eval(MIND_SHIELD, cfg)
        picked = ev.allocate([e], cfg)
        assert picked[0][1].qty == e.best.qty  # unaffected: full item limit used


class TestAllocateLive:
    """Session mode (`run --live`): unlike the browse leaderboard, picks ARE
    deducted from a running gold/slot balance as the ranking is walked, and
    `remaining_slots` DOES cap the result — a real joint shopping list."""

    def test_cross_item_budget_deduction(self):
        # Same setup as test_no_cross_item_budget_deduction: fits either
        # alone, not both together. allocate_live must drop/shrink the
        # second pick instead of sizing it against the full budget again.
        e_fr, _r, _n, _ = _new_eval(FIRE_RUNE, frozen_cfg(min_profit_per_slot=0))
        e_ms, _r2, _n2, _ = _new_eval(MIND_SHIELD, frozen_cfg(min_profit_per_slot=0))
        cost_fr = e_fr.best.buy * e_fr.best.qty
        cost_ms = e_ms.best.buy * e_ms.best.qty
        gold = max(cost_fr, cost_ms) + min(cost_fr, cost_ms) // 2
        cfg = frozen_cfg(available_gold=gold, min_profit_per_slot=0)
        picked = ev.allocate_live([e_fr, e_ms], cfg, remaining_gold=gold, remaining_slots=8)
        total_cost = sum(q.buy * q.qty for _e, q in picked)
        assert total_cost <= gold
        # The two rows could not both run at full qty -- at least one shrank
        # or was dropped versus the browse-mode (independent) sizing.
        browse = {e.item.id: q for e, q in ev.allocate([e_fr, e_ms], cfg)}
        live = {e.item.id: q for e, q in picked}
        assert any(live[i].qty < browse[i].qty for i in live if i in browse) or len(live) < 2

    def test_remaining_slots_caps_result(self):
        cfg = frozen_cfg(n_slots=8, shortlist_size=20, min_profit_per_slot=0)
        e, _r, _n, _ = _new_eval(FIRE_RUNE, cfg)
        picked = ev.allocate_live([e] * 5, cfg, remaining_gold=cfg.available_gold, remaining_slots=2)
        assert len(picked) == 2  # unlike allocate(), remaining_slots DOES cap here

    def test_zero_remaining_gold_or_slots_returns_empty(self):
        cfg = frozen_cfg(min_profit_per_slot=0)
        e, _r, _n, _ = _new_eval(FIRE_RUNE, cfg)
        assert ev.allocate_live([e], cfg, remaining_gold=0, remaining_slots=8) == []
        assert ev.allocate_live([e], cfg, remaining_gold=cfg.available_gold, remaining_slots=0) == []

    def test_does_not_mutate_cfg(self):
        cfg = frozen_cfg(available_gold=5_000_000, min_profit_per_slot=0)
        e, _r, _n, _ = _new_eval(FIRE_RUNE, cfg)
        ev.allocate_live([e], cfg, remaining_gold=1_000, remaining_slots=8)
        assert cfg.available_gold == 5_000_000

    def test_recent_buys_caps_remaining_limit(self):
        cfg = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0, n_slots=8)
        e, _r, _n, _ = _new_eval(MIND_SHIELD, cfg)
        assert e.best.qty > 2
        recent_buys = {MIND_SHIELD[0]: MIND_SHIELD[2] - 2}
        picked = ev.allocate_live([e], cfg, remaining_gold=cfg.available_gold,
                                   remaining_slots=8, recent_buys=recent_buys)
        assert len(picked) == 1
        assert picked[0][1].qty == 2

    def test_recent_buys_can_exhaust_item_entirely(self):
        cfg = frozen_cfg(available_gold=1_000_000_000, min_profit_per_slot=0, n_slots=8)
        e, _r, _n, _ = _new_eval(MIND_SHIELD, cfg)
        recent_buys = {MIND_SHIELD[0]: MIND_SHIELD[2]}  # limit already fully used
        picked = ev.allocate_live([e], cfg, remaining_gold=cfg.available_gold,
                                   remaining_slots=8, recent_buys=recent_buys)
        assert picked == []


# ---------------------------------------------------------------------------
# advise_holding vs main's advise_sell (structural parity; #6 for the prob)
# ---------------------------------------------------------------------------

class TestAdviseHolding:
    def test_structural_parity_with_advise_sell(self):
        # Frozen reference: main's advise_sell(Holding(554, 5000, 4.0), ...)
        # under frozen_cfg() (see _MAIN_ADVISE_SELL_FIRE_RUNE above).
        old = _MAIN_ADVISE_SELL_FIRE_RUNE
        cfg = frozen_cfg()
        item_id, name, limit = FIRE_RUNE
        rows = _load_rows(item_id)
        now = float(rows[-1]["timestamp"])
        s5m = MarketSeries.from_db(rows, rows[0]["timestamp"], rows[-1]["timestamp"], BUCKET_5M)
        meta = ev.ItemMeta(item_id, name, limit, True)
        holding = Holding(item_id, 5_000, 4.0)
        new = ev.advise_holding(meta, s5m, s5m.to_1h(), holding, cfg, now=now)
        # net_unit (same cleaned levels + tax) and flags match EXACTLY.
        # p_fill_sell is divergence #6 (touch_within vs fill_probability), not
        # a numeric-parity target; just assert it's a valid probability.
        assert new.no_data == old["no_data"]
        assert new.underwater == old["underwater"]
        assert 0.0 <= new.p_fill_sell <= 1.0
        assert new.id == old["id"] and new.qty == old["qty"]

    def test_no_data_holding(self):
        cfg = frozen_cfg()
        item_id, name, limit = BRONZE_DAGGER
        rows = _load_rows(item_id)
        now = float(rows[-1]["timestamp"])
        s5m = MarketSeries.from_db(rows, rows[0]["timestamp"], rows[-1]["timestamp"], BUCKET_5M)
        meta = ev.ItemMeta(item_id, name, limit, True)
        holding = Holding(item_id, 1, 4.0)
        adv = ev.advise_holding(meta, s5m, s5m.to_1h(), holding, cfg, now=now)
        assert adv.no_data is True  # no cleaned ask buckets


class TestLatestMissing:
    """`latest=None` (no snapshot) skips staleness; `Latest.missing()` (item
    absent from a live snapshot) makes staleness FAIL. They must stay distinct."""

    def test_missing_is_all_none_and_distinct_from_none(self):
        m = ev.Latest.missing()
        assert (m.high, m.low, m.high_ts, m.low_ts) == (None, None, None, None)
        assert m is not None
        assert m == ev.Latest(None, None, None, None)

    def test_none_skips_staleness_but_missing_fails_it(self):
        cfg = frozen_cfg()
        item_id, name, limit = FIRE_RUNE
        rows = _load_rows(item_id)
        now = float(rows[-1]["timestamp"])
        s5m = MarketSeries.from_db(rows, rows[0]["timestamp"], rows[-1]["timestamp"], BUCKET_5M)
        meta = ev.ItemMeta(item_id, name, limit, True)
        # No snapshot at all -> staleness check is not even added.
        e_none = ev.evaluate(meta, s5m, s5m.to_1h(), None, cfg, now=now)
        assert "staleness" not in {c.name for c in e_none.checks}
        # Item absent from the live snapshot -> staleness present and failed.
        e_missing = ev.evaluate(meta, s5m, s5m.to_1h(), ev.Latest.missing(), cfg, now=now)
        stale = next((c for c in e_missing.checks if c.name == "staleness"), None)
        assert stale is not None and stale.passed is False
