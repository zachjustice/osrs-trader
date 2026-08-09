"""Tests for flip/matching.py -- FIFO lot matching + GE tax.

Fixtures are drawn from the real Verac's armour set / Rune dart histories
(partial fills, cancels-with-fills, interleaved buys and sells).
"""

from __future__ import annotations

import math

from datetime import datetime

import pytest

from flip.tradelog.matching import (
    MatchedLot,
    TaxRules,
    Unmatched,
    build_timeseries,
    filter_lots,
    match_offers,
    rank_items,
    sell_tax_per_unit,
    summarize,
)


def _local_ms(y, mo, d, h=12, mi=0, s=0):
    """Epoch ms for a LOCAL calendar datetime (mirrors matching.py's own
    local-time bucketing, so tests aren't tied to the runner's timezone)."""
    return int(datetime(y, mo, d, h, mi, s).timestamp() * 1000)


from conftest import offer_row as _o


# --------------------------------------------------------------------------
# GE tax
# --------------------------------------------------------------------------

class TestSellTax:
    def test_basic_2pct_floored(self):
        # 808500 * 0.02 = 16170.0 -> 16170
        assert sell_tax_per_unit(808500) == 16170

    def test_floor_rounds_down(self):
        # 825454 * 0.02 = 16509.08 -> 16509
        assert sell_tax_per_unit(825454) == 16509

    def test_price_49_no_tax(self):
        assert sell_tax_per_unit(49) == 0

    def test_price_50_taxed(self):
        # floor(50*0.02)=floor(1.0)=1
        assert sell_tax_per_unit(50) == 1

    def test_price_below_50_boundary(self):
        # floor(49*0.02)=floor(0.98)=0 anyway, but rule zeroes < 50 explicitly
        assert sell_tax_per_unit(1) == 0
        assert sell_tax_per_unit(6) == 0  # Fire rune price

    def test_5m_cap(self):
        # a 300M item: 2% = 6M, capped at 5M
        assert sell_tax_per_unit(300_000_000) == 5_000_000

    def test_just_under_cap(self):
        # 249,999,999 * 0.02 = 4,999,999.98 -> 4,999,999 (< cap)
        assert sell_tax_per_unit(249_999_999) == 4_999_999

    def test_exempt_item_untaxed_even_above_50(self):
        # Exemptions are id-keyed: 13190=bond, 558=Mind rune.
        assert sell_tax_per_unit(1000, 13190) == 0
        assert sell_tax_per_unit(1000, 558) == 0

    def test_non_exempt_dart_taxed(self):
        # Rune dart (id 811) is NOT exempt (only bronze/iron/steel darts are).
        assert sell_tax_per_unit(206, 811) == 4  # floor(4.12)

    def test_default_item_id_never_exempt(self):
        # Bare call with no id must not accidentally match an exempt id.
        assert sell_tax_per_unit(1000) == 20

    def test_config_driven_exemption(self):
        # A custom TaxRules can exempt an arbitrary id.
        rules = TaxRules(exempt_ids=frozenset({999}))
        assert rules.per_unit(1000, 999) == 0
        assert rules.per_unit(1000, 998) == 20

    def test_mithril_ore_tax_anchor(self):
        # Empirical anchor: Mithril sell @160 -> floor(160*0.02)=3/unit.
        assert sell_tax_per_unit(160) == 3


# --------------------------------------------------------------------------
# Basic matching
# --------------------------------------------------------------------------

class TestBasicMatching:
    def test_single_buy_single_sell(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000),
            _o("s1", False, 150, 10, "SOLD", 2000),
        ]
        r = match_offers(offers)
        assert len(r.lots) == 1
        lot = r.lots[0]
        assert lot.qty == 10
        assert lot.buy_price == 100
        assert lot.sell_price == 150
        assert lot.buy_cost == 1000
        # tax on 150: floor(3.0)=3 per unit * 10 = 30
        assert lot.tax == 30
        assert lot.profit == 150 * 10 - 30 - 1000
        assert not r.unmatched_buys
        assert not r.unmatched_sells

    def test_sell_before_any_buy_is_unmatched(self):
        offers = [
            _o("s1", False, 150, 5, "SOLD", 1000),
            _o("b1", True, 100, 5, "BOUGHT", 2000),
        ]
        r = match_offers(offers)
        assert r.lots == []
        assert len(r.unmatched_sells) == 1
        assert r.unmatched_sells[0].qty == 5
        assert len(r.unmatched_buys) == 1
        assert r.unmatched_buys[0].qty == 5

    def test_sell_only_item_yields_no_lots(self):
        offers = [_o("s1", False, 150, 5, "SOLD", 1000)]
        r = match_offers(offers)
        assert r.lots == []
        assert len(r.unmatched_sells) == 1

    def test_buy_only_item_yields_no_lots(self):
        offers = [_o("b1", True, 100, 5, "BOUGHT", 1000)]
        r = match_offers(offers)
        assert r.lots == []
        assert len(r.unmatched_buys) == 1
        assert r.unmatched_buys[0].qty == 5


