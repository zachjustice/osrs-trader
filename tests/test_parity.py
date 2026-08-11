"""CRITICAL cross-check (Phase 1 gate): the new dense-grid estimators must
reproduce main's sparse-observed estimators to ~1e-9.

Phase 4 deleted the pre-rewrite model/pipeline modules, so this reference is
now FROZEN LITERAL expected values rather than a live call into their
functions. The values below were captured (see the module docstring history
for the exact mechanism: build a MarketSeries, extract the observed (non-NaN,
vol>=1) buckets from that SAME series, compute
``decay_weights(ts, now, half_life=window_length_h)``, call the pre-rewrite
module's actual ``round_trip_fraction`` / ``window_touch_fraction`` / hold
with those) while those modules were still importable, immediately before
Phase 4 deleted them. This keeps guarding the estimator regression
(``touch_within``/``round_trip`` vs that sparse-observed reference) to the
original ~1e-9 tolerance without importing a deleted module.

Covers a dense item (Fire rune 554) and a thin item (Mind shield 9731) at both
5m and 1h granularity. Skips gracefully if the frozen snapshot is absent
(single-user repo, no CI) -- the quantile *levels* are still derived live from
the snapshot's series (deterministic on the frozen data), only the reference
p/n_eff/hold/n values are frozen literals.
"""

from __future__ import annotations

from pathlib import Path

import numpy as np
import pytest

from flip import estimators as est
from flip.series import MarketSeries, Side

SNAPSHOT = Path("data/snapshots/rewrite-baseline.db")
FIRE_RUNE = 554      # dense
MIND_SHIELD = 9731   # thin
BUCKET_5M = 300
BUCKET_1H = 3600
TOL = 1e-9


def _load_rows(item_id: int) -> list[dict]:
    import sqlite3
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


def _series_5m(rows: list[dict]) -> MarketSeries:
    # Per-item grid bounded by the item's OWN first/last observed ts.
    return MarketSeries.from_db(rows, rows[0]["timestamp"], rows[-1]["timestamp"],
                               BUCKET_5M)


# ---------------------------------------------------------------------------
# touch_within  ==  window_touch_fraction (frozen reference)
# ---------------------------------------------------------------------------

