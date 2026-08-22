"""Generates internal/grade/testdata fixtures from the Python reference
(flip/grade.py), per plans/go-migration.md's parity-fixture recipe.

Run from the repo root:

    uv run python internal/grade/testdata/gen_fixtures.py

Two fixtures come out of this:

1. grade_suggestion_parity.json -- a table of pure grade_suggestion() calls
   (no DB involved: sug dict + series_rows list straight in, the resulting
   GradedSuggestion fields straight out). Covers filled, buy_only, no_fill,
   no_data (empty rows), a sell touch before the buy touch (must NOT count),
   the stored-sell_window_hours override, the NULL sell_window_hours ->
   horizon_hours fallback, and a partial-coverage read.

2. calibration_summary_parity.json -- calibration_summary() over small
   hand-built GradedSuggestion lists (also pure), covering the buy_filled /
   round_trips conditioning splits and the None-when-empty hold medians.

3. parity_journal.db / parity_market.db + grade_all_parity.json -- an
   end-to-end fixture. Real sqlite DBs built via flip.journal.Journal /
   flip.store.MarketStore (so the Go side exercises its own sqlite reads,
   not a hand-decoded JSON blob), covering:
     - run A (semantics=6): one suggestion per status outcome (filled,
       buy_only, no_fill, no_data-via-coverage), all ready to grade.
     - run B (semantics=3): one filled suggestion, ready, under a
       DIFFERENT semantics than run A -- pins that calibration_by_semantics
       keeps them in separate buckets (root CLAUDE.md's "never blended"
       invariant).
     - run C (semantics=6): one suggestion NOT yet ready (still inside its
       horizon+sell_window) -- pins the pending gate.
   grade_all_parity.json captures grade_all(cfg, now=NOW)'s graded rows +
   pending count, and calibration_by_semantics(graded, cfg)'s per-semantics
   summaries, all at a fixed NOW so the fixture is deterministic.
"""

import json
import os
import sys

# Make sure we import the *root* flip package regardless of cwd -- this file
# lives at <root>/internal/grade/testdata/gen_fixtures.py.
ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", "..", ".."))
if ROOT not in sys.path:
    sys.path.insert(0, ROOT)

from flip.config import Config  # noqa: E402
from flip.grade import (  # noqa: E402
    GradedSuggestion,
    calibration_by_semantics,
    calibration_summary,
    grade_all,
    grade_suggestion,
)
from flip.journal import Journal  # noqa: E402
from flip.store import BUCKET_SECONDS, MarketStore  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
RUN_TS = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)


def _sug(**over):
    base = {
        "run_ts": RUN_TS, "item_id": 561, "name": "Nature rune",
        "buy_price": 100, "sell_price": 110, "qty": 1000,
        "net_unit": 7.8, "e_profit": 5000.0, "p_buy": 0.8, "p_sell": 0.7,
        "q": 0.2, "horizon_hours": 1.0,
    }
    base.update(over)
    return base


def _row(offset_buckets, low=None, high=None, low_vol=0, high_vol=0):
    return {
        "timestamp": RUN_TS + offset_buckets * BUCKET_SECONDS,
        "avgLowPrice": low, "avgHighPrice": high,
        "lowPriceVolume": low_vol, "highPriceVolume": high_vol,
    }


def _full_window(builder, n=12):
    return [_row(i, **builder(i)) for i in range(n)]


def _gs_to_dict(g):
    return {
        "status": g.status,
        "buy_touch_ts": g.buy_touch_ts,
        "sell_touch_ts": g.sell_touch_ts,
        "realized_profit": g.realized_profit,
        "coverage": g.coverage,
    }


# ---------------------------------------------------------------------------
# 1. grade_suggestion parity cases
# ---------------------------------------------------------------------------

cfg = Config()
cases = []