# --------------------------------------------------------------------------
# Participation rules
# --------------------------------------------------------------------------

class TestParticipation:
    def test_in_flight_excluded(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000),
            _o("s_flight", False, 150, 5, "SELLING", 2000),
            _o("b_flight", True, 100, 5, "BUYING", 500),
        ]
        r = match_offers(offers)
        # only the completed buy is present, unmatched
        assert r.lots == []
        assert len(r.unmatched_buys) == 1
        assert r.unmatched_buys[0].qty == 10

    def test_zero_fill_cancel_excluded(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000),
            _o("s_zero", False, 150, 0, "CANCELLED_SELL", 2000),
            _o("s1", False, 150, 10, "SOLD", 3000),
        ]
        r = match_offers(offers)
        assert len(r.lots) == 1
        assert r.lots[0].qty == 10

    def test_cancelled_with_fill_participates(self):
        # CANCELLED_BUY filled 6 before cancel -> real 6-qty buy
        offers = [
            _o("b1", True, 100, 6, "CANCELLED_BUY", 1000, qty_total=10),
            _o("s1", False, 150, 6, "SOLD", 2000),
        ]
        r = match_offers(offers)
        assert len(r.lots) == 1
        assert r.lots[0].qty == 6
        assert r.lots[0].buy_price == 100

    def test_cancelled_sell_with_fill_participates(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000),
            _o("s1", False, 150, 4, "CANCELLED_SELL", 2000, qty_total=10),
        ]
        r = match_offers(offers)
        assert len(r.lots) == 1
        assert r.lots[0].qty == 4
        assert r.unmatched_buys[0].qty == 6  # 6 unsold


# --------------------------------------------------------------------------
# Partial fills / quantity splits across price boundaries
# --------------------------------------------------------------------------

class TestQuantitySplits:
    def test_acceptance_criteria_split(self):
        # From the plan's acceptance criteria (Verac's shape):
        # buys: 6 @ 785,150 then 3 @ 787,500
        # sells: 3 @ 825,454 then 7 @ 808,500
        offers = [
            _o("b1", True, 785150, 6, "BOUGHT", 1000, item_name="Verac's armour set"),
            _o("b2", True, 787500, 3, "BOUGHT", 1100, item_name="Verac's armour set"),
            _o("s1", False, 825454, 3, "SOLD", 2000, item_name="Verac's armour set"),
            _o("s2", False, 808500, 7, "SOLD", 3000, item_name="Verac's armour set"),
        ]
        r = match_offers(offers)
        # total buy qty = 9, total sell qty = 10; 9 matched, 1 sell unmatched
        matched_buy_qty = sum(l.qty for l in r.lots)
        assert matched_buy_qty == 9
        # s1 (3) fully from b1; s2 (7) = 3 remaining from b1 + 3 from b2, then
        # 1 left unmatched (only 9 bought)
        # Lots:
        #   b1->s1 qty3 @ buy785150 sell825454
        #   b1->s2 qty3 @ buy785150 sell808500  (b1 had 6, 3 used by s1)
        #   b2->s2 qty3 @ buy787500 sell808500
        lots = sorted((l.qty, l.buy_price, l.sell_price) for l in r.lots)
        assert lots == [
            (3, 785150, 808500),
            (3, 785150, 825454),
            (3, 787500, 808500),
        ]
        # one sell unit unmatched
        assert sum(u.qty for u in r.unmatched_sells) == 1
        # quantity-weighted: each lot's profit uses its own prices
        for l in r.lots:
            assert l.profit == l.sell_price * l.qty - l.tax - l.buy_price * l.qty

    def test_one_buy_splits_across_two_sells(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000),
            _o("s1", False, 150, 4, "SOLD", 2000),
            _o("s2", False, 160, 6, "SOLD", 3000),
        ]
        r = match_offers(offers)
        assert sorted(l.qty for l in r.lots) == [4, 6]
        assert not r.unmatched_buys
        assert not r.unmatched_sells


