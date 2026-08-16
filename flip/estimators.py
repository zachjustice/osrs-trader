"""Estimators over a dense ``MarketSeries``: the canonical fill event
(``simulate_flip``) and its vectorized predict-side equivalents
(``touch_within``, ``round_trip``), plus the pure statistics ported verbatim
from the pre-rewrite ``model`` module (deleted in Phase 4).

Rule 2 (plan): there is exactly ONE fill walker — ``simulate_flip``. Grade and
backtest call it directly; the predict estimators are proven equal to it by
brute-force parity tests. No other fill loop may be added.

Rule 3: touches are measured on RAW buckets with volume >= 1 (a trade is a
trade). Cleaning is only for level/dynamics estimation, which happens on a
``.clean()``ed series the caller passes in.

The predict estimators reproduce main's ``window_touch_fraction`` /
``round_trip_fraction`` to ~1e-9 because the dense grid built from an item's
own first/last observed ts is exactly the ``censor_safe_grid`` main lays down,
and the recency weights use the same window-length half-life. The one O(n)
rolling-extreme pass replaces main's per-start Python loops.
"""

from __future__ import annotations

import math
from dataclasses import dataclass

import numpy as np
from numpy.lib.stride_tricks import sliding_window_view
from scipy.stats import theilslopes

from .series import MAD_SCALE, MarketSeries, Side

# --- code constants (were config knobs on main; Rule 4) --------------------

# The old single `PARTICIPATION` knob meant two different things at once — the
# share of a bucket's flow you win when SIZING a live quote, and the fill rate
# the REPLAY (simulate_flip) grants per bucket when scoring history. Change 3
# (2026-08-15) splits them so each can be calibrated on its own axis:
#   * QUEUE_SHARE     — sizing: the share of the volume at your price you win
#                       from other players. Read by evaluate.size_qty. ~0.10-0.20.
#   * REPLAY_FILL_RATE — replay: the per-bucket fill fraction simulate_flip grants
#                       in backtest/grade. Kept at the old 0.10 so the replay's
#                       fill accounting is unchanged by the sizing change.
# Do NOT reuse QUEUE_SHARE inside simulate_flip (that would couple the sizing
# calibration to the replay's fill accounting).
QUEUE_SHARE = 0.15
REPLAY_FILL_RATE = 0.10
WILSON_Z = 1.0  # frozen anti-winner's-curse z (NOT a knob) — matches main
# MAD_SCALE is imported from series.py (single source; used by hampel_mask).


# --- pure stats, ported verbatim from the pre-rewrite model module (Phase 1
# re-exported them; Phase 4 relocated the bodies here and deleted that module) --

