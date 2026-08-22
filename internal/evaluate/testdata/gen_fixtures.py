"""Generates parity fixtures for internal/evaluate from flip/evaluate.py.

Run with:
    cd /Users/zach/Code/osrs-trader/.claude/worktrees/go-migration
    uv run python internal/evaluate/testdata/gen_fixtures.py

Regenerate whenever flip/evaluate.py's numeric behaviour changes on purpose.
Each fixture is a JSON list/dict of cases. NaN is encoded as JSON `null`
(Python's default json.dumps would emit a bare `NaN` token, which is not
valid JSON) so the Go reader can treat null uniformly as math.NaN(); None
(Optional) is also encoded as null, disambiguated on the Go side by field
type, same convention as internal/estimators/testdata/gen_fixtures.py.
"""
import dataclasses
import json
import math
import os
import sys

REPO = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))
sys.path.insert(0, REPO)

import numpy as np  # noqa: E402

from flip import evaluate as ev  # noqa: E402
from flip import tax  # noqa: E402
from flip.config import Config, Holding  # noqa: E402
from flip.series import MarketSeries, Side  # noqa: E402

WIKI_DIR = os.path.join(REPO, "conformance", "testdata", "wiki")
TS_DIR = os.path.join(WIKI_DIR, "timeseries")
OUT_DIR = os.path.dirname(__file__)


def sanitize(obj):
    """Recursively convert numpy scalars to native Python types and NaN
    floats to None, so json.dump never falls back to a masking `default`
    and never emits a bare `NaN` token (invalid JSON). Raises TypeError for
    any truly unrecognized type, same as the stdlib encoder would, so a
    real bug in a fixture generator is never silently swallowed."""
    if obj is None or isinstance(obj, (str, int)):
        return obj
    if isinstance(obj, bool):
        return obj
    if isinstance(obj, np.ndarray):
        return sanitize(obj.tolist())
    if isinstance(obj, (np.bool_, np.floating, np.integer)):
        # numpy scalar (np.bool_, np.float64, np.int64, ...).
        return sanitize(obj.item())
    if isinstance(obj, float):
        return None if math.isnan(obj) else obj
    if isinstance(obj, dict):
        return {k: sanitize(v) for k, v in obj.items()}
    if isinstance(obj, (list, tuple)):
        return [sanitize(v) for v in obj]
    if dataclasses.is_dataclass(obj):
        return sanitize(dataclasses.asdict(obj))
    raise TypeError(f"sanitize: unhandled type {type(obj)!r}: {obj!r}")


def dump(cases, filename):
    with open(os.path.join(OUT_DIR, filename), "w") as f:
        json.dump(sanitize(cases), f, indent=2)


NOW = 1787273002.0  # conformance/testdata/wiki/meta.json's captured_at


def clean_num(x):
    if x is None:
        return None
    try:
        f = float(x)
    except (TypeError, ValueError):
        return None
    if math.isnan(f):
        return None
    return f


def load_wiki_rows(item_id, interval="5m"):
    path = os.path.join(TS_DIR, f"{item_id}-{interval}.json")
    with open(path) as f:
        return json.load(f)["data"]


def build_series(item_id, interval="5m"):
    bucket_s = 300 if interval == "5m" else 3600
    return MarketSeries.from_api(load_wiki_rows(item_id, interval), bucket_s)


def series_to_dict(s: MarketSeries) -> dict:
    """Same shape as internal/series and internal/estimators's own fixture
    dumps, so the Go test's existing seriesFixture decoder (redefined per
    package, since the field is unexported) reads this file unchanged."""
    return {
        "start": s.start,
        "bucket_s": s.bucket_s,
        "bid": s.bid.tolist(),
        "ask": s.ask.tolist(),
        "bid_vol": s.bid_vol.tolist(),
        "ask_vol": s.ask_vol.tolist(),
    }


MAPPING = json.load(open(os.path.join(WIKI_DIR, "mapping.json")))
MAPPING_BY_ID = {m["id"]: m for m in MAPPING}
LATEST = json.load(open(os.path.join(WIKI_DIR, "latest.json")))["data"]
ONE_HOUR = json.load(open(os.path.join(WIKI_DIR, "1h.json")))["data"]


