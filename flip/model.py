"""Pure estimation functions: cleaning, levels, mean reversion, fill probability, tax.

Everything here is side-effect free and unit-testable.
"""

from __future__ import annotations

import math

import numpy as np
from scipy.stats import theilslopes

MAD_SCALE = 1.4826  # normal-consistency scaling for MAD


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


def touch_fraction(
    prices: np.ndarray,
    level: float,
    side: str,
    total_buckets: int,
    weights: np.ndarray | None = None,
    total_weight: float | None = None,
) -> float:
    """Fraction of window buckets in which an offer at `level` would have been hit.

    Buckets with no trades (absent from `prices`) count as untouched, hence the
    explicit `total_buckets` denominator. With `weights`/`total_weight`, buckets
    contribute their weight instead of a flat count (recency-weighted variant).
    """
    denom = total_weight if total_weight is not None else float(total_buckets)
    if denom <= 0:
        return 0.0
    hit = prices <= level if side == "buy" else prices >= level
    touched = float(weights[hit].sum()) if weights is not None else float(np.sum(hit))
    return touched / denom


def decay_weights(ts: np.ndarray, now: float, half_life_hours: float) -> np.ndarray:
    """Exponential recency weight per bucket: 1.0 at `now`, halving every
    half_life_hours back. half_life_hours <= 0 disables (uniform weights)."""
    if half_life_hours <= 0:
        return np.ones(len(ts))
    age_h = np.clip((now - ts) / 3600.0, 0.0, None)
    return np.power(0.5, age_h / half_life_hours)


def grid_decay_total(total_buckets: int, bucket_hours: float, half_life_hours: float) -> float:
    """Total decay weight of a full regular bucket grid ending at `now` — the
    denominator that keeps weighted touch fractions comparable to plain counts."""
    if half_life_hours <= 0:
        return float(total_buckets)
    r = 0.5 ** (bucket_hours / half_life_hours)
    return (1 - r**total_buckets) / (1 - r)


def capturable_volume(prices: np.ndarray, vols: np.ndarray, level: float, side: str) -> float:
    """Total volume that traded at-or-better than `level` — the flow a passive
    offer at that price could actually intercept. A buy at P only sees volume
    from buckets where the instasell average was <= P; symmetric for sells."""
    hit = prices <= level if side == "buy" else prices >= level
    return float(vols[hit].sum())


def fill_probability(p_bucket: float, buckets_in_horizon: float, rho: float) -> float:
    """P(at least one touch over the horizon), with rho haircutting the effective
    number of independent buckets (touches cluster; buckets aren't i.i.d.)."""
    p_bucket = min(max(p_bucket, 0.0), 1.0)
    if p_bucket >= 1.0:
        return 1.0
    return 1.0 - (1.0 - p_bucket) ** (buckets_in_horizon * rho)


def censor_safe_grid(ts: np.ndarray, window_buckets: int, bucket_seconds: float) -> np.ndarray:
    """Regular bucket-grid start points that have a full window of data after them.

    The series `ts` is sparse (only buckets that traded survive). We lay a
    regular grid from the first to the last observed timestamp and keep every
    grid position `t` for which `t + window` still falls inside the observed
    span — i.e. a full window of *potential* observation exists after `t`. A
    start point need not itself have traded.
    """
    if len(ts) == 0:
        return np.array([], dtype=float)
    t0, t1 = float(ts.min()), float(ts.max())
    span_buckets = int(round((t1 - t0) / bucket_seconds))
    grid = t0 + np.arange(span_buckets + 1) * bucket_seconds
    horizon_s = window_buckets * bucket_seconds
    return grid[grid + horizon_s <= t1 + 1e-6]


