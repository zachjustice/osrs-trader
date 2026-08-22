"""Generates parity fixtures for internal/estimators from flip/estimators.py.

Run with:
    cd /Users/zach/Code/osrs-trader/.claude/worktrees/go-migration
    uv run python internal/estimators/testdata/gen_fixtures.py

Regenerate whenever flip/estimators.py's numeric behaviour changes on
purpose. Each fixture is a JSON list of {"name": ..., "input": ...,
"output": ...} cases. NaN is encoded as JSON `null` (Python's default
json.dumps would emit a bare `NaN` token, which is not valid JSON) so the Go
reader can treat null uniformly as math.NaN(). None (Python's Optional)
is also encoded as JSON null; the Go reader distinguishes the two by field
type (a `*float64` for Optional, a NaN-decoding `nf` for a value that is
itself allowed to be NaN).
"""
import json
import math
import os
import sys

REPO = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))
sys.path.insert(0, REPO)

import numpy as np  # noqa: E402

from flip import estimators as est  # noqa: E402
from flip.series import MarketSeries, Side  # noqa: E402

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
    return [clean_num(x) for x in np.asarray(a, dtype=float).tolist()]


def load_wiki_rows(item_id: str) -> list[dict]:
    path = os.path.join(WIKI_TS_DIR, f"{item_id}-5m.json")
    with open(path) as f:
        return json.load(f)["data"]


def build_series(item_id: str, bucket_s: int = 300) -> MarketSeries:
    rows = load_wiki_rows(item_id)
    return MarketSeries.from_api(rows, bucket_s)


def series_to_dict(s: MarketSeries) -> dict:
    return {
        "start": s.start,
        "bucket_s": s.bucket_s,
        "bid": arr(s.bid),
        "ask": arr(s.ask),
        "bid_vol": arr(s.bid_vol),
        "ask_vol": arr(s.ask_vol),
    }


def side_str(side: Side) -> str:
    return "bid" if side is Side.BID else "ask"


# ---------------------------------------------------------------------------
# hampel_mask
# ---------------------------------------------------------------------------