def default_cfg(**overrides):
    return dataclasses.replace(Config(), **overrides)


def item_meta(item_id):
    m = MAPPING_BY_ID[int(item_id)]
    return ev.ItemMeta(id=m["id"], name=m["name"], limit=m.get("limit") or ev.DEFAULT_BUY_LIMIT,
                        members=m.get("members", False))


# ---------------------------------------------------------------------------
# constants
# ---------------------------------------------------------------------------

def gen_constants():
    out = {
        "LOOKBACK_HOURS": ev.LOOKBACK_HOURS,
        "Q_GRID": list(ev.Q_GRID),
        "LEVEL_HALF_LIFE_H": ev.LEVEL_HALF_LIFE_H,
        "VOLUME_HALF_LIFE_H": ev.VOLUME_HALF_LIFE_H,
        "VOLUME_QUANTILE": ev.VOLUME_QUANTILE,
        "IMPACT_FREE_UNITS": ev.IMPACT_FREE_UNITS,
        "OU_SPARSE_MIN_MIDS": ev.OU_SPARSE_MIN_MIDS,
        "MIN_HOURLY_VOLUME": ev.MIN_HOURLY_VOLUME,
        "MIN_HOURLY_EDGE_GP": ev.MIN_HOURLY_EDGE_GP,
        "MAX_PREFILTER_ITEMS": ev.MAX_PREFILTER_ITEMS,
        "PREFILTER_WINDOW_HOURS": ev.PREFILTER_WINDOW_HOURS,
        "PREFILTER_PASS_FRACTION": ev.PREFILTER_PASS_FRACTION,
        "PREFILTER_MIN_HISTORY_HOURS": ev.PREFILTER_MIN_HISTORY_HOURS,
        "DEFAULT_BUY_LIMIT": ev.DEFAULT_BUY_LIMIT,
        "MIN_COVERAGE": ev.MIN_COVERAGE,
        "MAX_STALENESS_MIN": ev.MAX_STALENESS_MIN,
        "MAX_BUCKET_VOLUME_FRAC": ev.MAX_BUCKET_VOLUME_FRAC,
        "DRIFT_GUARD_FRAC": ev.DRIFT_GUARD_FRAC,
        "DRIFT_WINDOW_HOURS": ev.DRIFT_WINDOW_HOURS,
        "MIN_FILLABLE_FLOW": ev.MIN_FILLABLE_FLOW,
        "LONG_SELL_WINDOW_H": ev.LONG_SELL_WINDOW_H,
        "RT_MIN_CONDITIONING": ev.RT_MIN_CONDITIONING,
        "BUCKET_5M_HOURS": ev.BUCKET_5M_HOURS,
        "BUCKET_5M_SECONDS": ev.BUCKET_5M_SECONDS,
    }
    dump(out, "constants.json")


# ---------------------------------------------------------------------------
# _hour_gate
# ---------------------------------------------------------------------------

def gen_hour_gate():
    cases = []
    cfg = default_cfg()

    def add(name, high, low, vol, cfg=cfg, tax_rate=tax.TAX_RATE):
        spread, edge_flow, passes = ev._hour_gate(high, low, vol, cfg, tax_rate)
        cases.append({
            "name": name,
            "input": {"high": high, "low": low, "vol": vol,
                      "min_net_margin": cfg.min_net_margin, "tax_rate": tax_rate},
            "output": {"spread": spread, "edge_flow": edge_flow, "passes": passes},
        })

    add("both_none", None, None, 100)
    add("low_none", 100.0, None, 100)
    add("low_zero", 100.0, 0.0, 100)
    add("high_falsy_zero", 0.0, 50.0, 100)
    add("clears_all_gates", 200.0, 100.0, 1000)
    add("volume_just_below_floor", 200.0, 100.0, ev.MIN_HOURLY_VOLUME - 1)
    add("volume_at_floor_edge_flow_fails", 200.0, 199.0, ev.MIN_HOURLY_VOLUME)
    add("edge_flow_exactly_at_floor", (ev.MIN_HOURLY_EDGE_GP / 1000.0 + 100.0) / (1 - tax.TAX_RATE), 100.0, 1000)
    add("margin_just_below_cfg_floor", 100.0 * (1 + 0.005), 100.0, 100000)
    add("negative_spread_high_below_low", 90.0, 100.0, 1000)

    dump(cases, "hour_gate.json")


