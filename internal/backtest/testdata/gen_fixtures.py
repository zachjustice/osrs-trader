"""Generates internal/backtest/testdata fixtures from the Python reference
(flip/backtest.py), per plans/go-migration.md's parity-fixture recipe.

Run from the repo root:

    uv run python internal/backtest/testdata/gen_fixtures.py

Three fixtures come out of this:

1. aggregate_1h_parity.json -- flip.backtest._aggregate_1h (pure): rolls 5m
   buckets into 1h VWAP buckets, dropping (not mean-filling) a
   priced-but-zero-volume hour. Covers a normal multi-bucket hour, a gap
   hour, a zero-volume-but-priced hour (must be dropped), and a
   null-price-on-one-side bucket.

2. apply_pnl_parity.json -- flip.backtest._apply_pnl (pure): P&L from one
   SimulateFlip-shaped outcome. Covers bought==0 (no-op), a full sell
   (leftover==0), and a partial sell with a leftover marked to exit_bid.

3. replay_core_parity.json -- flip.backtest._run (pure, synchronous: no
   network/DB I/O, series/by_id/cfg passed straight in), captured by
   monkeypatching a fake console and parsing its printed lines with the
   same regexes conformance/cli_backtest_test.go uses against real CLI
   stdout. Cases:
     - "db_real_fixture": the same 73.8h market fixture and config
       overrides (min_profit_per_slot/min_net_margin/sell_window_hours)
       conformance/cli_backtest_test.go's
       TestBacktestDBSeededAggregatesAndTrace uses, narrowed to its
       top-10-by-volume items (real market dynamics, a fraction of the
       size of embedding all 52) so this is its own independent parity
       check rather than a byte-for-byte repeat of that conformance case.
       Item order is ascending item_id, matching store.load_all_series's
       own SQL order (ORDER BY item_id ASC) that flip/backtest.py's
       _run_db feeds into _run.
     - "custom_order_short_span": a small hand-built 2-item scenario whose
       series dict is inserted in a NON-ascending-item-id order (mimicking
       api mode's prefilter-edge-flow-desc order) with a short
       horizon/sell_window, to pin that _run's candidate SELECTION
       actually follows insertion order, not item ID.
     - "not_enough_history": too little span for even one cycle -- must
       hit the "Not enough history to backtest" bail path with no cycles.
     - "no_cycles_produced": enough span for a cycle grid, but no item
       ever clears evaluate()'s checks -- must hit "No cycles produced
       any trades."
"""

import json
import math
import os
import re
import sys

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))
if ROOT not in sys.path:
    sys.path.insert(0, ROOT)

from flip.backtest import _aggregate_1h, _apply_pnl, _run  # noqa: E402
from flip.config import Config  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
MARKET_JSONL = os.path.join(ROOT, "conformance", "testdata", "market", "five_minute.jsonl")
MAPPING_JSON = os.path.join(ROOT, "conformance", "testdata", "wiki", "mapping.json")


def clean(x):
    if x is None:
        return None
    f = float(x)
    if math.isnan(f):
        return None
    return f


# -- 1. _aggregate_1h -----------------------------------------------------

def gen_aggregate_1h():
    def row(ts, high=None, low=None, hv=0, lv=0):
        return {"timestamp": ts, "avgHighPrice": high, "avgLowPrice": low,
                "highPriceVolume": hv, "lowPriceVolume": lv}

    H = 3600
    cases = [
        {
            "name": "single_full_hour_two_buckets",
            "input": [row(0, 10, 8, 100, 50), row(300, 12, 9, 200, 150)],
        },
        {
            "name": "gap_hour_dropped_by_absence",
            "input": [row(0, 10, 8, 100, 50), row(2 * H, 20, 18, 100, 50)],
        },
        {
            "name": "priced_but_zero_volume_hour_is_dropped",
            "input": [row(0, 10, 8, 0, 0), row(300, 11, 9, 0, 0)],
        },
        {
            "name": "one_side_null_price_in_bucket",
            "input": [row(0, 10, None, 100, 0), row(300, 12, 9, 50, 80)],
        },
        {
            "name": "mixed_hour_some_zero_vol_some_not",
            "input": [row(0, 10, 8, 0, 0), row(300, 14, 8, 40, 20)],
        },
        {"name": "empty", "input": []},
    ]
    out = []
    for c in cases:
        result = _aggregate_1h(c["input"])
        out.append({
            "name": c["name"],
            "input": c["input"],
            "output": [
                {
                    "timestamp": r["timestamp"],
                    "avgHighPrice": clean(r["avgHighPrice"]),
                    "avgLowPrice": clean(r["avgLowPrice"]),
                    "highPriceVolume": clean(r["highPriceVolume"]),
                    "lowPriceVolume": clean(r["lowPriceVolume"]),
                }
                for r in result
            ],
        })
    with open(os.path.join(HERE, "aggregate_1h_parity.json"), "w") as f:
        json.dump(out, f, indent=2)
    print("wrote aggregate_1h_parity.json:", len(out), "cases")