def window_touch_fraction(
    prices: np.ndarray,
    ts: np.ndarray,
    level: float,
    side: str,
    window_buckets: int,
    bucket_seconds: float,
    weights: np.ndarray | None = None,
) -> tuple[float, int]:
    """Weighted fraction of censor-safe start points whose forward window touches `level`.

    Start population: every regular grid position in the lookback that is
    censor-safe (a full `window_buckets` window of data exists after it). The
    start point itself need not have traded.

    Outcome for start `t`: 1 if any observed bucket in `(t, t + window]` has
    `price <= level` (side="buy") or `price >= level` (side="sell").

    Start points are recency-weighted with `weights` (aligned to the grid built
    from `ts`); pass the output of `decay_weights` over the grid, using a
    half-life equal to the window length. Returns `(p_hat, n_starts)` where
    `n_starts` is the raw count of censor-safe start points.
    """
    starts = censor_safe_grid(ts, window_buckets, bucket_seconds)
    n = len(starts)
    if n == 0:
        return 0.0, 0
    hit = prices <= level if side == "buy" else prices >= level
    hit_ts = ts[hit]
    horizon_s = window_buckets * bucket_seconds
    outcomes = np.array([
        bool(np.any((hit_ts > t) & (hit_ts <= t + horizon_s))) for t in starts
    ], dtype=float)
    if weights is None:
        return float(outcomes.mean()), n
    w = np.asarray(weights, dtype=float)
    denom = float(w.sum())
    if denom <= 0:
        return 0.0, n
    return float((outcomes * w).sum() / denom), n


def round_trip_fraction(
    bid_prices: np.ndarray,
    bid_ts: np.ndarray,
    ask_prices: np.ndarray,
    ask_ts: np.ndarray,
    buy: float,
    sell: float,
    window_buckets: int,
    bucket_seconds: float,
    weights: np.ndarray | None = None,
) -> tuple[float, int]:
    """Weighted P(sell touches within a window | bid touched buy), the canonical event.

    Conditioning set: censor-safe bid buckets with `bid_price <= buy`. A
    conditioning bucket is censor-safe when a full `window_buckets` window
    exists after it inside the ask series' observed span (so a non-touch is a
    real failure, not right-censoring).

    Outcome for conditioning bucket at time `t`: 1 if any ask bucket in
    `(t, t + window]` has `ask_price >= sell`.

    `weights`, if given, are recency weights aligned to `bid_ts` (the full bid
    series); the touched + censor-safe masks are applied to them too, so the
    caller passes one `decay_weights(bid_ts, ...)` array with half-life = window
    length. Empty conditioning set → `(0.0, 0)`. Returns
    `(p_sell_given_buy, n_conditioning)`.
    """
    if len(bid_ts) == 0 or len(ask_ts) == 0:
        return 0.0, 0
    horizon_s = window_buckets * bucket_seconds
    ask_span_end = float(ask_ts.max())
    touched = bid_prices <= buy
    cond_ts = bid_ts[touched]
    # Censor-safe: a full window of ask observation exists after the bid touch.
    safe = cond_ts + horizon_s <= ask_span_end + 1e-6
    cond_ts = cond_ts[safe]
    n = len(cond_ts)
    if n == 0:
        return 0.0, 0
    sell_hit_ts = ask_ts[ask_prices >= sell]
    outcomes = np.array([
        bool(np.any((sell_hit_ts > t) & (sell_hit_ts <= t + horizon_s))) for t in cond_ts
    ], dtype=float)
    if weights is None:
        return float(outcomes.mean()), n
    w = np.asarray(weights, dtype=float)[touched][safe]
    denom = float(w.sum())
    if denom <= 0:
        return 0.0, n
    return float((outcomes * w).sum() / denom), n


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


def overlap_capped_n_eff(
    weights: np.ndarray | None, span_hours: float, window_hours: float
) -> float:
    """Cap Kish ESS at one independent observation per non-overlapping window.

    Sliding windows overlap, so their outcomes are correlated and the Kish ESS
    overstates the information. The true ceiling is the number of
    non-overlapping windows that fit in the observed span:
    `min(effective_sample_size(weights), span_hours / window_hours)`."""
    kish = effective_sample_size(weights)
    if window_hours <= 0:
        return kish
    cap = span_hours / window_hours
    return min(kish, cap)


def start_span_hours(starts: np.ndarray) -> float:
    """Time (hours) spanned by a censor-safe start population; 0 if <2 points."""
    if starts is None or len(starts) < 2:
        return 0.0
    return (float(starts.max()) - float(starts.min())) / 3600.0