# --------------------------------------------------------------------------
# Time ordering
# --------------------------------------------------------------------------

class TestTimeOrdering:
    def test_sell_only_matches_earlier_buys(self):
        # A sell at t=1500 cannot consume a buy that completes at t=2000.
        offers = [
            _o("b_early", True, 100, 5, "BOUGHT", 1000),
            _o("s1", False, 150, 10, "SOLD", 1500),
            _o("b_late", True, 100, 5, "BOUGHT", 2000),
        ]
        r = match_offers(offers)
        # sell can only take the 5 early buys; 5 sell qty unmatched;
        # b_late remains an unmatched buy
        assert sum(l.qty for l in r.lots) == 5
        assert sum(u.qty for u in r.unmatched_sells) == 5
        assert sum(u.qty for u in r.unmatched_buys) == 5
        assert r.unmatched_buys[0].uuid == "b_late"

    def test_fifo_oldest_buy_first(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000),
            _o("b2", True, 200, 5, "BOUGHT", 1500),
            _o("s1", False, 300, 5, "SOLD", 2000),
        ]
        r = match_offers(offers)
        assert len(r.lots) == 1
        assert r.lots[0].buy_uuid == "b1"  # oldest consumed first
        assert r.lots[0].buy_price == 100
        assert r.unmatched_buys[0].uuid == "b2"


# --------------------------------------------------------------------------
# Standing time / None posted_at handling
# --------------------------------------------------------------------------

class TestStandingTime:
    def test_standing_time_computed(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000, posted_at_ms=500),
            _o("s1", False, 150, 5, "SOLD", 3000),
        ]
        r = match_offers(offers)
        assert r.lots[0].standing_ms == 3000 - 500

    def test_standing_time_none_when_posted_unknown(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000, posted_at_ms=None),
            _o("s1", False, 150, 5, "SOLD", 3000),
        ]
        r = match_offers(offers)
        assert r.lots[0].standing_ms is None  # not garbage

    def test_standing_time_none_not_negative(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000, posted_at_ms=5000),
            _o("s1", False, 150, 5, "SOLD", 3000),
        ]
        r = match_offers(offers)
        # sell completed before buy posted (clock weirdness) -> None, not neg
        assert r.lots[0].standing_ms is None


# --------------------------------------------------------------------------
# Cross-contamination: flip an item while also selling collected stock
# --------------------------------------------------------------------------

class TestCrossContamination:
    def test_extra_sells_become_unmatched_income(self):
        # Buy 5, sell 8 -> 5 flipped, 3 are collected-stock sales
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000),
            _o("s1", False, 150, 8, "SOLD", 2000),
        ]
        r = match_offers(offers)
        assert sum(l.qty for l in r.lots) == 5
        assert sum(u.qty for u in r.unmatched_sells) == 3
        assert not r.unmatched_buys


# --------------------------------------------------------------------------
# Overrides extension point
# --------------------------------------------------------------------------

class TestExcludedUuids:
    def test_excluded_buy_drops_from_pool(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000),
            _o("s1", False, 150, 5, "SOLD", 2000),
        ]
        r = match_offers(offers, excluded_uuids={"b1"})
        assert r.lots == []
        assert len(r.unmatched_sells) == 1


# --------------------------------------------------------------------------
# Range filter + summarize
# --------------------------------------------------------------------------

class TestRangeAndSummary:
    def test_filter_by_sell_completion(self):
        lots = [
            MatchedLot(1, "X", 5, 100, 150, None, None, 1000, "b", "s"),
            MatchedLot(1, "X", 5, 100, 150, None, None, 5000, "b", "s"),
        ]
        kept = filter_lots(lots, start_ms=2000, end_ms=None)
        assert len(kept) == 1
        assert kept[0].sell_completed_at_ms == 5000

    def test_summarize_totals(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000, item_id=1, item_name="A"),
            _o("s1", False, 150, 10, "SOLD", 2000, item_id=1, item_name="A"),
            _o("b2", True, 50, 4, "BOUGHT", 1000, item_id=2, item_name="B"),
            _o("s2", False, 80, 4, "SOLD", 2000, item_id=2, item_name="B"),
        ]
        r = match_offers(offers)
        s = summarize(r.lots)
        assert len(s["items"]) == 2
        assert s["totals"]["profit"] == sum(l.profit for l in r.lots)
        assert s["totals"]["qty"] == 14
        # sorted by profit desc
        assert s["items"][0]["profit"] >= s["items"][1]["profit"]