# -- 2. _apply_pnl ---------------------------------------------------------

class FakeOutcome:
    def __init__(self, bought, sold, exit_bid=None):
        self.bought = bought
        self.sold = sold
        self.exit_bid = exit_bid


def gen_apply_pnl():
    cases = [
        {"name": "never_bought", "item_id": 561, "buy": 100, "sell": 110,
         "bought": 0, "sold": 0, "exit_bid": None},
        {"name": "fully_sold_no_leftover", "item_id": 561, "buy": 100, "sell": 110,
         "bought": 1000, "sold": 1000, "exit_bid": None},
        {"name": "partial_sell_leftover_marked_to_exit_bid", "item_id": 561,
         "buy": 100, "sell": 110, "bought": 1000, "sold": 400, "exit_bid": 105.0},
        {"name": "partial_sell_no_exit_bid_leftover_unmarked", "item_id": 561,
         "buy": 100, "sell": 110, "bought": 1000, "sold": 400, "exit_bid": None},
        {"name": "high_value_item_tax_cap", "item_id": 11832, "buy": 20_000_000,
         "sell": 20_500_000, "bought": 8, "sold": 8, "exit_bid": None},
        {"name": "exempt_item_bond", "item_id": 13190, "buy": 9_000_000,
         "sell": 9_100_000, "bought": 2, "sold": 1, "exit_bid": 9_050_000.0},
    ]
    out = []
    for c in cases:
        outcome = FakeOutcome(c["bought"], c["sold"], c["exit_bid"])
        pnl = _apply_pnl(c["item_id"], c["buy"], c["sell"], outcome)
        out.append({**c, "want_pnl": pnl})
    with open(os.path.join(HERE, "apply_pnl_parity.json"), "w") as f:
        json.dump(out, f, indent=2)
    print("wrote apply_pnl_parity.json:", len(out), "cases")


# -- 3. _run (core replay loop) --------------------------------------------

class FakeConsole:
    def __init__(self):
        self.lines = []

    def print(self, msg=""):
        # Strip Rich markup ([red]...[/red], [dim]...[/dim]) -- irrelevant
        # to parity, and it just adds noise to the regexes below.
        self.lines.append(re.sub(r"\[/?\w+\]", "", str(msg)))


CYCLES_RE = re.compile(r"Cycles: (\d+)\s+GP/cycle: ([\d,-]+)\s+GP/hour: ([\d,-]+)")
TOTALS_RE = re.compile(r"Profitable cycles: (\d+)%\s+Total: ([\d,-]+)\s+Max drawdown: ([\d,-]+)")
BUY_TOUCH_RE = re.compile(
    r"Buy touch:\s+predicted (\d+)%\s+realized (\d+)%(?:\s+\(mean qty filled: (\d+)%\))?")
SELL_TOUCH_RE = re.compile(
    r"Sell touch:\s+predicted (\d+)%\s+realized (\d+)% given buy(?:\s+\(mean qty sold: (\d+)%\))?")
MAX_WINDOW_RE = re.compile(r"Max window ts reached: (\d+)")
TRACE_RE = re.compile(
    r"trace cycle=(\d+) item=(\d+):.*? buy=(\d+) sell=(-?\d+) bought=(\d+) sold=(\d+) pnl=(-?\d+)")


def parse_gp(s):
    return int(s.replace(",", ""))


