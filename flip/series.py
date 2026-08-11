"""MarketSeries: a dense, regular-grid representation of one item's price
history, plus cleaning.

The old pipeline carried *sparse* per-side arrays (only buckets that traded),
and every windowed estimator re-derived a regular grid from `ts.min()/ts.max()`
on the fly (``censor_safe_grid``). This module reifies that grid once: a
``MarketSeries`` is a dense array where index ``i`` is the bucket at
``start + i * bucket_s`` and ``NaN`` marks a bucket with no trades. Censor
safety then becomes plain index arithmetic on the dense grid, and the rolling
window estimators in ``estimators.py`` are a single ``sliding_window_view`` pass
instead of a per-start Python loop.

The grid is *per item*, bounded by the item's own first/last observed
timestamp — never the global collection span. Most items are sparse; a global
grid would change which start points are censor-safe and therefore change the
estimates versus main.
"""

from __future__ import annotations

import enum
from dataclasses import dataclass

import numpy as np


class Side(enum.Enum):
    """Which side of the order book. ``BID`` = the low side you BUY into;
    ``ASK`` = the high side you SELL into. (Before this enum, callers used the
    strings "bid"/"ask" and, for capturable_volume, "buy"/"sell" — one axis,
    now one type. A value that is neither member is rejected, not defaulted.)"""

    BID = "bid"
    ASK = "ask"

# Hampel cleaning constants (were operator knobs on main's Config; the rewrite
# fixes them as code constants — Rule 4 / plan Config surface). Values match
# main's Config defaults so cleaned output is byte-identical.
HAMPEL_WINDOW = 12  # buckets (~1h of 5m data)
HAMPEL_K = 3.0

# normal-consistency MAD scaling for the Hampel filter. Single source; imported
# by estimators.py (series.py cannot import estimators.py — the edge runs the
# other way).
MAD_SCALE = 1.4826