# --------------------------------------------------------------------------
# Unknown completion time (finding 6): excluded from matching
# --------------------------------------------------------------------------

class TestUnknownCompletion:
    def test_none_completed_buy_is_unmatched_with_reason(self):
        # A buy with unknown completion can't honor "sell matches earlier buys"
        # -> excluded from matching, surfaced as unmatched with a reason.
        offers = [
            _o("b_none", True, 100, 5, "BOUGHT", None),
            _o("s1", False, 150, 5, "SOLD", 2000),
        ]
        r = match_offers(offers)
        assert r.lots == []
        assert len(r.unmatched_sells) == 1  # sell had no buy to pair with
        assert len(r.unmatched_buys) == 1
        assert r.unmatched_buys[0].uuid == "b_none"
        assert r.unmatched_buys[0].reason == "unknown_completion"

    def test_none_completed_sell_is_unmatched_with_reason(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000),
            _o("s_none", False, 150, 5, "SOLD", None),
        ]
        r = match_offers(offers)
        assert r.lots == []
        assert r.unmatched_buys[0].uuid == "b1"
        assert r.unmatched_sells[0].uuid == "s_none"
        assert r.unmatched_sells[0].reason == "unknown_completion"

    def test_known_completion_pairs_normally(self):
        # Two None-timed fills no longer pair with each other (both excluded).
        offers = [
            _o("b_none", True, 100, 5, "BOUGHT", None),
            _o("s_none", False, 150, 5, "SOLD", None),
        ]
        r = match_offers(offers)
        assert r.lots == []
        assert {u.reason for u in r.unmatched_buys + r.unmatched_sells} == {
            "unknown_completion"
        }


# --------------------------------------------------------------------------
# force_flip: re-include an unknown-completion offer via posted_at_ms ordering
# (post-Phase-6 code review, finding 3)
# --------------------------------------------------------------------------

class TestForceFlip:
    def test_force_flip_readmits_unknown_completion_buy(self):
        # A buy with unknown completion but a KNOWN posted time is force_flipped
        # -> re-admitted to FIFO, ordered by posted time, and pairs with a
        # later sell.
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", None, posted_at_ms=1000),
            _o("s1", False, 200, 5, "SOLD", 2000),
        ]
        # Without force: no lot (b1 excluded as unknown_completion).
        base = match_offers(offers)
        assert base.lots == []
        assert base.unmatched_buys[0].reason == "unknown_completion"
        # With force: b1 re-enters, ordered at posted 1000 <= sell 2000.
        r = match_offers(offers, force_flip_uuids={"b1"})
        assert len(r.lots) == 1
        lot = r.lots[0]
        assert lot.buy_uuid == "b1" and lot.sell_uuid == "s1"
        assert lot.buy_price == 100 and lot.sell_price == 200
        # No leftover unknown-completion buy.
        assert not any(u.reason == "unknown_completion" for u in r.unmatched_buys)

    def test_force_flip_without_posted_time_stays_excluded(self):
        # No completion AND no posted time -> no deterministic FIFO place, so
        # force_flip is a documented no-op: stays excluded.
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", None, posted_at_ms=None),
            _o("s1", False, 200, 5, "SOLD", 2000),
        ]
        r = match_offers(offers, force_flip_uuids={"b1"})
        assert r.lots == []
        assert r.unmatched_buys[0].uuid == "b1"
        assert r.unmatched_buys[0].reason == "unknown_completion"

    def test_force_flip_on_completed_offer_is_noop(self):
        # An offer that already has a completion time is matched normally;
        # force_flip changes nothing.
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", 1000),
            _o("s1", False, 200, 5, "SOLD", 2000),
        ]
        base = match_offers(offers)
        forced = match_offers(offers, force_flip_uuids={"b1"})
        assert len(base.lots) == len(forced.lots) == 1
        assert base.lots[0].profit == forced.lots[0].profit

    def test_not_flip_beats_force_flip(self):
        # If a uuid is (somehow) in both sets, not_flip (explicit exclusion)
        # wins: the offer is excluded, surfaced as reason="not_flip".
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", None, posted_at_ms=1000),
            _o("s1", False, 200, 5, "SOLD", 2000),
        ]
        r = match_offers(offers, excluded_uuids={"b1"}, force_flip_uuids={"b1"})
        assert r.lots == []
        assert any(u.uuid == "b1" and u.reason == "not_flip" for u in r.unmatched_buys)