# ---------------------------------------------------------------------------
# _one_hour_gate / _multi_hour_gate
# ---------------------------------------------------------------------------

def gen_gate_selection():
    cfg = default_cfg()
    cases = []

    def add_one(name, item, one_hour):
        out = ev._one_hour_gate(item, one_hour, cfg, tax.TAX_RATE)
        cases.append({"name": name, "kind": "one_hour",
                      "input": {"item": item, "one_hour": one_hour},
                      "output": out})

    # 314 (Nature rune) clears the real default gate; 563 (Law rune) fails it
    # (its real margin is below cfg.min_net_margin at this snapshot) -- both
    # are genuine, not constructed, outcomes worth pinning.
    add_one("passes_real_snapshot_314", {"id": 314}, ONE_HOUR)
    add_one("fails_real_snapshot_563", {"id": 563}, ONE_HOUR)
    add_one("absent_from_snapshot", {"id": 999999999}, ONE_HOUR)
    add_one("fails_gate", {"id": 563}, {"563": {"avgHighPrice": 100, "avgLowPrice": 99,
                                                  "highPriceVolume": 1, "lowPriceVolume": 1}})

    def add_multi(name, rows):
        out = ev._multi_hour_gate(rows, cfg, tax.TAX_RATE)
        cases.append({"name": name, "kind": "multi_hour",
                      "input": {"rows": rows}, "output": out})

    # All hours pass.
    good_row = [200.0, 100.0, 1000]
    add_multi("all_pass", [good_row] * 30)
    # Exactly at the 0.5 pass-fraction boundary (15/30 passing -> >= 0.5 -> pass).
    bad_row = [None, None, 0]
    add_multi("exactly_half_pass_boundary", [good_row] * 15 + [bad_row] * 15)
    # Just below the boundary (14/30 -> < 0.5 -> fail).
    add_multi("just_below_half_boundary", [good_row] * 14 + [bad_row] * 16)
    # One-sided hours mixed with passing hours.
    add_multi("mixed_one_sided", [good_row, [100.0, None, 500], good_row, [None, 50.0, 500]])
    add_multi("all_fail", [bad_row] * 24)

    dump(cases, "gate_selection.json")


# ---------------------------------------------------------------------------
# prefilter() end to end, incl. the MAX_PREFILTER_ITEMS truncation tie
# ---------------------------------------------------------------------------

class FakeStore:
    """Mimics store.MarketStore.hourly_metrics for a synthetic prefilter run."""

    def __init__(self, hourly):
        self._hourly = hourly

    def hourly_metrics(self, start_ts, end_ts):
        return self._hourly