def gen_hampel_mask():
    cases = []

    def add(name, values, window=12, k=3.0):
        v = np.array(values, dtype=float)
        mask = est.hampel_mask(v, window=window, k=k)
        cases.append({
            "name": name,
            "input": {"values": arr(v), "window": window, "k": k},
            "output": mask.tolist(),
        })

    add("flat_with_spike", [100.0] * 15 + [500.0] + [100.0] * 14)
    add("mad_zero_boundary", [50.0] * 20 + [55.0] + [50.0] * 19)
    add("empty", [])
    add("single", [42.0])
    add("shorter_than_window", [10.0, 12.0, 400.0, 11.0, 9.0])
    add("custom_window_k", [1.0, 2.0, 3.0, 100.0, 4.0, 5.0, 6.0, 7.0], window=4, k=2.0)

    rows = load_wiki_rows("21003")  # spiky-ish real item
    prices = [r.get("avgHighPrice") for r in rows if r.get("avgHighPrice") is not None]
    add("real_21003_ask", prices[:80])

    with open(os.path.join(OUT_DIR, "hampel_mask.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# vw_quantile
# ---------------------------------------------------------------------------

def gen_vw_quantile():
    cases = []

    def add(name, prices, weights, q):
        p = np.array(prices, dtype=float)
        w = np.array(weights, dtype=float)
        out = est.vw_quantile(p, w, q)
        cases.append({"name": name, "input": {"prices": arr(p), "weights": arr(w), "q": q}, "output": out})

    add("median_simple", [10, 20, 30, 40, 50], [1, 1, 1, 1, 1], 0.5)
    add("q_low", [10, 20, 30, 40, 50], [1, 1, 1, 1, 1], 0.05)
    add("q_high", [10, 20, 30, 40, 50], [1, 1, 1, 1, 1], 0.999)
    add("skewed_weights", [10, 20, 30], [1, 100, 1], 0.5)
    add("single_element", [42], [7], 0.5)
    add("unsorted_input", [30, 10, 50, 20, 40], [1, 1, 1, 1, 1], 0.5)
    add("duplicate_prices_stable_order", [10, 10, 10, 20, 20], [1, 2, 3, 4, 5], 0.4)
    add("q_zero", [10, 20, 30], [1, 1, 1], 0.0)
    add("q_one", [10, 20, 30], [1, 1, 1], 1.0)

    with open(os.path.join(OUT_DIR, "vw_quantile.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# ou_half_life
# ---------------------------------------------------------------------------

def gen_ou_half_life():
    cases = []

    def add(name, mid, bucket_hours=(5.0 / 60.0)):
        m = np.array(mid, dtype=float)
        out = est.ou_half_life(m, bucket_hours)
        cases.append({
            "name": name,
            "input": {"mid": arr(m), "bucket_hours": bucket_hours},
            "output": (None if out is None else out),
        })

    # Too short.
    add("too_short_len_11", list(range(11)))
    add("exactly_12_flat", [100.0] * 12)

    # Synthetic mean-reverting OU process -> should yield a real half-life.
    rng = np.random.default_rng(42)
    theta, mu, sigma, dt = 0.3, 100.0, 1.0, 1.0
    p = [mu]
    for _ in range(199):
        p.append(p[-1] + theta * (mu - p[-1]) * dt + sigma * rng.standard_normal())
    add("synthetic_mean_reverting", p, bucket_hours=1.0)

    # Pure random walk (beta ~ 0, likely rejected as >= 0 or degenerate).
    rng2 = np.random.default_rng(7)
    rw = np.cumsum(rng2.standard_normal(100)) + 100.0
    add("random_walk_likely_rejected", rw.tolist(), bucket_hours=1.0)

    # Explosive (beta <= -1): construct p_lag/dp with beta way below -1.
    # dp_t = -1.5 * p_lag_t + noise -> oscillating explosive series.
    p2 = [100.0]
    for _ in range(30):
        p2.append(p2[-1] - 1.5 * (p2[-1] - 100.0) + 0.01)
    add("explosive_beta_le_neg1", p2, bucket_hours=1.0)

    # Real cleaned mid series.
    s = build_series("563")
    mid = s.clean().mid()
    valid = mid[~np.isnan(mid)]
    add("real_563_cleaned_mid", valid[:150].tolist(), bucket_hours=(300.0 / 3600.0))

    with open(os.path.join(OUT_DIR, "ou_half_life.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# effective_sample_size / wilson_lower_bound
# ---------------------------------------------------------------------------

def gen_ess_wilson():
    cases = []

    def add_ess(name, weights):
        w = None if weights is None else np.array(weights, dtype=float)
        out = est.effective_sample_size(w)
        cases.append({"name": name, "input": {"weights": (None if w is None else arr(w))}, "output": out})

    add_ess("none", None)
    add_ess("empty", [])
    add_ess("uniform_5", [1.0] * 5)
    add_ess("one_dominant", [100.0, 0.01, 0.01, 0.01])
    add_ess("all_zero", [0.0, 0.0, 0.0])
    add_ess("mixed_decay", [1.0, 0.5, 0.25, 0.125])

    with open(os.path.join(OUT_DIR, "effective_sample_size.json"), "w") as f:
        json.dump(cases, f, indent=2)

    wcases = []

    def add_w(name, p_hat, n_eff, z=1.0):
        out = est.wilson_lower_bound(p_hat, n_eff, z)
        wcases.append({"name": name, "input": {"p_hat": p_hat, "n_eff": n_eff, "z": z}, "output": out})

    add_w("invariant_lcb_1_5", 1.0, 5.0, 1.0)
    add_w("zero_n_eff", 0.5, 0.0, 1.0)
    add_w("negative_n_eff", 0.5, -3.0, 1.0)
    add_w("p_below_zero_clamped", -0.2, 10.0, 1.0)
    add_w("p_above_one_clamped", 1.3, 10.0, 1.0)
    add_w("p_zero", 0.0, 20.0, 1.0)
    add_w("p_half_large_n", 0.5, 1000.0, 1.0)
    add_w("small_n_small_p", 0.1, 2.0, 1.0)

    with open(os.path.join(OUT_DIR, "wilson_lower_bound.json"), "w") as f:
        json.dump(wcases, f, indent=2)


# ---------------------------------------------------------------------------
# capturable_volume
# ---------------------------------------------------------------------------

def gen_capturable_volume():
    cases = []

    def add(name, prices, vols, level, side):
        p = np.array(prices, dtype=float)
        v = np.array(vols, dtype=float)
        out = est.capturable_volume(p, v, level, side)
        cases.append({
            "name": name,
            "input": {"prices": arr(p), "vols": arr(v), "level": level, "side": side_str(side)},
            "output": out,
        })

    add("bid_some_hit", [90, 100, 110, 95], [10, 20, 30, 5], 100.0, Side.BID)
    add("ask_some_hit", [90, 100, 110, 95], [10, 20, 30, 5], 100.0, Side.ASK)
    add("bid_none_hit", [200, 300], [10, 20], 100.0, Side.BID)
    add("ask_all_hit", [200, 300], [10, 20], 100.0, Side.ASK)
    add("empty", [], [], 100.0, Side.BID)

    rows = load_wiki_rows("563")
    prices = [r["avgLowPrice"] for r in rows if r.get("avgLowPrice") is not None][:100]
    vols = [r.get("lowPriceVolume") or 0 for r in rows if r.get("avgLowPrice") is not None][:100]
    level = float(np.median(prices))
    add("real_563_bid", prices, vols, level, Side.BID)

    with open(os.path.join(OUT_DIR, "capturable_volume.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# theil_sen_drift
# ---------------------------------------------------------------------------

def gen_theil_sen_drift():
    cases = []

    def add(name, mid, times):
        m = np.array(mid, dtype=float)
        t = np.array(times, dtype=float)
        out = est.theil_sen_drift(m, t)
        cases.append({
            "name": name,
            "input": {"mid": arr(m), "times_hours": arr(t)},
            "output": (None if (isinstance(out, float) and math.isnan(out)) else out),
            "output_is_nan": bool(isinstance(out, float) and math.isnan(out)),
        })

    add("too_short_len_7", list(range(7)), list(range(7)))
    add("exactly_8_increasing", [float(i) for i in range(8)], [float(i) for i in range(8)])
    add("flat_series", [100.0] * 10, [float(i) for i in range(10)])
    add("noisy_trend", [100 + 0.5 * i + (1 if i % 2 == 0 else -1) for i in range(20)],
        [float(i) for i in range(20)])
    # Tied x values -> some pairs have dx == 0, must be skipped, not counted as 0 slope.
    tied_x = [0.0, 0.0, 1.0, 1.0, 2.0, 2.0, 3.0, 3.0, 4.0]
    tied_y = [10.0, 10.5, 12.0, 11.8, 14.0, 14.2, 16.0, 15.9, 18.0]
    add("tied_x_values", tied_y, tied_x)
    # NaN in input with len >= 8 -> propagate to NaN.
    with_nan_mid = [100.0, 101.0, float("nan"), 103.0, 104.0, 105.0, 106.0, 107.0]
    add("nan_in_mid_propagates", with_nan_mid, [float(i) for i in range(8)])

    # Real long series — a genuine workout.
    s = build_series("563")
    mid = s.clean().mid()
    ts = s.ts()
    valid = ~np.isnan(mid)
    mid_v = mid[valid]
    hours = (ts[valid] - ts[valid][0]) / 3600.0
    add("real_563_long", mid_v.tolist(), hours.tolist())

    with open(os.path.join(OUT_DIR, "theil_sen_drift.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# _window_buckets (banker's-rounding boundary) and _nan_rolling
# ---------------------------------------------------------------------------

def gen_window_buckets():
    cases = []

    def add(name, window_h, bucket_s):
        out = est._window_buckets(window_h, bucket_s)
        cases.append({"name": name, "input": {"window_h": window_h, "bucket_s": bucket_s}, "output": out})

    # 1.5-bucket boundary at 5m buckets: window_h * 3600/300 = window_h*12.
    # Want raw == 1.5 -> window_h = 1.5/12 = 0.125h.
    add("half_bucket_boundary_rounds_to_even_2", 0.125, 300)  # raw=1.5 -> round-half-even -> 2
    # raw == 2.5 -> window_h = 2.5/12
    add("two_point_five_rounds_to_even_2", 2.5 / 12.0, 300)
    add("three_point_five_rounds_to_even_4", 3.5 / 12.0, 300)
    add("below_one_clamped_to_1", 0.01, 300)
    add("exact_integer_1h_at_5m", 1.0, 300)
    add("exact_integer_1h_at_1h_bucket", 1.0, 3600)
    add("zero_clamped_to_1", 0.0, 300)

    with open(os.path.join(OUT_DIR, "window_buckets.json"), "w") as f:
        json.dump(cases, f, indent=2)


def gen_nan_rolling():
    cases = []

    def add(name, a, w, kind):
        arr_in = np.array(a, dtype=float)
        out = est._nan_rolling(arr_in, w, kind)
        cases.append({"name": name, "input": {"a": arr(arr_in), "w": w, "kind": kind}, "output": arr(out)})

    add("simple_min", [10, 9, 8, 7, 6, 5], 2, "min")
    add("simple_max", [10, 9, 8, 7, 6, 5], 2, "max")
    add("all_nan_window", [1.0, float("nan"), float("nan"), float("nan"), 5.0], 3, "min")
    add("partial_nan_window", [1.0, float("nan"), 3.0, float("nan"), 5.0, 2.0], 2, "min")
    add("w_equals_len_minus_1", [1.0, 2.0, 3.0], 2, "max")
    add("w_ge_len_empty_result", [1.0, 2.0], 3, "min")
    add("all_nan_input", [float("nan")] * 6, 2, "max")

    with open(os.path.join(OUT_DIR, "nan_rolling.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# touch_within
# ---------------------------------------------------------------------------

def gen_touch_within():
    cases = []

    def add(name, s: MarketSeries, side, level, window_h, now):
        out = est.touch_within(s, side, level, window_h, now)
        cases.append({
            "name": name,
            "input": {"series": series_to_dict(s), "side": side_str(side), "level": level,
                      "window_h": window_h, "now": now},
            "output": {"p": out.p, "n_eff": out.n_eff},
        })

    for item_id, label in [("563", "dense"), ("1755", "sparse"), ("1079", "some_nulls")]:
        s = build_series(item_id)
        mid = s.mid()
        level = float(np.nanmedian(mid))
        now = float(s.start + (len(s) - 1) * s.bucket_s)
        add(f"{label}_bid_at_median", s, Side.BID, level, 1.0, now)
        add(f"{label}_ask_at_median", s, Side.ASK, level, 1.0, now)
        add(f"{label}_bid_generous_window", s, Side.BID, level * 1.05, 4.0, now)
        add(f"{label}_ask_tight_never", s, Side.ASK, level * 100.0, 1.0, now)

    # n <= w guard: tiny series with a huge window.
    tiny_rows = load_wiki_rows("563")[:3]
    s_tiny = MarketSeries.from_api(tiny_rows, 300)
    add("tiny_series_window_exceeds_n", s_tiny, Side.BID, 100.0, 100.0, float(s_tiny.end))

    with open(os.path.join(OUT_DIR, "touch_within.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# round_trip
# ---------------------------------------------------------------------------

def gen_round_trip():
    cases = []

    def add(name, s: MarketSeries, buy, sell, buy_window_h, sell_window_h, now):
        rt = est.round_trip(s, buy, sell, buy_window_h=buy_window_h, sell_window_h=sell_window_h, now=now)
        cases.append({
            "name": name,
            "input": {"series": series_to_dict(s), "buy": buy, "sell": sell,
                      "buy_window_h": buy_window_h, "sell_window_h": sell_window_h, "now": now},
            "output": {"p": rt.est.p, "n_eff": rt.est.n_eff, "hold_h": rt.hold_h,
                      "n_conditioning": rt.n_conditioning},
        })

    for item_id, label in [("563", "dense"), ("1755", "sparse")]:
        s = build_series(item_id)
        bid_med = float(np.nanmedian(s.bid))
        ask_med = float(np.nanmedian(s.ask))
        now = float(s.end)
        add(f"{label}_realistic_spread", s, int(bid_med), int(ask_med), 1.0, 2.0, now)
        add(f"{label}_wide_spread_rare", s, int(bid_med), int(ask_med * 1.5), 1.0, 1.0, now)
        add(f"{label}_now_mid_series", s, int(bid_med), int(ask_med), 1.0, 2.0,
            float(s.start + (len(s) // 2) * s.bucket_s))

    empty = MarketSeries.from_api([], 300)
    add("empty_series", empty, 100, 110, 1.0, 1.0, 0.0)

    with open(os.path.join(OUT_DIR, "round_trip.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# simulate_flip
# ---------------------------------------------------------------------------

def gen_simulate_flip():
    cases = []

    def add(name, s: MarketSeries, buy, sell, t0, buy_window_h, sell_window_h, qty=None,
            participation=est.REPLAY_FILL_RATE):
        out = est.simulate_flip(s, buy, sell, t0, buy_window_h=buy_window_h, sell_window_h=sell_window_h,
                                qty=qty, participation=participation)
        cases.append({
            "name": name,
            "input": {"series": series_to_dict(s), "buy": buy, "sell": sell, "t0": t0,
                      "buy_window_h": buy_window_h, "sell_window_h": sell_window_h,
                      "qty": qty, "participation": participation},
            "output": {
                "buy_touch_ts": out.buy_touch_ts,
                "sell_touch_ts": out.sell_touch_ts,
                "hold_h": out.hold_h,
                "censored": out.censored,
                "n_present": out.n_present,
                "n_expected": out.n_expected,
                "bought": out.bought,
                "sold": out.sold,
                "exit_bid": out.exit_bid,
            },
        })

    for item_id, label in [("563", "dense"), ("1755", "sparse")]:
        s = build_series(item_id)
        bid_med = float(np.nanmedian(s.bid))
        ask_med = float(np.nanmedian(s.ask))
        t0 = float(s.start)
        add(f"{label}_touch_only_fills", s, int(bid_med * 1.1), int(ask_med * 0.9), t0, 2.0, 2.0)
        add(f"{label}_touch_only_never_buys", s, int(bid_med * 0.01), int(ask_med), t0, 2.0, 2.0)
        add(f"{label}_qty_fill_small", s, int(bid_med * 1.1), int(ask_med * 0.9), t0, 2.0, 2.0, qty=50)
        add(f"{label}_qty_fill_large", s, int(bid_med * 1.1), int(ask_med * 0.9), t0, 2.0, 2.0, qty=100000)
        add(f"{label}_t0_late_censored", s, int(bid_med * 1.1), int(ask_med * 0.9),
            float(s.end - 2 * s.bucket_s), 2.0, 2.0)
        add(f"{label}_custom_participation", s, int(bid_med * 1.1), int(ask_med * 0.9), t0, 2.0, 2.0,
            qty=200, participation=0.25)

    empty = MarketSeries.from_api([], 300)
    add("empty_series", empty, 100, 110, 0.0, 1.0, 1.0)

    with open(os.path.join(OUT_DIR, "simulate_flip.json"), "w") as f:
        json.dump(cases, f, indent=2)


# ---------------------------------------------------------------------------
# constants
# ---------------------------------------------------------------------------

def gen_constants():
    with open(os.path.join(OUT_DIR, "constants.json"), "w") as f:
        json.dump({
            "QUEUE_SHARE": est.QUEUE_SHARE,
            "REPLAY_FILL_RATE": est.REPLAY_FILL_RATE,
            "WILSON_Z": est.WILSON_Z,
            "MAD_SCALE": est.MAD_SCALE,
        }, f, indent=2)


if __name__ == "__main__":
    gen_hampel_mask()
    gen_vw_quantile()
    gen_ou_half_life()
    gen_ess_wilson()
    gen_capturable_volume()
    gen_theil_sen_drift()
    gen_window_buckets()
    gen_nan_rolling()
    gen_touch_within()
    gen_round_trip()
    gen_simulate_flip()
    gen_constants()
    print("wrote fixtures to", OUT_DIR)