# --------------------------------------------------------------------------
# not_flip x unknown-completion intersection (finding 7): an offer that is
# BOTH unknown-completion AND not_flip-overridden must land in unrecognized
# income/spend exactly once -- not dropped, not double-counted -- and the
# flip/timeseries consistency invariant must still hold.
# --------------------------------------------------------------------------

class TestNotFlipUnknownCompletionIntersection:
    def test_offer_lands_in_unmatched_exactly_once(self):
        offers = [
            # A buy with unknown completion AND marked not_flip.
            _o("b_both", True, 100, 5, "BOUGHT", None, item_id=1),
            # A normal flip so there's real flip value too.
            _o("b1", True, 100, 5, "BOUGHT", 1000, item_id=2),
            _o("s1", False, 200, 5, "SOLD", 2000, item_id=2),
        ]
        r = match_offers(offers, excluded_uuids={"b_both"})
        # b_both appears once among unmatched buys (not dropped, not doubled).
        b_both = [u for u in r.unmatched_buys if u.uuid == "b_both"]
        assert len(b_both) == 1
        # not_flip is applied up front, so that reason wins (it's excluded
        # before the unknown-completion branch is ever reached).
        assert b_both[0].reason == "not_flip"
        # The real flip is unaffected.
        assert len(r.lots) == 1 and r.lots[0].item_id == 2

    def test_timeseries_consistency_invariant_holds(self):
        # The excluded buy's value must flow into non_flip_spend exactly once,
        # and the flip series must equal /api/flips-style flip totals.
        offers = [
            _o("b_both", True, 100, 5, "BOUGHT", None, item_id=1),
            _o("b1", True, 100, 5, "BOUGHT", _local_ms(2026, 8, 1, 10), item_id=2),
            _o("s1", False, 200, 5, "SOLD", _local_ms(2026, 8, 1, 12), item_id=2),
        ]
        r = match_offers(offers, excluded_uuids={"b_both"})
        ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells)
        # Flip series sums to lot profit (consistency invariant).
        assert sum(d["flip_profit"] for d in ts["days"]) == sum(l.profit for l in r.lots)
        # b_both had no completion time -> its spend is unrecognized (all-time),
        # counted exactly once (5 * 100 = 500), not in any day bucket.
        assert ts["unrecognized_spend"] == 500
        assert sum(d["non_flip_spend"] for d in ts["days"]) == 0


# --------------------------------------------------------------------------
# Config-driven tax threading (finding 1)
# --------------------------------------------------------------------------

class TestTaxThreading:
    def test_match_offers_uses_custom_tax_rules(self):
        # Exempt the item via a custom rule set -> lot pays no tax.
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000, item_id=42),
            _o("s1", False, 150, 10, "SOLD", 2000, item_id=42),
        ]
        rules = TaxRules(exempt_ids=frozenset({42}))
        r = match_offers(offers, tax_rules=rules)
        assert r.lots[0].tax == 0
        assert r.lots[0].profit == 150 * 10 - 100 * 10

    def test_from_config_reads_knobs(self):
        from flip.config import Config

        cfg = Config(tax_rate=0.01, tax_exempt_item_ids=[7])
        rules = TaxRules.from_config(cfg)
        assert rules.tax_rate == 0.01
        assert rules.per_unit(1000, 7) == 0
        assert rules.per_unit(1000, 8) == 10  # 1% of 1000


# --------------------------------------------------------------------------
# filter_lots (findings 7, 8, 10)
# --------------------------------------------------------------------------

