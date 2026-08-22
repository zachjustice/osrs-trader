"""Generates matching_parity.json: flip.tradelog.matching.match_offers (plus
summarize/rank_items/build_timeseries) outputs over a set of hand-built offer
scenarios, to pin the Go port (internal/tradelog/matching) against the
reference implementation.

Run from the repo root:

    uv run python internal/tradelog/matching/testdata/gen_fixtures.py \
        > internal/tradelog/matching/testdata/matching_parity.json

Each scenario is a self-contained offer ledger (the same offer-row shape
tests/conftest.py's `offer_row` builds) plus the excluded_uuids/
force_flip_uuids overrides to run match_offers with. The fixture captures
match_offers' full MatchResult (lots + both unmatched lists, each lot's
derived money fields included so the Go MatchedLot.MarshalJSON output can be
diffed directly), summarize()'s totals, rank_items()'s ROI/profit_per_unit,
and build_timeseries()'s day buckets -- covering the FIFO splitting, time
gate, participation-state filter, override, tax-per-unit, and local-day-
bucketing behavior the Go port must reproduce exactly.

The Go test (matching_parity_test.go) reads scenarios' `offers` straight out
of this fixture (OfferRow carries json tags matching this file's offer-row
shape), so there is no separate hand-written Go input to keep in sync --
only the fixture itself needs regenerating when a scenario changes here.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[4]))

from flip.tradelog.matching import (  # noqa: E402
    TaxRules,
    build_timeseries,
    match_offers,
    rank_items,
    summarize,
)


def offer_row(uuid, is_buy, price, qty_filled, state, completed_at_ms,
              item_id=1, item_name="Item", posted_at_ms=None, qty_total=None):
    return {
        "uuid": uuid,
        "item_id": item_id,
        "item_name": item_name,
        "is_buy": is_buy,
        "price": price,
        "qty_filled": qty_filled,
        "qty_total": qty_total if qty_total is not None else qty_filled,
        "slot": 0,
        "state": state,
        "completed_at_ms": completed_at_ms,
        "posted_at_ms": posted_at_ms,
    }


def lot_dict(lot):
    return lot.to_dict()


def unmatched_dict(u):
    return u.to_dict()


def run_scenario(name, offers, excluded_uuids=None, force_flip_uuids=None,
                  ts_start_ms=None, ts_end_ms=None):
    r = match_offers(
        offers,
        excluded_uuids=frozenset(excluded_uuids or ()),
        force_flip_uuids=frozenset(force_flip_uuids or ()),
    )
    s = summarize(r.lots)
    ranked = rank_items(r.lots)
    ts = build_timeseries(r.lots, r.unmatched_buys, r.unmatched_sells,
                           start_ms=ts_start_ms, end_ms=ts_end_ms)
    return {
        "name": name,
        "offers": offers,
        "excluded_uuids": sorted(excluded_uuids or ()),
        "force_flip_uuids": sorted(force_flip_uuids or ()),
        "ts_start_ms": ts_start_ms,
        "ts_end_ms": ts_end_ms,
        "result": {
            "lots": [lot_dict(l) for l in r.lots],
            "unmatched_buys": [unmatched_dict(u) for u in r.unmatched_buys],
            "unmatched_sells": [unmatched_dict(u) for u in r.unmatched_sells],
        },
        "summary": {
            "items": [
                {k: v for k, v in g.items() if k != "lots"} for g in s["items"]
            ],
            "totals": s["totals"],
        },
        "rank_items": ranked,
        "timeseries": ts,
    }


scenarios = []

# 1. Simple one-buy-one-sell.
scenarios.append(run_scenario(
    "single_buy_single_sell",
    [
        offer_row("b1", True, 100, 10, "BOUGHT", 1000),
        offer_row("s1", False, 150, 10, "SOLD", 2000),
    ],
))

# 2. One sell consuming several buys (FIFO across a boundary), from the
# acceptance-criteria Verac's shape.
scenarios.append(run_scenario(
    "acceptance_split",
    [
        offer_row("b1", True, 785150, 6, "BOUGHT", 1000, item_name="Verac's armour set"),
        offer_row("b2", True, 787500, 3, "BOUGHT", 1100, item_name="Verac's armour set"),
        offer_row("s1", False, 825454, 3, "SOLD", 2000, item_name="Verac's armour set"),
        offer_row("s2", False, 808500, 7, "SOLD", 3000, item_name="Verac's armour set"),
    ],
))

# 3. One buy split across several sells.
scenarios.append(run_scenario(
    "one_buy_splits_across_two_sells",
    [
        offer_row("b1", True, 100, 10, "BOUGHT", 1000),
        offer_row("s1", False, 150, 4, "SOLD", 2000),
        offer_row("s2", False, 160, 6, "SOLD", 3000),
    ],
))

# 4. Partial fill via CANCELLED_SELL/CANCELLED_BUY, plus in-flight exclusion.
scenarios.append(run_scenario(
    "partial_fill_and_in_flight",
    [
        offer_row("b1", True, 100, 6, "CANCELLED_BUY", 1000, qty_total=10),
        offer_row("s1", False, 150, 6, "SOLD", 2000),
        offer_row("b2", True, 50, 10, "BOUGHT", 500, item_id=2),
        offer_row("s2", False, 80, 4, "CANCELLED_SELL", 1500, item_id=2, qty_total=10),
        offer_row("b_flight", True, 100, 5, "BUYING", 900, item_id=3),
        offer_row("s_flight", False, 150, 5, "SELLING", 1200, item_id=3),
    ],
))

# 5. Time gate: a sell completed strictly before any buy on the item
# completed must yield zero lots (not just posted-time skew).
scenarios.append(run_scenario(
    "time_gate_rejects_out_of_order",
    [
        offer_row("s1", False, 100, 5, "SOLD", 1000, item_id=6),
        offer_row("b1", True, 50, 5, "BOUGHT", 2000, item_id=6),
    ],
))

# 6. Loot: an item sold that was never bought.
scenarios.append(run_scenario(
    "sell_only_is_loot",
    [
        offer_row("s1", False, 150, 5, "SOLD", 1000, item_id=9),
    ],
))

# 7. Tax boundaries: exempt item, sub-50gp price at large qty, and the 5M cap.
scenarios.append(run_scenario(
    "tax_boundaries",
    [
        offer_row("b_exempt", True, 10, 5, "BOUGHT", 1000, item_id=558, item_name="Mind rune"),
        offer_row("s_exempt", False, 1000, 5, "SOLD", 2000, item_id=558, item_name="Mind rune"),
        offer_row("b_sub50", True, 1, 1000, "BOUGHT", 1000, item_id=700, item_name="Cheap ore"),
        offer_row("s_sub50", False, 49, 1000, "SOLD", 2000, item_id=700, item_name="Cheap ore"),
        offer_row("b_cap", True, 1, 2, "BOUGHT", 1000, item_id=20997, item_name="Twisted bow"),
        offer_row("s_cap", False, 300_000_000, 2, "SOLD", 2000, item_id=20997, item_name="Twisted bow"),
    ],
))

# 8. not_flip / force_flip overrides, including the "both" intersection.
scenarios.append(run_scenario(
    "overrides",
    [
        offer_row("b_forced", True, 100, 5, "BOUGHT", None, item_id=11, posted_at_ms=1000),
        offer_row("s_forced", False, 200, 5, "SOLD", 2000, item_id=11),
        offer_row("b_not_flip", True, 100, 5, "BOUGHT", 1000, item_id=12),
        offer_row("s_not_flip", False, 200, 5, "SOLD", 2000, item_id=12),
        offer_row("b_both", True, 100, 5, "BOUGHT", None, item_id=13, posted_at_ms=1000),
    ],
    excluded_uuids={"b_not_flip", "b_both"},
    force_flip_uuids={"b_forced", "b_both"},
))

# 9. /api/top-items grouping + ROI, from the conformance TestTopItems fixture
# (two items, deliberately asymmetric ROIs 0.96 vs 0.078).
scenarios.append(run_scenario(
    "top_items_roi",
    [
        offer_row("t-buy-1", True, 100, 20, "BOUGHT", 1_000_000, item_id=1, item_name="Fire rune"),
        offer_row("t-sell-1a", False, 200, 10, "SOLD", 1_500_000, item_id=1, item_name="Fire rune"),
        offer_row("t-sell-1b", False, 200, 10, "SOLD", 1_600_000, item_id=1, item_name="Fire rune"),
        offer_row("t-buy-2", True, 1000, 5, "BOUGHT", 2_000_000, item_id=2, item_name="Nature rune"),
        offer_row("t-sell-2", False, 1100, 5, "SOLD", 2_500_000, item_id=2, item_name="Nature rune"),
    ],
))

# 10. build_timeseries local-day bucketing, zero-fill, and unrecognized
# income/spend. Uses local-time epoch-ms constructed the same way
# tests/test_matching.py's _local_ms helper does.
import datetime as _dt  # noqa: E402


def _local_ms(y, mo, d, h=12, mi=0, s=0):
    return int(_dt.datetime(y, mo, d, h, mi, s).timestamp() * 1000)


ts_offers = [
    offer_row("b1", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 1, 0, 0), item_id=1),
    offer_row("s1", False, 150, 1, "SOLD", _local_ms(2026, 8, 1, 23, 59), item_id=1),
    offer_row("b2", True, 100, 1, "BOUGHT", _local_ms(2026, 8, 1, 0, 0), item_id=2),
    offer_row("s2", False, 150, 1, "SOLD", _local_ms(2026, 8, 2, 0, 1), item_id=2),
    offer_row("b3", True, 500, 2, "BOUGHT", _local_ms(2026, 8, 1, 10), item_id=3),  # unmatched buy
    offer_row("s4", False, 1000, 1, "SOLD", _local_ms(2026, 8, 1, 11), item_id=4),  # unmatched sell (loot)
    offer_row("b5", True, 100, 5, "BOUGHT", None, item_id=5),  # unknown completion, unmatched
    offer_row("s5", False, 200, 3, "SOLD", None, item_id=6),  # unknown completion, unmatched
]
scenarios.append(run_scenario(
    "build_timeseries_bucketing",
    ts_offers,
    ts_start_ms=_local_ms(2026, 8, 1, 0, 0),
    ts_end_ms=_local_ms(2026, 8, 2, 23, 59, 59),
))

print(json.dumps(scenarios, indent=2))