# Keyed by (item_id, gran, side, q) -> (p, n_eff), captured from the
# pre-rewrite window_touch_fraction + overlap_capped_n_eff on the SAME
# series/levels while that module was still importable. gran in {"5m", "1h"}.
_TOUCH_REF = {
    (554, "5m", "bid", 0.1): (0.9999973026016953, 138.50113067801948),
    (554, "5m", "bid", 0.3): (0.9999973026016953, 138.50113067801948),
    (554, "5m", "bid", 0.5): (0.9999973026016953, 138.50113067801948),
    (554, "5m", "bid", 0.7): (0.9999973026016953, 138.50113067801948),
    (554, "5m", "bid", 0.9): (0.9999973026016953, 138.50113067801948),
    (554, "5m", "ask", 0.1): (0.9999973026016953, 138.50113067801948),
    (554, "5m", "ask", 0.3): (0.9956264971770133, 138.50113067801948),
    (554, "5m", "ask", 0.5): (0.9956264971770133, 138.50113067801948),
    (554, "5m", "ask", 0.7): (0.9956264971770133, 138.50113067801948),
    (554, "5m", "ask", 0.9): (0.9956264971770133, 138.50113067801948),
    (554, "1h", "bid", 0.1): (0.9984939347408152, 23.097559414033597),
    (554, "1h", "bid", 0.3): (0.9984939347408152, 23.097559414033597),
    (554, "1h", "bid", 0.5): (0.9984939347408152, 23.097559414033597),
    (554, "1h", "bid", 0.7): (0.9984939347408152, 23.097559414033597),
    (554, "1h", "bid", 0.9): (0.9984939347408152, 23.097559414033597),
    (554, "1h", "ask", 0.1): (0.9782623203840752, 23.097559414033597),
    (554, "1h", "ask", 0.3): (0.9782623203840749, 23.097559414033597),
    (554, "1h", "ask", 0.5): (0.9782623203840746, 23.097559414033597),
    (554, "1h", "ask", 0.7): (0.7553509452351285, 23.097559414033597),
    (554, "1h", "ask", 0.9): (0.007812500000000375, 23.097559414033597),
    (9731, "5m", "bid", 0.1): (0.6489285745159178, 138.50113067801942),
    (9731, "5m", "bid", 0.3): (0.9999972235618919, 138.50113067801942),
    (9731, "5m", "bid", 0.5): (0.9999972235618919, 138.50113067801942),
    (9731, "5m", "bid", 0.7): (0.9999972235618919, 138.50113067801942),
    (9731, "5m", "bid", 0.9): (0.9999972235618919, 138.50113067801942),
    (9731, "5m", "ask", 0.1): (0.9999973026016953, 138.50113067801945),
    (9731, "5m", "ask", 0.3): (0.6338260737305169, 138.50113067801945),
    (9731, "5m", "ask", 0.5): (0.6238449354394, 138.50113067801945),
    (9731, "5m", "ask", 0.7): (1.986495466733725e-31, 138.50113067801945),
    (9731, "5m", "ask", 0.9): (2.3291511395445688e-42, 138.50113067801945),
    (9731, "1h", "bid", 0.1): (0.8704575929919188, 23.0975594140336),
    (9731, "1h", "bid", 0.3): (0.9984939347408148, 23.0975594140336),
    (9731, "1h", "bid", 0.5): (0.9984939347408148, 23.0975594140336),
    (9731, "1h", "bid", 0.7): (0.9984939347408152, 23.0975594140336),
    (9731, "1h", "bid", 0.9): (0.9984939347408152, 23.0975594140336),
    (9731, "1h", "ask", 0.1): (0.9984939347408152, 23.0975594140336),
    (9731, "1h", "ask", 0.3): (0.9517699574275016, 23.0975594140336),
    (9731, "1h", "ask", 0.5): (0.7397351484242621, 23.0975594140336),
    (9731, "1h", "ask", 0.7): (4.071526235925132e-17, 23.0975594140336),
    (9731, "1h", "ask", 0.9): (1.2612460153042626e-21, 23.0975594140336),
}


def _check_touch(item_id: int, bucket_s: int):
    rows = _load_rows(item_id)
    s = _series_5m(rows)
    gran = "5m" if bucket_s == BUCKET_5M else "1h"
    if bucket_s == BUCKET_1H:
        s = s.to_1h()
    now = float(s.end)
    max_err = 0.0
    # Levels near the observed quantiles so the estimate isn't trivially 0 or 1.
    for side in ("bid", "ask"):
        raw = s.bid if side == "bid" else s.ask
        obs = raw[~np.isnan(raw)]
        if obs.size == 0:
            continue
        for q in (0.1, 0.3, 0.5, 0.7, 0.9):
            level = float(np.quantile(obs, q))
            window_h = 4.0 if bucket_s == BUCKET_5M else 8.0
            e = est.touch_within(s, Side(side), level, window_h, now)
            p_ref, neff_ref = _TOUCH_REF[(item_id, gran, side, q)]
            max_err = max(max_err, abs(e.p - p_ref), abs(e.n_eff - neff_ref))
    return max_err


class TestTouchParity:
    def test_dense_5m(self):
        assert _check_touch(FIRE_RUNE, BUCKET_5M) < TOL

    def test_dense_1h(self):
        assert _check_touch(FIRE_RUNE, BUCKET_1H) < TOL

    def test_thin_5m(self):
        assert _check_touch(MIND_SHIELD, BUCKET_5M) < TOL

    def test_thin_1h(self):
        assert _check_touch(MIND_SHIELD, BUCKET_1H) < TOL


# ---------------------------------------------------------------------------
# round_trip  ==  round_trip_fraction  (+ hold, + n_eff)  (frozen reference)
# ---------------------------------------------------------------------------