def round_trip_conditioning(
    bid_prices: np.ndarray,
    bid_ts: np.ndarray,
    ask_ts: np.ndarray,
    buy: float,
    window_buckets: int,
    bucket_seconds: float,
    weights: np.ndarray | None = None,
) -> tuple[np.ndarray, np.ndarray]:
    """The censor-safe conditioning set `round_trip_fraction` actually scores.

    Returns `(cond_ts, cond_weights)` after applying the touched + censor-safe
    masks — the same masks `round_trip_fraction` applies internally. The caller
    uses these for the Kish ESS / overlap cap so the LCB's sample size keys off
    whichever series (5m or 1h) produced the estimate. `cond_weights` is uniform
    ones when `weights is None`."""
    if len(bid_ts) == 0 or len(ask_ts) == 0:
        return np.array([], dtype=float), np.array([], dtype=float)
    horizon_s = window_buckets * bucket_seconds
    ask_span_end = float(ask_ts.max())
    touched = bid_prices <= buy
    cond_ts = bid_ts[touched]
    safe = cond_ts + horizon_s <= ask_span_end + 1e-6
    cond_ts = cond_ts[safe]
    if weights is None:
        cond_w = np.ones(len(cond_ts), dtype=float)
    else:
        cond_w = np.asarray(weights, dtype=float)[touched][safe]
    return cond_ts, cond_w


def expected_hold_hours(
    bid_prices: np.ndarray,
    bid_ts: np.ndarray,
    ask_prices: np.ndarray,
    ask_ts: np.ndarray,
    buy: float,
    sell: float,
    window_buckets: int,
    bucket_seconds: float,
    weights: np.ndarray | None = None,
) -> float | None:
    """Recency-weighted median hold: buy-touch → first sell-touch, over successes.

    Same conditioning set as `round_trip_fraction` (censor-safe bid buckets with
    `bid_price <= buy`). For each conditioning bucket at time `t` whose window
    `(t, t + window]` contains a sell touch, the hold is `first_sell_touch − t`
    in hours. Returns the recency-weighted median of those holds among the
    *successful* conditioning outcomes, or None when no conditioning bucket
    succeeds. `weights` aligns to the full `bid_ts` (touched + censor-safe masks
    are applied internally), same convention as `round_trip_fraction`."""
    if len(bid_ts) == 0 or len(ask_ts) == 0:
        return None
    horizon_s = window_buckets * bucket_seconds
    ask_span_end = float(ask_ts.max())
    touched = bid_prices <= buy
    cond_ts = bid_ts[touched]
    safe = cond_ts + horizon_s <= ask_span_end + 1e-6
    cond_ts = cond_ts[safe]
    if len(cond_ts) == 0:
        return None
    if weights is None:
        cond_w = np.ones(len(cond_ts), dtype=float)
    else:
        cond_w = np.asarray(weights, dtype=float)[touched][safe]
    sell_hit_ts = ask_ts[ask_prices >= sell]
    holds: list[float] = []
    w_out: list[float] = []
    for t, w in zip(cond_ts, cond_w):
        after = sell_hit_ts[(sell_hit_ts > t) & (sell_hit_ts <= t + horizon_s)]
        if len(after):
            holds.append((float(after.min()) - float(t)) / 3600.0)
            w_out.append(float(w))
    if not holds:
        return None
    return _weighted_median(np.array(holds), np.array(w_out))


def _weighted_median(values: np.ndarray, weights: np.ndarray) -> float:
    """Weighted median: smallest value whose cumulative weight reaches half."""
    order = np.argsort(values, kind="stable")
    v, w = values[order], weights[order].astype(float)
    total = float(w.sum())
    if total <= 0:
        return float(np.median(values))
    cum = np.cumsum(w) / total
    idx = int(np.searchsorted(cum, 0.5, side="left"))
    return float(v[min(idx, len(v) - 1)])


def ge_tax(
    sell_price: int,
    item_id: int,
    tax_rate: float = 0.02,
    tax_cap: int = 5_000_000,
    tax_min_price: int = 50,
    exempt_ids: frozenset[int] | set[int] = frozenset(),
) -> int:
    """GE tax per unit sold, rounded down, capped, with exemptions."""
    if item_id in exempt_ids or sell_price < tax_min_price:
        return 0
    return min(int(sell_price * tax_rate), tax_cap)


def theil_sen_drift(mid: np.ndarray, times_hours: np.ndarray) -> float:
    """Robust price slope in gp/hour over the given series."""
    if len(mid) < 8:
        return 0.0
    slope, *_ = theilslopes(mid, times_hours)
    return float(slope)