def hampel_mask(values: np.ndarray, window: int = 12, k: float = 3.0) -> np.ndarray:
    """Boolean mask of points that survive a centered rolling median/MAD filter.

    A point is rejected if it deviates from the window median by more than
    k * 1.4826 * MAD. With MAD == 0 (flat window), any deviation is rejected.
    """
    n = len(values)
    mask = np.ones(n, dtype=bool)
    if n == 0:
        return mask
    half = max(window // 2, 1)
    for i in range(n):
        lo, hi = max(0, i - half), min(n, i + half + 1)
        win = values[lo:hi]
        med = np.median(win)
        mad = np.median(np.abs(win - med))
        if mad == 0:
            mask[i] = values[i] == med
        else:
            mask[i] = abs(values[i] - med) <= k * MAD_SCALE * mad
    return mask


def vw_quantile(prices: np.ndarray, weights: np.ndarray, q: float) -> float:
    """Volume-weighted empirical quantile: smallest price whose cumulative
    weight fraction reaches q."""
    order = np.argsort(prices, kind="stable")
    p, w = prices[order], weights[order].astype(float)
    cum = np.cumsum(w) / w.sum()
    idx = int(np.searchsorted(cum, q, side="left"))
    return float(p[min(idx, len(p) - 1)])


def ou_half_life(mid: np.ndarray, bucket_hours: float) -> float | None:
    """AR(1)/discrete-OU half-life in hours, or None if not mean-reverting.

    Fits Δp_t = β·p_{t-1} + c by OLS. β >= 0 (or a degenerate fit) → None.
    """
    if len(mid) < 12:
        return None
    p_lag = mid[:-1]
    dp = np.diff(mid)
    x = np.column_stack([p_lag, np.ones_like(p_lag)])
    try:
        (beta, _c), *_ = np.linalg.lstsq(x, dp, rcond=None)
    except np.linalg.LinAlgError:
        return None
    if beta >= 0 or beta <= -1:
        return None
    return -math.log(2) / math.log(1 + beta) * bucket_hours


def effective_sample_size(weights: np.ndarray | None) -> float:
    """Kish effective sample size: (Σw)² / Σw². 0 for an empty/zero set.

    Uniform weights give back n; one dominant weight collapses toward 1. This is
    the count of independent observations the weighted estimate is *worth*."""
    if weights is None:
        return 0.0
    w = np.asarray(weights, dtype=float)
    if len(w) == 0:
        return 0.0
    s1 = float(w.sum())
    s2 = float((w * w).sum())
    if s2 <= 0:
        return 0.0
    return (s1 * s1) / s2


def wilson_lower_bound(p_hat: float, n_eff: float, z: float = 1.0) -> float:
    """Wilson score interval lower bound for a proportion.

    `z` is a fixed constant (1.0), NOT a config knob. `n_eff <= 0 → 0.0`. The
    bound shrinks the point estimate toward 0 by an amount that grows as the
    effective sample size falls — the anti-winner's-curse haircut."""
    if n_eff <= 0:
        return 0.0
    p = min(max(p_hat, 0.0), 1.0)
    z2 = z * z
    denom = 1.0 + z2 / n_eff
    center = p + z2 / (2.0 * n_eff)
    margin = z * math.sqrt(p * (1.0 - p) / n_eff + z2 / (4.0 * n_eff * n_eff))
    return max(0.0, (center - margin) / denom)


def capturable_volume(prices: np.ndarray, vols: np.ndarray, level: float, side: Side) -> float:
    """Total volume that traded at-or-better than `level` — the flow a passive
    offer at that price could actually intercept. A BID (buy) at P only sees
    volume from buckets where the instasell average was <= P; symmetric for ASK
    (sell)."""
    if side is Side.BID:
        hit = prices <= level
    elif side is Side.ASK:
        hit = prices >= level
    else:
        raise ValueError(f"unknown side: {side!r}")
    return float(vols[hit].sum())


def theil_sen_drift(mid: np.ndarray, times_hours: np.ndarray) -> float:
    """Robust price slope in gp/hour over the given series."""
    if len(mid) < 8:
        return 0.0
    slope, *_ = theilslopes(mid, times_hours)
    return float(slope)


# --- value types -----------------------------------------------------------

@dataclass(frozen=True)
class Estimate:
    """A point-estimate probability with its overlap-capped effective sample
    size. Calibration is judged on ``p``; ranking uses ``lcb``."""

    p: float
    n_eff: float

    @property
    def lcb(self) -> float:
        """Wilson score lower bound at the frozen z (== main's
        ``wilson_lower_bound(p, n_eff, z=1.0)``). LCB(1.0, 5) == 0.833."""
        return wilson_lower_bound(self.p, self.n_eff, WILSON_Z)


@dataclass(frozen=True)
class RoundTrip:
    est: Estimate
    hold_h: float | None  # recency-weighted median buy->sell among successes
    n_conditioning: int


@dataclass(frozen=True)
class Outcome:
    """``simulate_flip``'s result — the canonical event, reified."""

    buy_touch_ts: int | None
    sell_touch_ts: int | None
    hold_h: float | None
    censored: bool  # a window extended past available data
    n_present: int  # buckets with any trade across the event span
    n_expected: int  # bucket slots the event span covers
    bought: int  # 0 unless qty was given
    sold: int
    exit_bid: float | None  # last raw bid in the sell window, for leftovers


# --- helpers ---------------------------------------------------------------

def _window_buckets(window_h: float, bucket_s: int) -> int:
    """Whole-bucket window length via integer arithmetic (no float seams).

    Matches main: ``max(1, int(round(window_hours / bucket_hours)))``.
    """
    return max(1, int(round(window_h * 3600.0 / bucket_s)))


def _nan_rolling(a: np.ndarray, w: int, kind: str) -> np.ndarray:
    """NaN-aware rolling extreme (``kind`` = "min"/"max") over the forward
    window that starts at index 1.

    Returns an array of length ``len(a) - w``; entry ``k`` is the extreme over
    raw indices ``k+1..k+w`` (the half-open forward window
    ``(t_k, t_k + w*bucket]``). A window that is entirely NaN yields NaN — no
    fabricated touch (that is the property the NaN-handling tests gate)."""
    if len(a) <= w:
        return np.array([], dtype=float)
    windows = sliding_window_view(a[1:], w)  # (len-w, w)
    all_nan = np.all(np.isnan(windows), axis=1)
    if kind == "min":
        filled = np.where(np.isnan(windows), np.inf, windows)
        res = filled.min(axis=1)
    else:
        filled = np.where(np.isnan(windows), -np.inf, windows)
        res = filled.max(axis=1)
    res = res.astype(float)
    res[all_nan] = np.nan
    return res


# --- predict-side estimators -----------------------------------------------

def touch_within(s: MarketSeries, side: Side, level: float,
                 window_h: float, now: float) -> Estimate:
    """P(a passive offer at ``level`` on ``side`` is touched within
    ``window_h``), recency-weighted, censor-safe.

    Reproduces main's ``window_touch_fraction`` (fraction of censor-safe start
    grid points whose forward window touches ``level``) and pairs it with the
    overlap-capped effective sample size of the SAME start population.

    Touches are on RAW buckets with volume >= 1 (Rule 3): the caller passes a
    raw (un-cleaned) series. ``side`` names which offer we place — ``Side.BID``
    means a buy offer (touched when the bucket's bid <= level), ``Side.ASK``
    means a sell offer (touched when the bucket's ask >= level).
    """
    w = _window_buckets(window_h, s.bucket_s)
    n = len(s)
    if n <= w:
        return Estimate(0.0, 0.0)
    if side is Side.BID:
        prices = np.where(s.bid_vol >= 1, s.bid, np.nan)
        ext = _nan_rolling(prices, w, "min")
        hit = ext <= level  # NaN <= level is False → no fabricated touch
    elif side is Side.ASK:
        prices = np.where(s.ask_vol >= 1, s.ask, np.nan)
        ext = _nan_rolling(prices, w, "max")
        hit = ext >= level
    else:
        raise ValueError(f"unknown side: {side!r}")
    # Censor-safe start population, bounded by THIS side's own observed span —
    # exactly main's censor_safe_grid over side_ts.min()..side_ts.max(). The
    # dense grid may start before the side's first trade and end after its last;
    # main lays the grid on the side's own extent, so starts outside
    # [first_obs, last_obs - w] don't exist. ext[k] covers indices k+1..k+w.
    obs = np.flatnonzero(~np.isnan(prices))
    if obs.size == 0:
        return Estimate(0.0, 0.0)
    first_obs, last_obs = int(obs[0]), int(obs[-1])
    lo = first_obs                       # grid origin = side's first trade
    hi = last_obs - w                    # last start with a full window after it
    if hi < lo:
        return Estimate(0.0, 0.0)
    outcomes = hit[lo:hi + 1].astype(float)
    start_ts = s.start + np.arange(lo, hi + 1) * s.bucket_s
    # Recency half-life = window length (internal; matches main's start-grid
    # weighting).
    w_starts = _decay(start_ts, now, window_h)
    denom = float(w_starts.sum())
    p = float((outcomes * w_starts).sum() / denom) if denom > 0 else 0.0
    span_h = _span_hours(start_ts)
    n_eff = _overlap_capped(w_starts, span_h, window_h)
    return Estimate(p, n_eff)


def round_trip(s: MarketSeries, buy: int, sell: int, *, buy_window_h: float,
               sell_window_h: float, now: float) -> RoundTrip:
    """P(ask touches ``sell`` within the sell window | bid touched ``buy``),
    the canonical sequential event, plus the recency-weighted median hold.

    Reproduces main's ``round_trip_fraction`` / ``expected_hold_hours``:
    conditioning set = censor-safe RAW bid buckets (vol >= 1) with bid <= buy;
    outcome = any ask bucket (vol >= 1) with ask >= sell in the forward sell
    window. ``buy_window_h`` is accepted for signature symmetry with
    ``simulate_flip`` and is not used in the conditional (main scores the
    sell-touch conditional over the sell window off each bid touch).
    """
    _ = buy_window_h  # symmetry with simulate_flip; unused here (matches main)
    w = _window_buckets(sell_window_h, s.bucket_s)
    n = len(s)
    bid = np.where(s.bid_vol >= 1, s.bid, np.nan)
    ask = np.where(s.ask_vol >= 1, s.ask, np.nan)
    ask_span_end = _last_valid_ts(s, ask)
    if ask_span_end is None or n == 0:
        return RoundTrip(Estimate(0.0, 0.0), None, 0)
    horizon_s = w * s.bucket_s
    grid_ts = s.ts()
    touched = (bid <= buy)  # NaN -> False
    cond_idx = np.flatnonzero(touched)
    # Censor-safe: a full sell window of ask observation exists after the touch.
    cond_ts = grid_ts[cond_idx]
    safe = cond_ts + horizon_s <= ask_span_end + 1e-6
    cond_idx = cond_idx[safe]
    cond_ts = cond_ts[safe]
    n_cond = len(cond_idx)
    if n_cond == 0:
        return RoundTrip(Estimate(0.0, 0.0), None, 0)
    cond_w = _decay(cond_ts, now, sell_window_h)
    sell_hit_ts = grid_ts[ask >= sell]
    outcomes = np.empty(n_cond, dtype=float)
    holds: list[float] = []
    hold_w: list[float] = []
    for j, (t, wt) in enumerate(zip(cond_ts, cond_w)):
        after = sell_hit_ts[(sell_hit_ts > t) & (sell_hit_ts <= t + horizon_s)]
        if len(after):
            outcomes[j] = 1.0
            holds.append((float(after.min()) - float(t)) / 3600.0)
            hold_w.append(float(wt))
        else:
            outcomes[j] = 0.0
    denom = float(cond_w.sum())
    p = float((outcomes * cond_w).sum() / denom) if denom > 0 else 0.0
    span_h = _span_hours(cond_ts)
    n_eff = _overlap_capped(cond_w, span_h, sell_window_h)
    hold_h = _weighted_median(np.array(holds), np.array(hold_w)) if holds else None
    return RoundTrip(Estimate(p, n_eff), hold_h, n_cond)


# --- the canonical event ---------------------------------------------------

def simulate_flip(s: MarketSeries, buy: int, sell: int, t0: float,
                  *, buy_window_h: float, sell_window_h: float,
                  qty: int | None = None,
                  participation: float = REPLAY_FILL_RATE) -> Outcome:
    """THE fill event (Rule 2). See the plan's contract comment.

    - ``t0`` snaps to the grid via ``index_of``; windows convert to whole
      buckets in ``bucket_s`` integer arithmetic (no float-second seams).
    - ``qty=None`` -> touch-only (grade: one call at run_ts).
    - With ``qty``, also owns the quantity fill: accumulate
      ``participation * volume`` per touched bucket on each side until filled.
      ``buy_touch_ts`` is the FIRST touched bucket; the sell window opens THERE
      even if the qty fill completes in a later bucket (matches main).
    - Touches are on RAW buckets with volume >= 1 (Rule 3).
    - ``n_present``/``n_expected`` count buckets over the event span
      ``(t0, t0+buy_window] ∪ (buy_touch, buy_touch+sell_window]``; span past
      the grid is counted as expected-but-absent.
    - ``exit_bid`` = last raw bid in the sell window (marks leftovers).
    - Tax and P&L stay with the caller.
    """
    n = len(s)
    bw = _window_buckets(buy_window_h, s.bucket_s)
    sw = _window_buckets(sell_window_h, s.bucket_s)
    i0 = s.index_of(t0)
    # Buy window: buckets (t0, t0 + buy_window] -> indices i0+1 .. i0+bw.
    buy_lo, buy_hi = i0 + 1, i0 + bw

    buy_touch_idx: int | None = None
    bought = 0
    if qty is None:
        # touch-only: first bucket in the buy window with bid <= buy, vol >= 1.
        for i in range(buy_lo, buy_hi + 1):
            if 0 <= i < n and s.bid_vol[i] >= 1 and not math.isnan(s.bid[i]) \
                    and s.bid[i] <= buy:
                buy_touch_idx = i
                break
    else:
        # quantity fill: accumulate participation * volume per touched bucket.
        acc = 0.0
        for i in range(buy_lo, buy_hi + 1):
            if 0 <= i < n and s.bid_vol[i] >= 1 and not math.isnan(s.bid[i]) \
                    and s.bid[i] <= buy:
                if buy_touch_idx is None:
                    buy_touch_idx = i
                acc += participation * s.bid_vol[i]
                if acc >= qty:
                    break
        # Floor the accumulated participation*volume to whole units — INTENTIONAL
        # conservative partial-fill accounting (never over-count). Parity-gated;
        # see plans/refactor-review-findings.md #9. Do not switch to round().
        bought = min(qty, int(acc)) if buy_touch_idx is not None else 0

    if buy_touch_idx is None:
        # never bought. Event span is just the buy window.
        n_expected = bw
        present = _present_count(s, buy_lo, buy_hi)
        censored = buy_hi >= n
        return Outcome(None, None, None, censored, present, n_expected,
                       0, 0, None)

    # Sell window opens at the FIRST buy touch: (buy_touch, buy_touch + sell].
    sell_lo, sell_hi = buy_touch_idx + 1, buy_touch_idx + sw
    buy_touch_ts = int(s.start + buy_touch_idx * s.bucket_s)

    sell_touch_idx: int | None = None
    sold = 0
    if qty is None:
        for i in range(sell_lo, sell_hi + 1):
            if 0 <= i < n and s.ask_vol[i] >= 1 and not math.isnan(s.ask[i]) \
                    and s.ask[i] >= sell:
                sell_touch_idx = i
                break
    else:
        acc = 0.0
        for i in range(sell_lo, sell_hi + 1):
            if 0 <= i < n and s.ask_vol[i] >= 1 and not math.isnan(s.ask[i]) \
                    and s.ask[i] >= sell:
                if sell_touch_idx is None:
                    sell_touch_idx = i
                acc += participation * s.ask_vol[i]
                if acc >= bought:
                    break
        # Floor to whole units — intentional conservative fill accounting (#9).
        sold = min(bought, int(acc)) if sell_touch_idx is not None else 0

    # exit_bid: last RAW bid (vol >= 1) inside the sell window, for marking
    # leftover inventory the backtest could not sell.
    exit_bid = _last_raw_bid(s, sell_lo, min(sell_hi, n - 1))

    sell_touch_ts: int | None = None
    hold_h: float | None = None
    if sell_touch_idx is not None:
        sell_touch_ts = int(s.start + sell_touch_idx * s.bucket_s)
        hold_h = (sell_touch_ts - buy_touch_ts) / 3600.0

    # Event span: (t0, t0+buy_window] ∪ (buy_touch, buy_touch+sell_window].
    n_expected = _span_expected(buy_lo, buy_hi, sell_lo, sell_hi)
    present = _present_union(s, buy_lo, buy_hi, sell_lo, sell_hi)
    censored = sell_hi >= n or buy_hi >= n

    return Outcome(buy_touch_ts, sell_touch_ts, hold_h, censored,
                   present, n_expected, bought, sold, exit_bid)


# --- span/presence accounting ----------------------------------------------

def _present_count(s: MarketSeries, lo: int, hi: int) -> int:
    """Buckets in [lo, hi] (clamped to the grid) with any trade (either side,
    vol >= 1). Slots past the grid are absent, not present."""
    n = len(s)
    lo_c, hi_c = max(0, lo), min(hi, n - 1)
    if hi_c < lo_c:
        return 0
    traded = (s.bid_vol[lo_c:hi_c + 1] >= 1) | (s.ask_vol[lo_c:hi_c + 1] >= 1)
    return int(np.count_nonzero(traded))


def _span_expected(buy_lo: int, buy_hi: int, sell_lo: int, sell_hi: int) -> int:
    """Number of distinct bucket slots the event span covers (union of the two
    half-open windows). Slots past the grid are still expected-but-absent."""
    a = set(range(buy_lo, buy_hi + 1))
    b = set(range(sell_lo, sell_hi + 1))
    return len(a | b)


def _present_union(s: MarketSeries, buy_lo: int, buy_hi: int,
                   sell_lo: int, sell_hi: int) -> int:
    n = len(s)
    idx = set(range(max(0, buy_lo), min(buy_hi, n - 1) + 1)) \
        | set(range(max(0, sell_lo), min(sell_hi, n - 1) + 1))
    present = 0
    for i in idx:
        if s.bid_vol[i] >= 1 or s.ask_vol[i] >= 1:
            present += 1
    return present


def _last_raw_bid(s: MarketSeries, lo: int, hi: int) -> float | None:
    n = len(s)
    lo_c, hi_c = max(0, lo), min(hi, n - 1)
    for i in range(hi_c, lo_c - 1, -1):
        if s.bid_vol[i] >= 1 and not math.isnan(s.bid[i]):
            return float(s.bid[i])
    return None


# --- weighting / sample-size helpers (dense-grid ports of model.py) --------

def _decay(ts: np.ndarray, now: float, half_life_h: float) -> np.ndarray:
    """``model.decay_weights`` on a given timestamp array."""
    if half_life_h <= 0:
        return np.ones(len(ts))
    age_h = np.clip((now - ts) / 3600.0, 0.0, None)
    return np.power(0.5, age_h / half_life_h)


def _span_hours(starts: np.ndarray) -> float:
    """``model.start_span_hours``: hours spanned by a start population."""
    if starts is None or len(starts) < 2:
        return 0.0
    return (float(starts.max()) - float(starts.min())) / 3600.0


def _overlap_capped(weights: np.ndarray, span_hours: float,
                    window_hours: float) -> float:
    """``model.overlap_capped_n_eff``: min(Kish ESS, span/window)."""
    kish = effective_sample_size(weights)
    if window_hours <= 0:
        return kish
    return min(kish, span_hours / window_hours)


def _weighted_median(values: np.ndarray, weights: np.ndarray) -> float:
    """``model._weighted_median``: smallest value whose cumulative weight
    reaches half."""
    order = np.argsort(values, kind="stable")
    v, w = values[order], weights[order].astype(float)
    total = float(w.sum())
    if total <= 0:
        return float(np.median(values))
    cum = np.cumsum(w) / total
    idx = int(np.searchsorted(cum, 0.5, side="left"))
    return float(v[min(idx, len(v) - 1)])


def _last_valid_ts(s: MarketSeries, arr: np.ndarray) -> float | None:
    """Timestamp of the last non-NaN entry of ``arr`` on ``s``'s grid — the
    ask series' observed span end, matching main's ``ask_ts.max()``."""
    valid = np.flatnonzero(~np.isnan(arr))
    if valid.size == 0:
        return None
    return float(s.start + int(valid[-1]) * s.bucket_s)