# filled: buy touches bucket 2, sell touches bucket 6.
series1 = _full_window(
    lambda i: {"low": 99, "low_vol": 5} if i == 2
    else {"high": 112, "high_vol": 5} if i == 6
    else {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
cases.append({"name": "filled", "sug": _sug(), "series_rows": series1,
              "want": _gs_to_dict(grade_suggestion(_sug(), series1, cfg))})

# buy_only: ask touches sell level only BEFORE the buy fills.
series2 = _full_window(
    lambda i: {"high": 115, "high_vol": 5} if i == 1
    else {"low": 99, "low_vol": 5} if i == 5
    else {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
cases.append({"name": "buy_only_sell_before_buy", "sug": _sug(), "series_rows": series2,
              "want": _gs_to_dict(grade_suggestion(_sug(), series2, cfg))})

# no_fill: bid never touches.
series3 = _full_window(lambda i: {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
cases.append({"name": "no_fill", "sug": _sug(), "series_rows": series3,
              "want": _gs_to_dict(grade_suggestion(_sug(), series3, cfg))})

# no_data: empty series_rows.
cases.append({"name": "no_data_empty_rows", "sug": _sug(), "series_rows": [],
              "want": _gs_to_dict(grade_suggestion(_sug(), [], cfg))})

# stored sell_window_hours overrides horizon_hours.
series4 = []
for i in range(48):
    kw = {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1}
    if i == 2:
        kw = {"low": 99, "low_vol": 5}
    elif i == 30:
        kw = {"high": 112, "high_vol": 5}
    series4.append(_row(i, **kw))
sug4 = _sug(sell_window_hours=4.0)
cases.append({"name": "stored_sell_window_hours", "sug": sug4, "series_rows": series4,
              "want": _gs_to_dict(grade_suggestion(sug4, series4, cfg))})
sug4b = _sug()
cases.append({"name": "null_sell_window_falls_back_to_horizon", "sug": sug4b, "series_rows": series4,
              "want": _gs_to_dict(grade_suggestion(sug4b, series4, cfg))})

# partial coverage: only 2 of 12 buy-window buckets present.
series5 = [_row(i, low=105, high=108, low_vol=1, high_vol=1) for i in (0, 1)]
cases.append({"name": "partial_coverage", "sug": _sug(), "series_rows": series5,
              "want": _gs_to_dict(grade_suggestion(_sug(), series5, cfg))})

with open(os.path.join(HERE, "grade_suggestion_parity.json"), "w") as f:
    json.dump({"bucket_seconds": BUCKET_SECONDS, "cases": cases}, f, indent=2)


# ---------------------------------------------------------------------------
# 2. calibration_summary parity cases (pure, hand-built GradedSuggestion)
# ---------------------------------------------------------------------------

def _g(sug, status, buy_touch_ts=None, sell_touch_ts=None, realized_profit=0.0, coverage=1.0):
    return GradedSuggestion(sug, status, buy_touch_ts, sell_touch_ts, realized_profit, coverage)


def _summ_to_dict(s):
    return {
        "n": s.get("n", 0),
        "no_data": s.get("no_data"),
        "pred_p_buy": s.get("pred_p_buy"),
        "real_p_buy": s.get("real_p_buy"),
        "pred_p_sell": s.get("pred_p_sell"),
        "real_p_sell": s.get("real_p_sell"),
        "expected_profit": s.get("expected_profit"),
        "realized_profit": s.get("realized_profit"),
        "pred_hold_h": s.get("pred_hold_h"),
        "real_hold_h": s.get("real_hold_h"),
    }


cal_cases = []

# Empty.
cal_cases.append({"name": "empty", "want": _summ_to_dict(calibration_summary([]))})

# Mixed statuses: 2 filled, 1 buy_only, 1 no_fill, 1 no_data.
mixed = [
    _g(_sug(item_id=1, p_buy=0.9, p_sell=0.8, e_profit=100.0, expected_hold_h=1.0),
       "filled", RUN_TS, RUN_TS + 600, realized_profit=50.0, coverage=1.0),
    _g(_sug(item_id=2, p_buy=0.7, p_sell=0.6, e_profit=200.0, expected_hold_h=2.0),
       "filled", RUN_TS, RUN_TS + 1800, realized_profit=80.0, coverage=1.0),
    _g(_sug(item_id=3, p_buy=0.5, p_sell=0.5, e_profit=300.0),
       "buy_only", RUN_TS, None, realized_profit=-20.0, coverage=0.9),
    _g(_sug(item_id=4, p_buy=0.3, p_sell=0.3, e_profit=10.0),
       "no_fill", coverage=0.95),
    _g(_sug(item_id=5, p_buy=0.6, p_sell=0.6, e_profit=999.0),
       "no_data", coverage=0.1),
]
cal_cases.append({"name": "mixed_statuses", "want": _summ_to_dict(calibration_summary(mixed))})

# All no_data -> n == 0.
all_no_data = [_g(_sug(item_id=9), "no_data", coverage=0.2)]
cal_cases.append({"name": "all_no_data", "want": _summ_to_dict(calibration_summary(all_no_data))})

# No buy fills at all (real_p_sell must be 0.0, not a division error).
no_buys = [_g(_sug(item_id=10, p_buy=0.5, p_sell=0.5, e_profit=5.0), "no_fill", coverage=1.0)]
cal_cases.append({"name": "no_buy_fills", "want": _summ_to_dict(calibration_summary(no_buys))})

with open(os.path.join(HERE, "calibration_summary_parity.json"), "w") as f:
    json.dump({"cases": cal_cases}, f, indent=2)


# ---------------------------------------------------------------------------
# 3. grade_all / calibration_by_semantics end-to-end fixture (real sqlite)
# ---------------------------------------------------------------------------

journal_path = os.path.join(HERE, "parity_journal.db")
market_path = os.path.join(HERE, "parity_market.db")
for p in (journal_path, market_path):
    if os.path.exists(p):
        os.remove(p)
    for suffix in ("-wal", "-shm"):
        if os.path.exists(p + suffix):
            os.remove(p + suffix)

HORIZON_H, SELL_WINDOW_H = 4.0, 36.0
HORIZON_S, SELL_WIN_S = int(HORIZON_H * 3600), int(SELL_WINDOW_H * 3600)
NOW = RUN_TS + 100 * 3600  # comfortably past run A/B's readiness, before run C's

run_a = RUN_TS
run_b = RUN_TS - 3600  # also ready, distinct run_id
run_c = NOW - 3600  # only 1h elapsed -> pending


def gen_rows(item_id, start, end, bid, ask, skip_every=0):
    rows = {}
    n = 0
    ts = start
    while ts <= end:
        n += 1
        if not (skip_every and n % skip_every != 0):
            rows[ts] = {"avgLowPrice": bid, "avgHighPrice": ask,
                        "lowPriceVolume": 100, "highPriceVolume": 100}
        ts += BUCKET_SECONDS
    return rows


with MarketStore(market_path) as store:
    for ts, row in gen_rows(999, run_a, run_a + HORIZON_S + SELL_WIN_S, 95, 115, 0).items():
        store.insert_window(ts, {"999": row})
    for ts, row in gen_rows(998, run_a, run_a + HORIZON_S + SELL_WIN_S, 90, 50, 0).items():
        store.insert_window(ts, {"998": row})
    for ts, row in gen_rows(997, run_a, run_a + HORIZON_S + SELL_WIN_S, 1000, 1000, 0).items():
        store.insert_window(ts, {"997": row})
    for ts, row in gen_rows(996, run_a, run_a + HORIZON_S + SELL_WIN_S, 95, 115, 3).items():
        store.insert_window(ts, {"996": row})
    for ts, row in gen_rows(995, run_b, run_b + HORIZON_S + SELL_WIN_S, 95, 115, 0).items():
        store.insert_window(ts, {"995": row})
    for ts, row in gen_rows(994, run_c, run_c + HORIZON_S + SELL_WIN_S, 95, 115, 0).items():
        store.insert_window(ts, {"994": row})

with Journal(journal_path) as journal:
    journal.insert_run(run_a, "deadbeef", 6, {"available_gold": 50_000_000})
    journal.insert_run(run_b, "deadbeef", 3, {"available_gold": 50_000_000})
    journal.insert_run(run_c, "deadbeef", 6, {"available_gold": 50_000_000})

    def mk(item_id, name):
        return {
            "item_id": item_id, "name": name, "buy_price": 100, "sell_price": 110,
            "qty": 10, "net_unit": 8.0, "e_profit": 80.0, "p_buy": 0.9, "p_sell": 0.9,
            "q": 0.1, "horizon_hours": HORIZON_H, "sell_window_hours": SELL_WINDOW_H,
        }

    journal.insert_suggestions(run_a, [
        mk(999, "Filled item"), mk(998, "BuyOnly item"),
        mk(997, "NoFill item"), mk(996, "NoData item"),
    ])
    journal.insert_suggestions(run_b, [mk(995, "SemThree item")])
    journal.insert_suggestions(run_c, [mk(994, "Pending item")])

cfg2 = Config(db_path=market_path, journal_path=journal_path)
graded, pending = grade_all(cfg2, now=NOW)
by_sem = calibration_by_semantics(graded, cfg2)

out = {
    "now": NOW,
    "pending_count": len(pending),
    "graded": [
        {
            "run_ts": g.sug["run_ts"], "item_id": g.sug["item_id"], "name": g.sug["name"],
            **_gs_to_dict(g),
        }
        for g in graded
    ],
    "calibration": {
        str(sem): _summ_to_dict(summ) for sem, summ in sorted(by_sem.items())
    },
}
with open(os.path.join(HERE, "grade_all_parity.json"), "w") as f:
    json.dump(out, f, indent=2)

print("wrote", len(cases), "grade_suggestion cases,", len(cal_cases),
      "calibration_summary cases, and grade_all_parity.json +",
      os.path.basename(journal_path), "+", os.path.basename(market_path))