def _hampel_side(values: np.ndarray, window: int, k: float) -> np.ndarray:
    """Boolean survival mask over the *dense* array, NaN-aware.

    This is main's ``hampel_mask`` applied to the observed (non-NaN) subsequence
    only: NaN buckets carry no price and never participate in a window's median.
    A NaN bucket is left NaN (its mask entry is False by construction — it was
    never a trade). The observed points are filtered exactly as
    ``model.hampel_mask`` filters the sparse array, so composing
    ``from_db(...).clean()`` reproduces main's ``clean_series`` Hampel step.
    """
    mask = np.ones(len(values), dtype=bool)
    obs = np.flatnonzero(~np.isnan(values))
    if obs.size == 0:
        return mask
    seq = values[obs]
    half = max(window // 2, 1)
    n = len(seq)
    for j in range(n):
        lo, hi = max(0, j - half), min(n, j + half + 1)
        win = seq[lo:hi]
        med = np.median(win)
        mad = np.median(np.abs(win - med))
        if mad == 0:
            keep = seq[j] == med
        else:
            keep = abs(seq[j] - med) <= k * MAD_SCALE * mad
        mask[obs[j]] = keep
    return mask


@dataclass(frozen=True)
class MarketSeries:
    """A dense regular grid for one item. ``NaN`` price = no trades that bucket.

    Fields:
        start:   unix ts of bucket 0.
        bucket_s: 300 (5m) or 3600 (1h) — the series knows its granularity.
        bid:     float array, cleaned/raw avg *low* price (what you buy into),
                 NaN where no trade.
        ask:     float array, avg *high* price (what you sell into), NaN where
                 no trade.
        bid_vol / ask_vol: volume per bucket, 0 where no trade.
    """

    start: int
    bucket_s: int
    bid: np.ndarray
    ask: np.ndarray
    bid_vol: np.ndarray
    ask_vol: np.ndarray

    def __post_init__(self) -> None:
        # frozen=True freezes only the field bindings, not the numpy arrays they
        # point to. Mark the backing arrays read-only so the "raw series is never
        # mutated" contract (Rule 3) is enforced, not just documented. Views
        # returned by slice() inherit this, so they are read-only too.
        for arr in (self.bid, self.ask, self.bid_vol, self.ask_vol):
            arr.flags.writeable = False

    # -- construction --------------------------------------------------------

    @classmethod
    def from_api(cls, buckets: list[dict], bucket_s: int) -> "MarketSeries":
        """Build a dense grid from wiki-API timeseries rows.

        The ONLY place ``avgHighPrice``/``avgLowPrice`` is spelled for series
        data. Rows are keyed by ``timestamp`` (unix seconds, bucket-aligned).
        The grid runs from the first to the last row's timestamp; interior gaps
        become NaN buckets. A row whose price is null (API sends null on a side
        with no trades) leaves that side NaN with 0 volume.
        """
        rows = sorted(buckets, key=lambda b: b["timestamp"])
        if not rows:
            return cls(0, bucket_s, *[np.array([], dtype=float) for _ in range(4)])
        start = int(rows[0]["timestamp"])
        end = int(rows[-1]["timestamp"])
        n = (end - start) // bucket_s + 1
        bid = np.full(n, np.nan)
        ask = np.full(n, np.nan)
        bid_vol = np.zeros(n)
        ask_vol = np.zeros(n)
        for b in rows:
            i = (int(b["timestamp"]) - start) // bucket_s
            if not (0 <= i < n):
                continue
            lo = b.get("avgLowPrice")
            hi = b.get("avgHighPrice")
            lv = b.get("lowPriceVolume") or 0
            hv = b.get("highPriceVolume") or 0
            if lo is not None:
                bid[i] = float(lo)
                bid_vol[i] = float(lv)
            if hi is not None:
                ask[i] = float(hi)
                ask_vol[i] = float(hv)
        return cls(start, bucket_s, bid, ask, bid_vol, ask_vol)

    @classmethod
    def from_db(cls, rows: list[dict], start: int, end: int,
                bucket_s: int = 300) -> "MarketSeries":
        """Build a dense grid from ``MarketStore.load_item_series`` rows.

        ``start``/``end`` bound the grid in unix seconds. Callers pass the
        item's own first/last observed ts — the grid is per-item, never the
        global collection span (see module docstring). ``rows`` carry the same
        ``timestamp``/``avgHighPrice``/``avgLowPrice``/volume shape as the API.
        """
        start = int(start - (start % bucket_s))
        end = int(end - (end % bucket_s))
        if end < start:
            return cls(start, bucket_s, *[np.array([], dtype=float) for _ in range(4)])
        n = (end - start) // bucket_s + 1
        bid = np.full(n, np.nan)
        ask = np.full(n, np.nan)
        bid_vol = np.zeros(n)
        ask_vol = np.zeros(n)
        for b in rows:
            i = (int(b["timestamp"]) - start) // bucket_s
            if not (0 <= i < n):
                continue
            lo = b.get("avgLowPrice")
            hi = b.get("avgHighPrice")
            lv = b.get("lowPriceVolume") or 0
            hv = b.get("highPriceVolume") or 0
            if lo is not None:
                bid[i] = float(lo)
                bid_vol[i] = float(lv)
            if hi is not None:
                ask[i] = float(hi)
                ask_vol[i] = float(hv)
        return cls(start, bucket_s, bid, ask, bid_vol, ask_vol)

    # -- shape / indexing ----------------------------------------------------

    def __len__(self) -> int:
        return len(self.bid)

    @property
    def end(self) -> int:
        """Unix ts of the last bucket (== start when length 1; start-bucket_s
        for an empty series is meaningless, so callers check ``len`` first)."""
        return self.start + (len(self) - 1) * self.bucket_s

    def index_of(self, ts: float) -> int:
        """Grid index of the bucket containing ``ts`` (floor onto the grid).

        Censor-safety and window math are index arithmetic on this. Values
        below ``start`` clamp to 0; above the end clamp to the last index.
        """
        if len(self) == 0:
            return 0
        i = int((float(ts) - self.start) // self.bucket_s)
        return max(0, min(i, len(self) - 1))

    def ts(self) -> np.ndarray:
        """Timestamp of every bucket on the dense grid."""
        return self.start + np.arange(len(self)) * self.bucket_s

    # -- derived views -------------------------------------------------------

    def mid(self) -> np.ndarray:
        """Per-bucket mid where BOTH sides traded; NaN otherwise.

        Matches main's cleaned-mid semantics: the mid exists only in buckets
        where the (cleaned) bid and ask both have a price.
        """
        return (self.bid + self.ask) / 2.0

    def coverage(self, side: Side) -> float:
        """Fraction of the grid's buckets that have a (non-NaN) price on
        ``side``. This is main's ``len(prices) / total_buckets`` — here the
        dense grid IS the bucket population, so it is exact."""
        if side is Side.BID:
            arr = self.bid
        elif side is Side.ASK:
            arr = self.ask
        else:
            raise ValueError(f"unknown side: {side!r}")
        if len(arr) == 0:
            return 0.0
        return float(np.count_nonzero(~np.isnan(arr))) / len(arr)

    def recency_weights(self, half_life_h: float, now: float) -> np.ndarray:
        """Exponential recency weight per bucket, 1.0 at ``now`` and halving
        every ``half_life_h`` back. ``half_life_h <= 0`` → uniform (main's
        ``decay_weights`` semantics, evaluated on the dense grid)."""
        n = len(self)
        if half_life_h <= 0:
            return np.ones(n)
        age_h = np.clip((now - self.ts()) / 3600.0, 0.0, None)
        return np.power(0.5, age_h / half_life_h)

    # -- transforms ----------------------------------------------------------

    def slice(self, t0: int, t1: int) -> "MarketSeries":
        """Sub-series covering buckets whose timestamp is in ``[t0, t1]``
        (inclusive). Preserves the grid origin of the retained buckets."""
        if len(self) == 0:
            return self
        i0 = max(0, int(np.ceil((t0 - self.start) / self.bucket_s)))
        i1 = min(len(self) - 1, int((t1 - self.start) // self.bucket_s))
        if i1 < i0:
            return MarketSeries(int(t0), self.bucket_s,
                                *[np.array([], dtype=float) for _ in range(4)])
        return MarketSeries(
            int(self.start + i0 * self.bucket_s), self.bucket_s,
            self.bid[i0:i1 + 1], self.ask[i0:i1 + 1],
            self.bid_vol[i0:i1 + 1], self.ask_vol[i0:i1 + 1])

    def clean(self) -> "MarketSeries":
        """Hampel outliers → NaN, per side. For ESTIMATION only (Rule 3).

        Rejected buckets are set to NaN with 0 volume, so they drop out of
        level/OU/drift estimation exactly as main's cleaned arrays drop them,
        but the raw series (for fill scoring) is left untouched.
        """
        if len(self) == 0:
            return self
        bmask = _hampel_side(self.bid, HAMPEL_WINDOW, HAMPEL_K)
        amask = _hampel_side(self.ask, HAMPEL_WINDOW, HAMPEL_K)
        bid = np.where(bmask, self.bid, np.nan)
        ask = np.where(amask, self.ask, np.nan)
        bid_vol = np.where(bmask, self.bid_vol, 0.0)
        ask_vol = np.where(amask, self.ask_vol, 0.0)
        return MarketSeries(self.start, self.bucket_s, bid, ask, bid_vol, ask_vol)

    def to_1h(self) -> "MarketSeries":
        """VWAP rollup to a dense 1-hour grid. NO cleaning (Rule 3) — compose
        ``.to_1h().clean()`` where cleaned 1h data is wanted.

        Each 1h bucket's price is the volume-weighted average of the 5m buckets
        that fall inside it (a bucket with no volume on a side but a price still
        contributes with weight ~0 → guarded by falling back to a plain mean of
        priced buckets when the side's volume in the hour is 0). Volume is the
        sum. Empty hours are NaN/0. The grid runs from the hour containing
        ``start`` to the hour containing the last bucket.
        """
        if len(self) == 0:
            return MarketSeries(self.start, 3600,
                                *[np.array([], dtype=float) for _ in range(4)])
        if self.bucket_s == 3600:
            return self
        ts = self.ts()
        hour_start = int(self.start - (self.start % 3600))
        hour_idx = (ts - hour_start) // 3600
        n_hours = int(hour_idx.max()) + 1
        bid = np.full(n_hours, np.nan)
        ask = np.full(n_hours, np.nan)
        bid_vol = np.zeros(n_hours)
        ask_vol = np.zeros(n_hours)

        def rollup(price: np.ndarray, vol: np.ndarray,
                   out_price: np.ndarray, out_vol: np.ndarray) -> None:
            valid = ~np.isnan(price)
            for h in range(n_hours):
                sel = valid & (hour_idx == h)
                if not np.any(sel):
                    continue
                # "mean" fallback keeps a priced-but-volume-less hour (px is
                # never None here — `sel` has priced buckets).
                px, out_vol[h] = _vwap_hour(price[sel], vol[sel], zero_vol="mean")
                out_price[h] = px

        rollup(self.bid, self.bid_vol, bid, bid_vol)
        rollup(self.ask, self.ask_vol, ask, ask_vol)
        return MarketSeries(hour_start, 3600, bid, ask, bid_vol, ask_vol)


def _vwap_hour(prices, vols, zero_vol: str = "mean") -> tuple[float | None, float]:
    """Volume-weighted average price of one bucket group (e.g. one hour), plus
    its summed volume. Shared by ``MarketSeries.to_1h`` and
    ``backtest._aggregate_1h`` so the rollup arithmetic lives in ONE place (#6).

    ``prices``/``vols`` are the group's priced buckets (aligned). When the
    group's total volume is 0 the two callers differ, selected by ``zero_vol``:
      - ``"mean"``: fall back to the plain mean of the prices (``to_1h`` keeps a
        priced-but-volume-less hour).
      - ``"drop"``: return ``(None, 0.0)`` (the backtest drops such an hour).
    When total volume > 0 the two policies are identical — zero-volume buckets
    contribute nothing to a VWAP either way.
    """
    prices = np.asarray(prices, dtype=float)
    vols = np.asarray(vols, dtype=float)
    total = float(vols.sum())
    if total > 0.0:
        return float((prices * vols).sum() / total), total
    if zero_vol == "mean" and len(prices):
        return float(prices.mean()), 0.0
    return None, 0.0