def gen_prefilter_full():
    cases = []
    cfg = default_cfg()

    # -- real mapping/1h snapshot, no store -> every item on the 1h gate.
    out = ev.prefilter(MAPPING, ONE_HOUR, cfg, store=None, now=NOW)
    cases.append({
        "name": "real_mapping_no_store_live_1h_gate",
        "kind": "prefilter",
        "input": {"mapping": MAPPING, "one_hour": ONE_HOUR, "now": NOW},
        "output": [{"id": o["id"], "prefilter_path": o["prefilter_path"],
                    "edge_flow": o["edge_flow"], "limit": o["limit"]} for o in out],
    })

    # -- blacklist / members / missing-and-non-positive limit.
    mapping2 = [
        {"id": 1, "name": "Blacklisted", "limit": 100, "members": False},
        {"id": 2, "name": "Members-only excluded", "limit": 100, "members": True},
        {"id": 3, "name": "No limit field", "members": False},
        {"id": 4, "name": "Negative limit", "limit": -5, "members": False},
        {"id": 5, "name": "Zero limit", "limit": 0, "members": False},
        {"id": 6, "name": "Fine", "limit": 100, "members": False},
    ]
    one_hour2 = {
        "1": {"avgHighPrice": 200, "avgLowPrice": 100, "highPriceVolume": 500, "lowPriceVolume": 500},
        "2": {"avgHighPrice": 200, "avgLowPrice": 100, "highPriceVolume": 500, "lowPriceVolume": 500},
        "3": {"avgHighPrice": 200, "avgLowPrice": 100, "highPriceVolume": 500, "lowPriceVolume": 500},
        "6": {"avgHighPrice": 200, "avgLowPrice": 100, "highPriceVolume": 500, "lowPriceVolume": 500},
    }
    cfg_bl = default_cfg(blacklist_ids=[1], members=False)
    out2 = ev.prefilter(mapping2, one_hour2, cfg_bl, store=None, now=NOW)
    cases.append({
        "name": "blacklist_members_missing_and_bad_limit",
        "kind": "prefilter",
        "input": {"mapping": mapping2, "one_hour": one_hour2, "blacklist_ids": [1], "members": False, "now": NOW},
        "output": [{"id": o["id"], "limit": o["limit"], "prefilter_path": o["prefilter_path"]} for o in out2],
    })

    # -- MAX_PREFILTER_ITEMS truncation with a deliberate tie spanning the
    # boundary: 210 items, all identical edge_flow, in a SHUFFLED (not
    # ascending-by-id) mapping order -- a fixed-seed shuffle so a sort that
    # merely "happens" to leave an already-sorted input alone (as an
    # ascending-id input would let an unstable sort's optimizations do)
    # can't accidentally pass this test. Python's stable sort keeps the
    # items in EXACTLY this shuffled order, unchanged, truncated to 200.
    import random
    n = 210
    ids = list(range(10_000, 10_000 + n))
    random.Random(1234).shuffle(ids)
    tie_mapping = [{"id": i, "name": f"tie{i}", "limit": 100, "members": False} for i in ids]
    tie_one_hour = {
        str(i): {"avgHighPrice": 200, "avgLowPrice": 100, "highPriceVolume": 500, "lowPriceVolume": 500}
        for i in ids
    }
    out3 = ev.prefilter(tie_mapping, tie_one_hour, default_cfg(), store=None, now=NOW)
    cases.append({
        "name": "max_prefilter_items_stable_truncation_tie",
        "kind": "prefilter",
        "input": {"mapping": tie_mapping, "one_hour": tie_one_hour, "now": NOW},
        "output": [o["id"] for o in out3],
    })

    # -- multi-hour gate selected once history >= PREFILTER_MIN_HISTORY_HOURS.
    hourly4 = {7: [[200.0, 100.0, 1000]] * ev.PREFILTER_MIN_HISTORY_HOURS}
    mapping4 = [{"id": 7, "name": "Thick history", "limit": 100, "members": False}]
    store4 = FakeStore(hourly4)
    out4 = ev.prefilter(mapping4, {}, default_cfg(), store=store4, now=NOW)
    cases.append({
        "name": "multi_hour_gate_selected_at_min_history",
        "kind": "prefilter",
        "input": {"mapping": mapping4, "history_hours": ev.PREFILTER_MIN_HISTORY_HOURS, "now": NOW},
        "output": [{"id": o["id"], "prefilter_path": o["prefilter_path"]} for o in out4],
    })

    # -- one item just BELOW PREFILTER_MIN_HISTORY_HOURS falls back to 1h gate.
    hourly5 = {7: [[200.0, 100.0, 1000]] * (ev.PREFILTER_MIN_HISTORY_HOURS - 1)}
    one_hour5 = {"7": {"avgHighPrice": 200, "avgLowPrice": 100, "highPriceVolume": 500, "lowPriceVolume": 500}}
    store5 = FakeStore(hourly5)
    out5 = ev.prefilter(mapping4, one_hour5, default_cfg(), store=store5, now=NOW)
    cases.append({
        "name": "thin_history_falls_back_to_1h_gate",
        "kind": "prefilter",
        "input": {"mapping": mapping4, "one_hour": one_hour5,
                  "history_hours": ev.PREFILTER_MIN_HISTORY_HOURS - 1, "now": NOW},
        "output": [{"id": o["id"], "prefilter_path": o["prefilter_path"]} for o in out5],
    })

    dump(cases, "prefilter_full.json")


