"""Generates parity fixtures for internal/series from flip/series.py.

Run with:
    cd /Users/zach/Code/osrs-trader/.claude/worktrees/go-migration
    uv run python internal/series/testdata/gen_fixtures.py

Regenerate whenever flip/series.py's numeric behaviour changes on purpose.
Each fixture is a JSON list of {"name": ..., "input": ..., "output": ...}
cases. NaN is encoded as JSON `null` in both inputs and outputs (Python's
default json.dumps would emit a bare `NaN` token, which is not valid JSON) so
the Go reader can treat null uniformly as math.NaN().
"""
import json
import math
import os
import sys

REPO = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))
sys.path.insert(0, REPO)

import numpy as np  # noqa: E402

from flip.series import MarketSeries, Side, _hampel_side, _vwap_hour, HAMPEL_WINDOW, HAMPEL_K  # noqa: E402

WIKI_TS_DIR = os.path.join(REPO, "conformance", "testdata", "wiki", "timeseries")
OUT_DIR = os.path.dirname(__file__)


def clean_num(x):
    """None/NaN -> None (JSON null); everything else -> float."""
    if x is None:
        return None
    try:
        f = float(x)
    except (TypeError, ValueError):
        return None
    if math.isnan(f):
        return None
    return f


def arr(a):
    return [clean_num(x) for x in np.asarray(a).tolist()]


def series_to_dict(s: MarketSeries) -> dict:
    return {
        "start": s.start,
        "bucket_s": s.bucket_s,
        "bid": arr(s.bid),
        "ask": arr(s.ask),
        "bid_vol": arr(s.bid_vol),
        "ask_vol": arr(s.ask_vol),
    }


def load_wiki_rows(item_id: str) -> list[dict]:
    path = os.path.join(WIKI_TS_DIR, f"{item_id}-5m.json")
    with open(path) as f:
        return json.load(f)["data"]


# ---------------------------------------------------------------------------
# from_api
# ---------------------------------------------------------------------------