class TestFilterLots:
    def _lots(self):
        return [
            MatchedLot(1, "Fire rune", 5, 4, 6, None, None, 1000, "b", "s"),
            MatchedLot(2, "Mithril ore", 5, 150, 160, None, None, 5000, "b", "s"),
        ]

    def test_item_substring(self):
        kept = filter_lots(self._lots(), item="mithril")
        assert [l.item_id for l in kept] == [2]

    def test_item_by_id(self):
        kept = filter_lots(self._lots(), item="1")
        assert [l.item_id for l in kept] == [1]

    def test_whitespace_only_item_is_no_filter(self):
        # Finding 8: whitespace must not behave differently from empty.
        assert len(filter_lots(self._lots(), item="   ")) == 2
        assert len(filter_lots(self._lots(), item="")) == 2

    def test_range_with_single_bound(self):
        # Finding 7: a single bound keeps in-range known-time lots.
        kept = filter_lots(self._lots(), start_ms=2000)
        assert [l.item_id for l in kept] == [2]

    def test_combined_item_and_range(self):
        kept = filter_lots(self._lots(), item="rune", end_ms=2000)
        assert [l.item_id for l in kept] == [1]


# --------------------------------------------------------------------------
# build_timeseries (Phase 4)
# --------------------------------------------------------------------------