# ---------------------------------------------------------------------------
# size_qty (SizeQty)
# ---------------------------------------------------------------------------

def gen_size_qty():
    cases = []
    series_by_item = {}
    cfg = default_cfg()

    def add(name, item_id, buy, sell, window_h=cfg.horizon_hours, limit=None, now=NOW):
        s = build_series(item_id).clean()
        series_by_item[item_id] = series_to_dict(s)
        sizing = ev.size_qty(s, buy, sell, window_h, now, cfg, limit=limit)
        cases.append({
            "name": name,
            "input": {"item_id": item_id, "buy": buy, "sell": sell, "window_h": window_h,
                      "limit": limit, "now": now},
            "output": {"qty": sizing.qty, "full_flow": sizing.full_flow},
        })

    for item_id in ["563", "1755", "4151", "21003"]:
        s = build_series(item_id).clean()
        bid_med = float(np.nanmedian(s.bid))
        ask_med = float(np.nanmedian(s.ask))
        add(f"{item_id}_median_levels_unlimited", item_id, int(bid_med), int(ask_med), limit=None)
        add(f"{item_id}_median_levels_limit_1", item_id, int(bid_med), int(ask_med), limit=1)
        add(f"{item_id}_median_levels_limit_10000", item_id, int(bid_med), int(ask_med), limit=10000)
        add(f"{item_id}_no_flow_extreme_level", item_id, 1, int(ask_med * 100), limit=None)

    dump({"series": series_by_item, "cases": cases}, "size_qty.json")


# ---------------------------------------------------------------------------
# evaluate() -- full check table over a variety of items/configs
# ---------------------------------------------------------------------------

def check_list(checks):
    return [{"name": c.name, "passed": c.passed} for c in checks]


def quote_dict(q):
    if q is None:
        return None
    return {
        "q": q.q, "buy": q.buy, "sell": q.sell, "net_unit": q.net_unit, "qty": q.qty,
        "full_flow": q.full_flow, "slot_hours": q.slot_hours,
        "p_buy_p": q.p_buy.p, "p_buy_n_eff": q.p_buy.n_eff,
        "rt_p": q.rt.est.p, "rt_n_eff": q.rt.est.n_eff, "rt_hold_h": q.rt.hold_h,
        "rt_n_conditioning": q.rt.n_conditioning,
        "e_profit": q.e_profit, "score": q.score,
        "cycle_profit_at_100": q.cycle_profit(100),
    }


def eval_dict(e):
    return {
        "half_life_h": e.half_life_h, "ou_source": e.ou_source,
        "drift_per_horizon": e.drift_per_horizon,
        "coverage_bid": e.coverage_bid, "coverage_ask": e.coverage_ask,
        "best": quote_dict(e.best), "checks": check_list(e.checks),
        "rejected": e.rejected,
        "latest_high": e.latest_high, "latest_low": e.latest_low,
    }


def latest_input_dict(kind, lat):
    """Serializable description of the `latest` argument for the Go test to
    reconstruct: kind is "none" (nil *Latest, staleness SKIPS), "missing"
    (Latest.missing()/LatestMissing(), staleness FAILS), or "value" (a real
    snapshot)."""
    if kind != "value":
        return {"kind": kind}
    return {"kind": "value", "high": lat.high, "low": lat.low,
            "high_ts": lat.high_ts, "low_ts": lat.low_ts}


def cfg_dict(cfg):
    d = dataclasses.asdict(cfg)
    d.pop("holdings", None)
    return d