def run_case(series, series_1h_by_id, by_id, cfg, end_ts=None, trace=False):
    console = FakeConsole()
    _run(series, series_1h_by_id, by_id, cfg, console, end_ts=end_ts, trace=trace)
    text = "\n".join(console.lines)

    m = CYCLES_RE.search(text)
    if m is None:
        # A bail-out path: no cycles/aggregate line at all.
        return {"error_lines": console.lines}

    cycles, gp_cycle, gp_hour = int(m.group(1)), parse_gp(m.group(2)), parse_gp(m.group(3))
    tm = TOTALS_RE.search(text)
    profitable_pct, total, drawdown = int(tm.group(1)), parse_gp(tm.group(2)), parse_gp(tm.group(3))

    want = {
        "cycles": cycles, "gp_cycle": gp_cycle, "gp_hour": gp_hour,
        "profitable_pct": profitable_pct, "total": total, "max_drawdown": drawdown,
    }

    bm = BUY_TOUCH_RE.search(text)
    if bm:
        want["has_buy_touch"] = True
        want["pred_buy_touch_pct"] = int(bm.group(1))
        want["real_buy_touch_pct"] = int(bm.group(2))
        if bm.group(3) is not None:
            want["has_buy_frac"] = True
            want["mean_buy_frac_pct"] = int(bm.group(3))
        else:
            want["has_buy_frac"] = False
    else:
        want["has_buy_touch"] = False

    sm = SELL_TOUCH_RE.search(text)
    if sm:
        want["has_sell_touch"] = True
        want["pred_sell_touch_pct"] = int(sm.group(1))
        want["real_sell_touch_pct"] = int(sm.group(2))
        if sm.group(3) is not None:
            want["has_sell_frac"] = True
            want["mean_sell_frac_pct"] = int(sm.group(3))
        else:
            want["has_sell_frac"] = False
    else:
        want["has_sell_touch"] = False

    wm = MAX_WINDOW_RE.search(text)
    want["max_window_ts"] = int(wm.group(1)) if wm else None

    trace_lines = []
    for tl in TRACE_RE.finditer(text):
        trace_lines.append({
            "cycle_ts": int(tl.group(1)), "item_id": int(tl.group(2)),
            "buy": int(tl.group(3)), "sell": int(tl.group(4)),
            "bought": int(tl.group(5)), "sold": int(tl.group(6)), "pnl": int(tl.group(7)),
        })
    want["trace"] = trace_lines
    return want


def load_market_jsonl():
    rows = []
    with open(MARKET_JSONL) as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            rows.append(json.loads(line))
    return rows


def to_bucket(r):
    return {
        "timestamp": r["ts"],
        "avgHighPrice": r["avg_high_price"],
        "avgLowPrice": r["avg_low_price"],
        "highPriceVolume": r["high_price_volume"],
        "lowPriceVolume": r["low_price_volume"],
    }


def cfg_dict(cfg: Config):
    return {
        "available_gold": cfg.available_gold, "n_slots": cfg.n_slots, "members": cfg.members,
        "horizon_hours": cfg.horizon_hours, "sell_window_hours": cfg.sell_window_hours,
        "min_profit_per_slot": cfg.min_profit_per_slot, "min_net_margin": cfg.min_net_margin,
    }