# Keyed by (item_id, gran, qb, qs) -> (p, n, hold, n_eff), captured from the
# pre-rewrite round_trip_fraction / expected_hold_hours / overlap_capped_n_eff
# on the SAME series/levels while that module was still importable.
_ROUND_TRIP_REF = {
    (554, "5m", 0.3, 0.7): (0.9917830025145691, 2020, 0.08333333333333333, 96.7361111111111),
    (554, "5m", 0.5, 0.5): (0.9917830025145691, 2020, 0.08333333333333333, 96.7361111111111),
    (554, "5m", 0.4, 0.6): (0.9917830025145691, 2020, 0.08333333333333333, 96.7361111111111),
    (554, "5m", 0.2, 0.8): (0.9917830025145691, 2020, 0.08333333333333333, 96.7361111111111),
    (554, "1h", 0.3, 0.7): (0.9999999999774107, 154, 1.0, 23.69355396495966),
    (554, "1h", 0.5, 0.5): (0.9999999999774107, 154, 1.0, 23.69355396495966),
    (554, "1h", 0.4, 0.6): (0.9999999999774107, 154, 1.0, 23.69355396495966),
    (554, "1h", 0.2, 0.8): (0.9999999999774107, 154, 1.0, 23.69355396495966),
    (9731, "5m", 0.3, 0.7): (0.0, 132, None, 30.47952057691298),
    (9731, "5m", 0.5, 0.5): (0.8162800862872795, 224, 0.5, 30.47952057691297),
    (9731, "5m", 0.4, 0.6): (0.8162800862872794, 176, 0.5, 30.47952057691298),
    (9731, "5m", 0.2, 0.8): (0.0, 95, None, 29.928250757294485),
    (9731, "1h", 0.3, 0.7): (0.0, 52, None, 24.174870719864302),
    (9731, "1h", 0.5, 0.5): (0.8305871139443024, 93, 6.0, 25.6116311925871),
    (9731, "1h", 0.4, 0.6): (0.5290336384072537, 72, 8.0, 25.61163119195763),
    (9731, "1h", 0.2, 0.8): (0.0, 41, None, 21.14339980325774),
}


def _check_round_trip(item_id: int, bucket_s: int):
    rows = _load_rows(item_id)
    s = _series_5m(rows)
    gran = "5m" if bucket_s == BUCKET_5M else "1h"
    if bucket_s == BUCKET_1H:
        s = s.to_1h()
    now = float(s.end)
    bid_obs = s.bid[~np.isnan(s.bid)]
    ask_obs = s.ask[~np.isnan(s.ask)]
    if bid_obs.size == 0 or ask_obs.size == 0:
        pytest.skip("one side empty on this item/granularity")
    max_err = 0.0
    n_matched = 0
    sell_window_h = 6.0 if bucket_s == BUCKET_5M else 12.0
    for qb, qs in [(0.3, 0.7), (0.5, 0.5), (0.4, 0.6), (0.2, 0.8)]:
        buy = int(np.quantile(bid_obs, qb))
        sell = int(np.quantile(ask_obs, qs))
        rt = est.round_trip(s, buy, sell, buy_window_h=4.0, sell_window_h=sell_window_h, now=now)
        p_ref, n_ref, hold_ref, neff_ref = _ROUND_TRIP_REF[(item_id, gran, qb, qs)]
        assert rt.n_conditioning == n_ref
        max_err = max(max_err, abs(rt.est.p - p_ref), abs(rt.est.n_eff - neff_ref))
        if hold_ref is not None and rt.hold_h is not None:
            max_err = max(max_err, abs(rt.hold_h - hold_ref))
        else:
            assert (rt.hold_h is None) == (hold_ref is None)
        n_matched += 1
    assert n_matched > 0
    return max_err


class TestRoundTripParity:
    def test_dense_5m(self):
        assert _check_round_trip(FIRE_RUNE, BUCKET_5M) < TOL

    def test_dense_1h(self):
        assert _check_round_trip(FIRE_RUNE, BUCKET_1H) < TOL

    def test_thin_5m(self):
        assert _check_round_trip(MIND_SHIELD, BUCKET_5M) < TOL

    def test_thin_1h(self):
        assert _check_round_trip(MIND_SHIELD, BUCKET_1H) < TOL