def gen_evaluate_cases():
    cases = []
    cfg = default_cfg()

    def latest_of(item_id):
        h = LATEST.get(str(item_id))
        if h is None:
            return None
        return ev.Latest(high=h.get("high"), low=h.get("low"),
                          high_ts=h.get("highTime"), low_ts=h.get("lowTime"))

    def add(name, item_id, cfg=cfg, now=NOW, latest="default", s5m_override=None, s1h_override=None):
        meta = item_meta(item_id)
        s5m = build_series(item_id, "5m") if s5m_override is None else s5m_override
        s1h = build_series(item_id, "1h") if s1h_override is None else s1h_override
        if latest == "default":
            lat_kind, lat = "value", latest_of(item_id)
        elif latest is None:
            lat_kind, lat = "none", None
        else:
            lat_kind, lat = "missing", latest
        e = ev.evaluate(meta, s5m, s1h, lat, cfg, now=now)
        cases.append({
            "name": name,
            "input": {
                "item": {"id": meta.id, "name": meta.name, "limit": meta.limit, "members": meta.members},
                "s5m": series_to_dict(s5m), "s1h": series_to_dict(s1h),
                "latest": latest_input_dict(lat_kind, lat),
                "now": now, "cfg": cfg_dict(cfg),
            },
            "output": eval_dict(e),
        })

    # A real item that clears EVERY check at default cfg (found by sweeping
    # all 52 conformance items for evaluate().rejected is None) -- the one
    # case that pins the whole check table passing.
    add("fully_passing_dragon_claws", "13652")

    # A liquid, real item that fails min_profit under the real default
    # min_profit_per_slot floor (a common, representative shortlist miss).
    add("healthy_liquid_563", "563")
    # A high-value real item whose /latest diverges outside the cleaned
    # [Q05, Q95] band -- divergence fails.
    add("healthy_liquid_4151_abyssal_whip", "4151")

    # No /latest snapshot at all -> staleness check SKIPPED (absent from checks).
    add("no_latest_snapshot_skips_staleness", "563", latest=None)

    # /latest present but item missing from it -> LatestMissing(), staleness FAILS.
    add("latest_missing_item_staleness_fails", "563", latest=ev.Latest.missing())

    # now far in the future -> everything stale -> staleness AND coverage fail
    # (real data, no synthetic construction needed).
    add("far_future_now_staleness_fails", "563", now=NOW + 100 * 3600)

    # Both sides completely empty -> has_data fails (the only check that can
    # run at all).
    empty = MarketSeries.from_api([], 300)
    add("empty_both_sides_has_data_fails", "563", s5m_override=empty, s1h_override=empty)

    # A lenient min_profit_per_slot floor on the same real 563 series that
    # fails min_profit at the default floor -- flips exactly that one check
    # to passing, nothing else, proving min_profit is independently wired
    # to cfg.min_profit_per_slot and not entangled with the other gates.
    lenient_cfg = default_cfg(min_profit_per_slot=1)
    add("lenient_min_profit_floor_passes", "563", cfg=lenient_cfg)

    dump(cases, "evaluate_cases.json")


# ---------------------------------------------------------------------------
# advise_holding
# ---------------------------------------------------------------------------

def gen_advise_holding():
    cases = []
    cfg = default_cfg()

    def add(name, item_id, holding, now=NOW, s5m_override=None):
        meta = item_meta(item_id)
        s5m = build_series(item_id, "5m") if s5m_override is None else s5m_override
        s1h = build_series(item_id, "1h")
        advice = ev.advise_holding(meta, s5m, s1h, holding, cfg, now=now)
        cases.append({
            "name": name,
            "input": {
                "item": {"id": meta.id, "name": meta.name, "limit": meta.limit, "members": meta.members},
                "s5m": series_to_dict(s5m), "s1h": series_to_dict(s1h),
                "holding": dataclasses.asdict(holding), "now": now,
            },
            "output": dataclasses.asdict(advice),
        })

    # Underwater: avg_cost absurdly high vs current levels.
    add("underwater_position", "563", Holding(id=563, qty=1000, avg_cost=999_999.0))
    # Profitable: avg_cost far below current sell levels.
    add("profitable_position", "563", Holding(id=563, qty=1000, avg_cost=1.0))
    # No data at all -> NoData=True, everything else zero-valued.
    empty = MarketSeries.from_api([], 300)
    add("no_data_empty_series", "563", Holding(id=563, qty=10, avg_cost=100.0), s5m_override=empty)

    dump(cases, "advise_holding.json")


if __name__ == "__main__":
    gen_constants()
    gen_hour_gate()
    gen_gate_selection()
    gen_prefilter_full()
    gen_size_qty()
    gen_evaluate_cases()
    gen_advise_holding()
    print("wrote fixtures to", OUT_DIR)
