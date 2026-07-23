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