def gen_replay_core():
    cases = []

    # -- case 1: a curated slice of conformance's DB fixture --------------
    # Full parity against conformance/cli_backtest_test.go's own 52-item
    # baseline is out of scope here (that is the conformance suite's job,
    # exercised once cmd/flip wires this package up); this fixture only
    # needs to be a faithful, regenerable Python-vs-Go parity check, so it
    # keeps just the fixture's top-10-by-volume items (a fraction of the
    # size, same real market dynamics) rather than embedding all 52.
    market_rows = load_market_jsonl()
    mapping = json.load(open(MAPPING_JSON))
    by_id_full = {m["id"]: m for m in mapping}

    all_series = {}
    for r in market_rows:
        all_series.setdefault(r["item_id"], []).append(to_bucket(r))
    for item_id in all_series:
        all_series[item_id].sort(key=lambda b: b["timestamp"])

    def total_vol(buckets):
        return sum((b["highPriceVolume"] or 0) + (b["lowPriceVolume"] or 0) for b in buckets)

    def span_hours(buckets):
        ts = [b["timestamp"] for b in buckets]
        return (max(ts) - min(ts)) / 3600.0

    # Item 9731 (Mind shield) is the ONLY item in this fixture with the
    # fixture's full 73.8h span; every other item only has ~30.3h (the
    # api-mode fixture's shallower window -- see
    # TestBacktestAPISourceReplays's own comment on this same file). Keep
    # it explicitly so this curated subset still spans enough history for
    # more than one cycle, on top of the 9 highest-volume items otherwise.
    must_keep = [i for i in all_series if span_hours(all_series[i]) > 70]
    by_volume = sorted(all_series, key=lambda i: total_vol(all_series[i]), reverse=True)
    top_ids = list(dict.fromkeys(must_keep + by_volume))[:10]
    # Ascending item_id order, matching store.load_all_series's SQL order.
    ordered_ids = sorted(top_ids)
    series = {i: all_series[i] for i in ordered_ids}

    by_id = {}
    for item_id in list(series):
        m = by_id_full.get(item_id)
        if not m or not m.get("limit"):
            del series[item_id]
            continue
        by_id[item_id] = m
    series_1h = {item_id: _aggregate_1h(buckets) for item_id, buckets in series.items()}

    cfg1 = Config(min_profit_per_slot=100, min_net_margin=0.0, sell_window_hours=4.0)
    end_ts1 = 1787273002
    want1 = run_case(series, series_1h, by_id, cfg1, end_ts=end_ts1, trace=True)
    cases.append({
        "name": "db_real_fixture",
        "cfg": cfg_dict(cfg1),
        "end_ts": end_ts1,
        "trace": True,
        "items": [
            {"id": item_id, "name": by_id[item_id]["name"], "limit": by_id[item_id]["limit"],
             "members": bool(by_id[item_id].get("members", False)),
             "buckets5m": series[item_id], "buckets1h": series_1h[item_id]}
            for item_id in series  # preserves the ascending-id insertion order fixed above
        ],
        "want": want1,
    })

    # -- case 2: custom (non-ascending-id) insertion order ----------------
    # Two items built from real fixture data (9731 "Mind shield" and 555
    # "Water rune") but inserted in DESCENDING id order, with a much
    # shorter horizon/sell_window (api-mode-like) so this exercises a
    # short, few-cycle replay whose SELECTION order pins to insertion
    # order, not id order.
    small_ids = [9731, 555]
    series2 = {i: all_series.get(i, []) for i in small_ids if i in all_series}
    series2 = {i: series2[i] for i in sorted(series2, key=lambda i: -i)}  # descending id
    series_1h2 = {i: _aggregate_1h(series2[i]) for i in series2}
    by_id2 = {i: by_id_full[i] for i in series2}
    cfg2 = Config(min_profit_per_slot=100, min_net_margin=0.0,
                  horizon_hours=1.0, sell_window_hours=2.0)
    end_ts2 = 1787273002
    want2 = run_case(series2, series_1h2, by_id2, cfg2, end_ts=end_ts2, trace=True)
    cases.append({
        "name": "custom_order_short_span",
        "cfg": cfg_dict(cfg2),
        "end_ts": end_ts2,
        "trace": True,
        "items": [
            {"id": item_id, "name": by_id2[item_id]["name"], "limit": by_id2[item_id]["limit"],
             "members": bool(by_id2[item_id].get("members", False)),
             "buckets5m": series2[item_id], "buckets1h": series_1h2[item_id]}
            for item_id in series2
        ],
        "want": want2,
    })

    # -- case 3: not enough history -----------------------------------
    tiny_item = 555
    tiny_source = all_series[tiny_item]
    tiny_buckets = [b for b in tiny_source if b["timestamp"] < tiny_source[0]["timestamp"] + 3600]
    series3 = {tiny_item: tiny_buckets}
    series_1h3 = {tiny_item: _aggregate_1h(tiny_buckets)}
    by_id3 = {tiny_item: by_id_full[tiny_item]}
    cfg3 = Config()
    want3 = run_case(series3, series_1h3, by_id3, cfg3)
    cases.append({
        "name": "not_enough_history",
        "cfg": cfg_dict(cfg3),
        "end_ts": None,
        "trace": False,
        "items": [
            {"id": tiny_item, "name": by_id3[tiny_item]["name"], "limit": by_id3[tiny_item]["limit"],
             "members": bool(by_id3[tiny_item].get("members", False)),
             "buckets5m": tiny_buckets, "buckets1h": series_1h3[tiny_item]}
        ],
        "want": want3,
    })

    # -- case 4: enough span, but no item ever clears evaluate() --------
    # Absurdly high min_profit_per_slot means every cycle's candidate list
    # is empty, so no cycle ever chooses a trade -> "No cycles produced
    # any trades."
    cfg4 = Config(min_profit_per_slot=10**15, sell_window_hours=4.0)
    want4 = run_case(series, series_1h, by_id, cfg4, end_ts=end_ts1)
    cases.append({
        "name": "no_cycles_produced",
        "cfg": cfg_dict(cfg4),
        "end_ts": end_ts1,
        "trace": False,
        "items": [
            {"id": item_id, "name": by_id[item_id]["name"], "limit": by_id[item_id]["limit"],
             "members": bool(by_id[item_id].get("members", False)),
             "buckets5m": series[item_id], "buckets1h": series_1h[item_id]}
            for item_id in series
        ],
        "want": want4,
    })

    with open(os.path.join(HERE, "replay_core_parity.json"), "w") as f:
        json.dump(cases, f)
    print("wrote replay_core_parity.json:", len(cases), "cases")
    for c in cases:
        print(" ", c["name"], "->", {k: v for k, v in c["want"].items() if k != "trace"})


if __name__ == "__main__":
    gen_aggregate_1h()
    gen_apply_pnl()
    gen_replay_core()