class TestBuildTimeseries:
    def test_flip_series_sums_to_lot_profit(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", _local_ms(2026, 8, 1, 10)),
            _o("s1", False, 150, 10, "SOLD", _local_ms(2026, 8, 1, 14)),
            _o("b2", True, 200, 5, "BOUGHT", _local_ms(2026, 8, 2, 9), item_id=2),
            _o("s2", False, 300, 5, "SOLD", _local_ms(2026, 8, 2, 11), item_id=2),
        ]
        r = match_offers(offers)
        ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells)
        total_series_profit = sum(d["flip_profit"] for d in ts["days"])
        assert total_series_profit == sum(lot.profit for lot in r.lots)
        assert total_series_profit == summarize(r.lots)["totals"]["profit"]

    def test_bucketing_boundary_2359_vs_0001(self):
        # A sell at 23:59 local on day 1 and one at 00:01 local on day 2 land
        # in different day buckets, even though they're 2 minutes apart.
        offers = [
            _o("b1", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 1, 0, 0)),
            _o("s1", False, 150, 1, "SOLD", _local_ms(2026, 8, 1, 23, 59)),
            _o("b2", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 1, 0, 0), item_id=2),
            _o("s2", False, 150, 1, "SOLD", _local_ms(2026, 8, 2, 0, 1), item_id=2),
        ]
        r = match_offers(offers)
        ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells)
        by_date = {d["date"]: d["flip_profit"] for d in ts["days"]}
        assert by_date["2026-08-01"] == 47  # s1's lot (147 net - 100 cost)
        assert by_date["2026-08-02"] == 47  # s2's lot, separate day

    def test_zero_fill_inactive_days_when_range_bounded(self):
        offers = [
            _o("b1", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 1, 10)),
            _o("s1", False, 150, 1, "SOLD", _local_ms(2026, 8, 1, 12)),
            _o("b2", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 5, 10), item_id=2),
            _o("s2", False, 150, 1, "SOLD", _local_ms(2026, 8, 5, 12), item_id=2),
        ]
        r = match_offers(offers)
        start_ms = _local_ms(2026, 8, 1, 0, 0)
        end_ms = _local_ms(2026, 8, 5, 23, 59, 59)
        ts = build_timeseries(
            r.lots, r.unmatched_buys, r.unmatched_sells, start_ms=start_ms, end_ms=end_ms
        )
        dates = [d["date"] for d in ts["days"]]
        assert dates == [
            "2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05",
        ]
        by_date = {d["date"]: d for d in ts["days"]}
        # Days 2-4 have no activity: zero, not omitted.
        for gap_day in ("2026-08-02", "2026-08-03", "2026-08-04"):
            assert by_date[gap_day] == {
                "date": gap_day, "flip_profit": 0, "non_flip_income": 0, "non_flip_spend": 0,
            }
        assert by_date["2026-08-01"]["flip_profit"] == 47
        assert by_date["2026-08-05"]["flip_profit"] == 47

    def test_zero_fill_end_none_fills_to_today(self):
        # Finding 1: the 7d/30d presets send end=None. A quiet day inside such
        # an open-ended range must still plot as zero, filled up to "today"
        # (server-local), not collapsed into a gap.
        import datetime as _dt

        today = _dt.date.today()
        d_start = today - _dt.timedelta(days=3)
        d_mid = today - _dt.timedelta(days=2)  # a quiet day inside the window
        active1 = today - _dt.timedelta(days=3)
        active2 = today - _dt.timedelta(days=1)
        offers = [
            _o("b1", True, 100, 1, "BOUGHT",
               _local_ms(active1.year, active1.month, active1.day, 10)),
            _o("s1", False, 150, 1, "SOLD",
               _local_ms(active1.year, active1.month, active1.day, 12)),
            _o("b2", True, 100, 1, "BOUGHT",
               _local_ms(active2.year, active2.month, active2.day, 10), item_id=2),
            _o("s2", False, 150, 1, "SOLD",
               _local_ms(active2.year, active2.month, active2.day, 12), item_id=2),
        ]
        r = match_offers(offers)
        start_ms = _local_ms(d_start.year, d_start.month, d_start.day, 0, 0)
        # end=None, exactly like resolveRange returns for a 7d/30d preset.
        ts = build_timeseries(
            r.lots, r.unmatched_buys, r.unmatched_sells, start_ms=start_ms, end_ms=None
        )
        by_date = {d["date"]: d for d in ts["days"]}
        mid_key = d_mid.strftime("%Y-%m-%d")
        # The quiet day is present and zero (would be a gap without the fix).
        assert mid_key in by_date
        assert by_date[mid_key]["flip_profit"] == 0
        # Fill extends to today (inclusive).
        assert today.strftime("%Y-%m-%d") in by_date
        # Active days carry their value.
        assert by_date[active1.strftime("%Y-%m-%d")]["flip_profit"] == 47
        assert by_date[active2.strftime("%Y-%m-%d")]["flip_profit"] == 47

    def test_zero_fill_both_none_spans_first_to_last_active(self):
        # Finding 1: fully unbounded -> fill between first and last active day,
        # so an interior quiet day is zero rather than omitted.
        offers = [
            _o("b1", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 1, 10)),
            _o("s1", False, 150, 1, "SOLD", _local_ms(2026, 8, 1, 12)),
            _o("b2", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 3, 10), item_id=2),
            _o("s2", False, 150, 1, "SOLD", _local_ms(2026, 8, 3, 12), item_id=2),
        ]
        r = match_offers(offers)
        ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells)
        dates = [d["date"] for d in ts["days"]]
        assert dates == ["2026-08-01", "2026-08-02", "2026-08-03"]
        by_date = {d["date"]: d for d in ts["days"]}
        assert by_date["2026-08-02"]["flip_profit"] == 0

    def test_zero_fill_end_only_fills_from_first_active(self):
        # Finding 1: only an upper bound -> fill from the first active day up
        # to end's day.
        offers = [
            _o("b1", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 2, 10)),
            _o("s1", False, 150, 1, "SOLD", _local_ms(2026, 8, 2, 12)),
        ]
        r = match_offers(offers)
        end_ms = _local_ms(2026, 8, 4, 23, 59, 59)
        ts = build_timeseries(
            r.lots, r.unmatched_buys, r.unmatched_sells, start_ms=None, end_ms=end_ms
        )
        dates = [d["date"] for d in ts["days"]]
        assert dates == ["2026-08-02", "2026-08-03", "2026-08-04"]

    def test_non_flip_income_and_spend_separate_from_flip_profit(self):
        offers = [
            # A flip: buy+sell of Shark.
            _o("b1", True, 100, 5, "BOUGHT", _local_ms(2026, 8, 1, 8)),
            _o("s1", False, 150, 5, "SOLD", _local_ms(2026, 8, 1, 9)),
            # An unmatched (personal) buy of a different item -> non-flip spend.
            _o("b2", True, 500, 2, "BOUGHT", _local_ms(2026, 8, 1, 10), item_id=2),
            # An unmatched (collected) sell of a third item -> non-flip income.
            _o("s3", False, 1000, 1, "SOLD", _local_ms(2026, 8, 1, 11), item_id=3),
        ]
        r = match_offers(offers)
        assert len(r.unmatched_buys) == 1
        assert len(r.unmatched_sells) == 1
        ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells)
        day = ts["days"][0]
        # tax per unit on sell@150 = floor(150*0.02) = 3; profit = (150-3)*5 - 100*5
        assert day["flip_profit"] == (150 - 3) * 5 - 100 * 5
        assert day["non_flip_spend"] == 500 * 2
        # non_flip_income is sell price net of tax: 1000 - floor(1000*0.02) = 980
        assert day["non_flip_income"] == 980

    def test_unknown_completion_excluded_from_days_but_reported(self):
        offers = [
            _o("b1", True, 100, 5, "BOUGHT", None, item_id=1),  # unmatched, no timestamp
            _o("s1", False, 200, 3, "SOLD", None, item_id=2),  # unmatched, no timestamp
        ]
        r = match_offers(offers)
        assert r.unmatched_buys[0].reason == "unknown_completion"
        assert r.unmatched_sells[0].reason == "unknown_completion"
        ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells)
        assert ts["days"] == []
        assert ts["unrecognized_spend"] == 100 * 5
        assert ts["unrecognized_income"] == 200 * 3 - sell_tax_per_unit(200, 2) * 3

    def test_empty_input_no_days(self):
        ts = build_timeseries([], [], [])
        assert ts["days"] == []
        assert ts["unrecognized_income"] == 0
        assert ts["unrecognized_spend"] == 0

    def test_range_filters_out_of_bound_activity(self):
        offers = [
            _o("b1", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 1, 10)),
            _o("s1", False, 150, 1, "SOLD", _local_ms(2026, 8, 1, 12)),
            _o("b2", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 10, 10), item_id=2),
            _o("s2", False, 150, 1, "SOLD", _local_ms(2026, 8, 10, 12), item_id=2),
        ]
        r = match_offers(offers)
        start_ms = _local_ms(2026, 8, 1, 0, 0)
        end_ms = _local_ms(2026, 8, 1, 23, 59, 59)
        ts = build_timeseries(
            r.lots, r.unmatched_buys, r.unmatched_sells, start_ms=start_ms, end_ms=end_ms
        )
        assert [d["date"] for d in ts["days"]] == ["2026-08-01"]
        assert ts["days"][0]["flip_profit"] == 47