def gen_from_api():
    cases = []

    # Dense-ish real item.
    for item_id, label in [("563", "dense"), ("1755", "many_nulls"), ("1079", "some_nulls")]:
        rows = load_wiki_rows(item_id)
        s = MarketSeries.from_api(rows, 300)
        cases.append({"name": f"real_{item_id}_{label}", "input": {"buckets": rows, "bucket_s": 300},
                       "output": series_to_dict(s)})

    # Interior gap: drop a chunk of rows from the middle.
    rows = load_wiki_rows("563")
    gapped = rows[:20] + rows[30:]
    s = MarketSeries.from_api(gapped, 300)
    cases.append({"name": "interior_gap", "input": {"buckets": gapped, "bucket_s": 300},
                   "output": series_to_dict(s)})

    # Rows out of order (sortedness must not matter for output).
    rows2 = load_wiki_rows("562")[:15]
    shuffled = rows2[::-1]
    s = MarketSeries.from_api(shuffled, 300)
    cases.append({"name": "out_of_order_rows", "input": {"buckets": shuffled, "bucket_s": 300},
                   "output": series_to_dict(s)})

    # Empty input.
    s = MarketSeries.from_api([], 300)
    cases.append({"name": "empty", "input": {"buckets": [], "bucket_s": 300},
                   "output": series_to_dict(s)})

    # Single row.
    one = load_wiki_rows("563")[:1]
    s = MarketSeries.from_api(one, 300)
    cases.append({"name": "single_row", "input": {"buckets": one, "bucket_s": 300},
                   "output": series_to_dict(s)})

    # Synthetic rows exercising null price on one side only, and volume-but-no-price
    # edge cases (should never happen from the real API, but the code path exists).
    synth = [
        {"timestamp": 1000, "avgLowPrice": 100, "avgHighPrice": None, "lowPriceVolume": 5, "highPriceVolume": 0},
        {"timestamp": 1300, "avgLowPrice": None, "avgHighPrice": 120, "lowPriceVolume": 0, "highPriceVolume": 3},
        {"timestamp": 1600, "avgLowPrice": 101, "avgHighPrice": 121, "lowPriceVolume": 2, "highPriceVolume": 2},
        # missing volume keys entirely -> "or 0" path
        {"timestamp": 1900, "avgLowPrice": 102, "avgHighPrice": 122},
    ]
    s = MarketSeries.from_api(synth, 300)
    cases.append({"name": "synthetic_null_sides", "input": {"buckets": synth, "bucket_s": 300},
                   "output": series_to_dict(s)})

    with open(os.path.join(OUT_DIR, "from_api.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# from_db
# ---------------------------------------------------------------------------

def gen_from_db():
    cases = []
    rows = load_wiki_rows("563")
    start = rows[0]["timestamp"]
    end = rows[-1]["timestamp"]

    s = MarketSeries.from_db(rows, start, end, 300)
    cases.append({"name": "aligned_bounds", "input": {"rows": rows, "start": start, "end": end, "bucket_s": 300},
                   "output": series_to_dict(s)})

    # Unaligned start/end (not multiples of bucket_s) -> must floor.
    s2 = MarketSeries.from_db(rows, start + 137, end - 59, 300)
    cases.append({"name": "unaligned_bounds",
                   "input": {"rows": rows, "start": start + 137, "end": end - 59, "bucket_s": 300},
                   "output": series_to_dict(s2)})

    # end < start -> empty series at start.
    s3 = MarketSeries.from_db(rows, end, start, 300)
    cases.append({"name": "end_before_start",
                   "input": {"rows": rows, "start": end, "end": start, "bucket_s": 300},
                   "output": series_to_dict(s3)})

    # Bounds wider than the row data (leading/trailing all-NaN buckets).
    s4 = MarketSeries.from_db(rows, start - 1500, end + 1500, 300)
    cases.append({"name": "bounds_wider_than_rows",
                   "input": {"rows": rows, "start": start - 1500, "end": end + 1500, "bucket_s": 300},
                   "output": series_to_dict(s4)})

    with open(os.path.join(OUT_DIR, "from_db.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# clean() / hampel
# ---------------------------------------------------------------------------

def gen_clean():
    cases = []

    def add(name, bid, ask, bid_vol=None, ask_vol=None, start=0, bucket_s=300):
        bid = np.array(bid, dtype=float)
        ask = np.array(ask, dtype=float)
        n = len(bid)
        bid_vol = np.array(bid_vol, dtype=float) if bid_vol is not None else np.ones(n)
        ask_vol = np.array(ask_vol, dtype=float) if ask_vol is not None else np.ones(n)
        s = MarketSeries(start, bucket_s, bid, ask, bid_vol, ask_vol)
        cleaned = s.clean()
        cases.append({
            "name": name,
            "input": series_to_dict(s),
            "output": series_to_dict(cleaned),
        })

    # Dense real item.
    for item_id, label in [("563", "dense_real"), ("1755", "sparse_real_many_nulls"),
                            ("1079", "sparse_real_some_nulls")]:
        rows = load_wiki_rows(item_id)
        s = MarketSeries.from_api(rows, 300)
        cleaned = s.clean()
        cases.append({"name": f"clean_{label}", "input": series_to_dict(s), "output": series_to_dict(cleaned)})

    # Obvious price spike in an otherwise flat series.
    flat = [100.0] * 30
    flat_spike = flat.copy()
    flat_spike[15] = 500.0
    add("obvious_spike", flat_spike, flat)

    # MAD == 0 case: a window of identical values with one point equal to
    # the median (survives) and immediately adjacent windows where MAD is
    # still 0 but the point differs (must be rejected by the == med branch).
    mad_zero = [50.0] * 40
    mad_zero[20] = 50.0  # equals median -> keeps even though mad==0
    mad_zero[21] = 55.0  # differs from median with mad==0 -> must be rejected
    add("mad_zero_boundary", mad_zero, [50.0] * 40)

    # Series shorter than the Hampel window (12): window larger than data.
    short = [10.0, 12.0, 400.0, 11.0, 9.0]
    add("shorter_than_window", short, [10.0, 12.0, 13.0, 11.0, 9.0])

    # All-NaN side.
    add("all_nan_bid", [float("nan")] * 20, [10.0] * 20)

    # Series with interior NaN gaps mixed with a spike among observed points
    # (NaN buckets must not participate in the rolling window).
    with_gaps = [10.0, 11.0, float("nan"), float("nan"), 9.0, 200.0, 10.0, 11.0,
                 float("nan"), 12.0, 9.0, 10.0, 11.0, 10.0, float("nan"), 9.0]
    add("interior_nan_gaps_with_spike", with_gaps, [10.0] * len(with_gaps))

    # Even-length observed window boundary (exercise numpy median averaging
    # the two middle elements) — 12 is even so most windows are even-sized;
    # add an explicit small even run to be sure.
    even_run = [1.0, 2.0, 3.0, 4.0, 100.0, 6.0, 7.0, 8.0]
    add("even_window_median", even_run, [1.0] * len(even_run))

    # Single observed point.
    add("single_point", [42.0], [42.0])

    with open(os.path.join(OUT_DIR, "clean.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# slice()
# ---------------------------------------------------------------------------

def gen_slice():
    cases = []
    rows = load_wiki_rows("563")
    s = MarketSeries.from_api(rows, 300)

    variants = [
        ("middle", s.start + 20 * 300, s.start + 60 * 300),
        ("exact_bucket_bounds", s.start + 10 * 300, s.start + 10 * 300),
        ("before_start", s.start - 10000, s.start + 10 * 300),
        ("after_end", s.start + (len(s) - 5) * 300, s.end + 10000),
        ("entirely_before", s.start - 10000, s.start - 5000),
        ("entirely_after", s.end + 5000, s.end + 10000),
        ("unaligned_bounds", s.start + 20 * 300 + 137, s.start + 60 * 300 - 59),
        ("whole_series", s.start - 1, s.end + 1),
    ]
    for name, t0, t1 in variants:
        sub = s.slice(t0, t1)
        cases.append({
            "name": name,
            "input": {"series": series_to_dict(s), "t0": t0, "t1": t1},
            "output": series_to_dict(sub),
        })

    # Slice of an empty series.
    empty = MarketSeries.from_api([], 300)
    sub = empty.slice(0, 100)
    cases.append({"name": "slice_empty_series", "input": {"series": series_to_dict(empty), "t0": 0, "t1": 100},
                   "output": series_to_dict(sub)})

    with open(os.path.join(OUT_DIR, "slice.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# to_1h()
# ---------------------------------------------------------------------------

def gen_to_1h():
    cases = []
    for item_id, label in [("563", "dense"), ("1755", "many_nulls"), ("1079", "some_nulls")]:
        rows = load_wiki_rows(item_id)
        s = MarketSeries.from_api(rows, 300)
        hourly = s.to_1h()
        cases.append({"name": f"to_1h_{label}", "input": series_to_dict(s), "output": series_to_dict(hourly)})

    # Already-1h series -> identity.
    rows = load_wiki_rows("563")
    s = MarketSeries.from_api(rows, 300)
    hourly = s.to_1h()
    hourly_again = hourly.to_1h()
    cases.append({"name": "identity_already_1h", "input": series_to_dict(hourly),
                  "output": series_to_dict(hourly_again)})

    # Empty series.
    empty = MarketSeries.from_api([], 300)
    cases.append({"name": "to_1h_empty", "input": series_to_dict(empty), "output": series_to_dict(empty.to_1h())})

    # Hour with a priced bucket but zero volume on one bucket, and total hour
    # volume == 0 on a side -> exercises the "mean" fallback in _vwap_hour.
    start = 0
    bid = [np.nan] * 12
    ask = [np.nan] * 12
    bid_vol = [0.0] * 12
    ask_vol = [0.0] * 12
    # hour 0 buckets 0..11 (3600/300=12): give two priced-but-zero-volume bid buckets
    bid[2] = 10.0
    bid[5] = 20.0
    ask[3] = 15.0
    ask_vol[3] = 4.0  # ask has real volume -> normal VWAP path
    s = MarketSeries(start, 300, np.array(bid), np.array(ask), np.array(bid_vol), np.array(ask_vol))
    cases.append({"name": "zero_volume_hour_mean_fallback", "input": series_to_dict(s),
                  "output": series_to_dict(s.to_1h())})

    with open(os.path.join(OUT_DIR, "to_1h.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# derived views: mid, coverage, recency_weights, index_of, end, len
# ---------------------------------------------------------------------------

def gen_derived():
    cases = []
    rows = load_wiki_rows("1079")
    s = MarketSeries.from_api(rows, 300)

    entry = {
        "name": "derived_basic",
        "input": series_to_dict(s),
        "output": {
            "len": len(s),
            "end": s.end,
            "mid": arr(s.mid()),
            "coverage_bid": s.coverage(Side.BID),
            "coverage_ask": s.coverage(Side.ASK),
            "index_of": [
                {"ts": s.start - 100, "index": s.index_of(s.start - 100)},
                {"ts": s.start, "index": s.index_of(s.start)},
                {"ts": s.start + 5.5 * 300, "index": s.index_of(s.start + 5.5 * 300)},
                {"ts": s.end, "index": s.index_of(s.end)},
                {"ts": s.end + 1000, "index": s.index_of(s.end + 1000)},
            ],
            "recency_weights": {
                "half_life_24_now_end": arr(s.recency_weights(24.0, float(s.end))),
                "half_life_zero_uniform": arr(s.recency_weights(0.0, float(s.end))),
                "half_life_neg_uniform": arr(s.recency_weights(-5.0, float(s.end))),
                "half_life_1_now_plus_10h": arr(s.recency_weights(1.0, float(s.end) + 36000.0)),
            },
            "ts": arr(s.ts()),
        },
    }
    cases.append(entry)

    empty = MarketSeries.from_api([], 300)
    cases.append({
        "name": "derived_empty",
        "input": series_to_dict(empty),
        "output": {
            "len": len(empty),
            "end": None,  # meaningless for len 0 per docstring; Go test should not check this
            "coverage_bid": empty.coverage(Side.BID),
            "coverage_ask": empty.coverage(Side.ASK),
        },
    })

    with open(os.path.join(OUT_DIR, "derived.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# constants (belt-and-suspenders: make sure the ported constants match)
# ---------------------------------------------------------------------------

def gen_constants():
    from flip.series import HAMPEL_WINDOW, HAMPEL_K, MAD_SCALE
    with open(os.path.join(OUT_DIR, "constants.json"), "w") as f:
        json.dump({"HAMPEL_WINDOW": HAMPEL_WINDOW, "HAMPEL_K": HAMPEL_K, "MAD_SCALE": MAD_SCALE}, f, indent=2)


if __name__ == "__main__":
    gen_from_api()
    gen_from_db()
    gen_clean()
    gen_slice()
    gen_to_1h()
    gen_derived()
    gen_constants()
    print("wrote fixtures to", OUT_DIR)