# --------------------------------------------------------------------------
# rank_items (Phase 5: top earners)
# --------------------------------------------------------------------------

class TestRankItems:
    def test_roi_and_profit_per_unit(self):
        # buy 10 @ 100 (cost 1000), sell 10 @ 150 (tax floor(150*0.02)=3/unit
        # -> 30, net revenue 1470). profit = 1470 - 1000 = 470;
        # roi = 470/1000 = 0.47; per-unit = 47.
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000, item_id=1, item_name="A"),
            _o("s1", False, 150, 10, "SOLD", 2000, item_id=1, item_name="A"),
        ]
        r = match_offers(offers)
        ranked = rank_items(r.lots)
        assert len(ranked) == 1
        row = ranked[0]
        assert row["profit"] == 470
        assert row["buy_cost"] == 1000
        assert row["roi"] == pytest.approx(0.47)
        assert row["profit_per_unit"] == pytest.approx(47)
        assert row["qty"] == 10
        assert row["lot_count"] == 1

    def test_zero_buy_cost_does_not_divide_by_zero(self):
        # A lot with buy_price=0 has buy_cost=0 -- roi must be None, not a
        # ZeroDivisionError or a misleading inf/0.
        offers = [
            _o("b1", True, 0, 5, "BOUGHT", 1000, item_id=1, item_name="Freebie"),
            _o("s1", False, 100, 5, "SOLD", 2000, item_id=1, item_name="Freebie"),
        ]
        r = match_offers(offers)
        ranked = rank_items(r.lots)
        assert len(ranked) == 1
        assert ranked[0]["buy_cost"] == 0
        assert ranked[0]["roi"] is None
        # qty is nonzero here, so profit_per_unit is still computable.
        assert ranked[0]["profit_per_unit"] is not None

    def test_omits_per_lot_detail(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000, item_id=1, item_name="A"),
            _o("s1", False, 150, 10, "SOLD", 2000, item_id=1, item_name="A"),
        ]
        r = match_offers(offers)
        ranked = rank_items(r.lots)
        assert "lots" not in ranked[0]

    def test_multiple_items_each_ranked_independently(self):
        offers = [
            _o("b1", True, 100, 10, "BOUGHT", 1000, item_id=1, item_name="A"),
            _o("s1", False, 150, 10, "SOLD", 2000, item_id=1, item_name="A"),
            _o("b2", True, 50, 4, "BOUGHT", 1000, item_id=2, item_name="B"),
            _o("s2", False, 80, 4, "SOLD", 2000, item_id=2, item_name="B"),
        ]
        r = match_offers(offers)
        ranked = rank_items(r.lots)
        assert {row["item_name"] for row in ranked} == {"A", "B"}
        for row in ranked:
            assert row["roi"] == pytest.approx(row["profit"] / row["buy_cost"])
