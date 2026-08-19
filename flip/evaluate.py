"""Evaluation layer: turn one item's market data into a full audit + priced
plan (``Evaluation``), size a quote (``size_qty``), advise on holdings
(``advise_holding``), and pick the shortlist (``allocate``).

Structure (plans/rewrite.md "Evaluation layer"): ``evaluate`` computes ALL
facts unconditionally, prices a ``Quote`` at every q on the grid via ONE shared
rolling-extreme pass (the estimators), then runs a DECLARATIVE check table.
Computation and checks never interleave, so ``flip explain`` always shows the
complete audit — even for an item that fails an early check.

This re-expresses main's ``pipeline.evaluate_item`` on the dense
``MarketSeries`` / ``estimators`` stack. It reproduces main EXACTLY where the
computation is identical (levels/quantiles on cleaned data, net_unit/tax,
sizing) and only diverges where the plan names a divergence:
  - #1: fill probabilities score RAW buckets (vol>=1), not cleaned. Levels are
        still cleaned in BOTH.
  - #3: long-window (>12h) sell estimation runs on ``to_1h().clean()`` rather
        than main's ``_clean_1h_side``.
  - #6: ``advise_holding`` re-expresses main's ``advise_sell`` as a
        ``touch_within`` on the ask side.

Every strategy value is a code constant here (Rule 4 / plan Config surface),
never an operator knob.
"""

from __future__ import annotations

import dataclasses
import time
from dataclasses import dataclass

import numpy as np

from .config import Config
from .estimators import (
    _decay,
    QUEUE_SHARE,
    Estimate,
    RoundTrip,
    ou_half_life,
    round_trip,
    theil_sen_drift,
    touch_within,
    vw_quantile,
)
from .series import MarketSeries, Side
from .tax import ge_tax

# --- code constants (were operator config knobs on main; Rule 4) -----------
# Frozen effective value = config.yaml value if the key was present there, else
# config.py's old dataclass default. The five TRAP keys (frozen yaml wins over
# the config.py default) are called out inline.

LOOKBACK_HOURS = 24.0            # config.yaml lookback_hours: 24 (== default)
Q_GRID = (0.10, 0.20, 0.30, 0.40, 0.50)  # absent from yaml -> config.py default
LEVEL_HALF_LIFE_H = 1.0          # TRAP: config.py default 8.0, yaml froze 1.
#                                  Weights the PRICE LEVELS only (the vw_quantile
#                                  buy/sell price quantiles). Change 3 split the
#                                  volume flow onto VOLUME_HALF_LIFE_H below. Fill
#                                  estimators use window-length half-life
#                                  internally (Phase 1), not this.

# Sizing volume weighting (Change 3, 2026-08-15). The size step measures how much
# you can buy/sell at your price over the 4h buy window, so it weights recent
# per-bucket volume with a half-life matched to that window (was folded onto the
# 1h LEVEL_HALF_LIFE_H, which decayed volume ~4x too fast for a 4h horizon). The
# flow and its grid normalizer (`_grid_decay_total`) MUST share this half-life.
VOLUME_HALF_LIFE_H = 4.0         # recency half-life for the sizing volume flow
# The size step sizes on a CONSERVATIVE (low-quantile) per-bucket capturable
# volume, not the mean — the mean is a level the market undershoots ~half the
# time, so sizing on it is inconsistent with the Wilson-LCB fill probabilities.
# VOLUME_QUANTILE is the low quantile (Q25 ~ "the market beats this in most
# buckets"); calibrate Q20-vs-Q25 from `flip grade`. See size_qty.
VOLUME_QUANTILE = 0.25
IMPACT_FREE_UNITS = 8            # config.yaml impact_free_units: 8 (== default)
OU_SPARSE_MIN_MIDS = 24          # config.yaml ou_sparse_min_mids: 24 (== default)

# prefilter thresholds (used by prefilter, kept here so evaluate.py owns the
# scoring-side constants; the Phase-4 CLI's fetch path will call prefilter).
# The net-margin floor is NOT a constant here: it is the operator key
# `cfg.min_net_margin` (after-tax take-home / buy price), read in prefilter().
MIN_HOURLY_VOLUME = 5            # config.yaml min_hourly_volume: 5 (== default)
MIN_HOURLY_EDGE_GP = 25_000      # TRAP: config.py default 5_000, yaml froze 25_000
MAX_PREFILTER_ITEMS = 200        # absent from yaml -> config.py default

# Multi-hour prefilter window (Change 1, 2026-08-15). The prefilter judges an
# item's PERSISTENCE over a window of recent hours read from market.db, not one
# live /1h snapshot — one quiet hour can no longer hide an item that is good most
# of the time, and one lucky hour can no longer admit one that usually is not.
# An item is kept if it cleared the per-hour gates (volume, edge-flow, net
# margin) in at least PREFILTER_PASS_FRACTION of the hours it has data for,
# judged only once it has at least PREFILTER_MIN_HISTORY_HOURS of data in the
# window. Below that (or when no market store is supplied — e.g. `flip explain`,
# or a cold DB) it falls back to the live 1h gate, so short history never drops
# an item on its own. See tuning/CHANGELOG.md 2026-08-15 + PLAN.md §2.1.
PREFILTER_WINDOW_HOURS = 168.0   # hours of history to read from market.db (7d)
PREFILTER_PASS_FRACTION = 0.5    # keep if good in >= this fraction of data hours
PREFILTER_MIN_HISTORY_HOURS = 24  # fewer data hours than this -> live-1h fallback

# Missing buy limit gets a safe default, not a hard drop (Change 4, 2026-08-15).
# ~11% of mapping items (mostly rare teleport scrolls/tablets) carry no `limit`
# at all. The old prefilter treated "no limit" as "untradeable" and dropped the
# item outright, which lost real, consistent earners (e.g. the Ardeaglais
# teleport) purely for a missing field. `limit` is only ever used as a min()
# cap alongside the Change-3 conservative flow (`cycle_profit`, `size_qty`), so
# a small default cannot inflate sizing on a thin book — the flow still does
# the real capping. 100 sits below the median documented limit (150) but well
# above the low end of documented limits for comparable low-supply items
# (2-15), so it is a genuinely conservative stand-in, not a generous guess.
DEFAULT_BUY_LIMIT = 100

# risk-filter thresholds
MIN_COVERAGE = 0.10              # TRAP: config.py default 0.5, yaml froze 0.10
MAX_STALENESS_MIN = 60.0         # TRAP: config.py default 30.0, yaml froze 60.0
MAX_BUCKET_VOLUME_FRAC = 0.30    # absent from yaml -> config.py default
DRIFT_GUARD_FRAC = 0.5           # absent from yaml -> config.py default
DRIFT_WINDOW_HOURS = 12.0        # TRAP: config.py default 48.0, yaml froze 12
# The explicit, named liquidity gate. It gates on the CONSERVATIVE flow
# (`full_flow` — the Q25 fillable units/horizon on the thinner side, a market
# measurement), NOT on `qty`. Gating on the flow means a future sizing change
# cannot silently remove liquidity protection the way qty-derived sizing did.
# Change 3 (2026-08-15) moved this gate onto the conservative Q25 flow (was the
# mean flow): junk with no flow at your price sizes to 0 and is dropped here,
# while thin high-value gear (Wizard boots, Verac's, divine severance) has a low
# but nonzero Q25 flow and stays on the board. Raising the 1.0 floor is a /tune
# decision and MUST be re-validated against those low-flow earners.
MIN_FILLABLE_FLOW = 1.0

# sell-estimation series policy
LONG_SELL_WINDOW_H = 12.0        # sell_window_h > this -> estimate on cleaned 1h
RT_MIN_CONDITIONING = 8          # 5m round-trip below this many conditioning
#                                  buckets -> refit on cleaned 1h (result-dependent)

BUCKET_5M_HOURS = 5.0 / 60.0
BUCKET_5M_SECONDS = 300


# --- prefilter ---------------------------------------------------------------
# Ported from main's `pipeline.prefilter`, reading the module constants above
# instead of removed Config knobs (min_hourly_volume/min_hourly_edge_gp/
# max_prefilter_items). The margin floor is the operator key `cfg.min_net_margin`
# (after-tax take-home / buy price), which replaced main's `min_edge`
# gross-spread knob. `cfg.blacklist_ids`/`cfg.members`/
# `cfg.available_gold` stay operator keys (the plan's Config surface); tax
# rate comes from flip.tax now, not cfg.tax_rate. `max_position_frac` was
# neutralized (deleted knob) — the sizing-side gold constraint the old
# `limit * low > available_gold * max_position_frac` guarded against is
# subsumed by `allocate`'s budget scale-down, so the prefilter drops just the
# neutralized comparison, not the item.

def _hour_gate(high, low, vol, cfg: Config, tax_rate: float):
    """Evaluate one hour's VWAP levels against the prefilter gates. Returns
    ``(spread, edge_flow, passes)``.

    ``high``/``low`` are the ask/bid VWAP for the hour (either may be ``None``
    when that side did not trade). A one-sided or non-positive hour is
    untradeable and never passes. The gate is identical to the old
    single-snapshot prefilter (volume ``>= MIN_HOURLY_VOLUME``, edge-flow
    ``>= MIN_HOURLY_EDGE_GP``, net margin ``>= cfg.min_net_margin``), just
    factored out so it can be applied per hour to measure persistence."""
    if not high or not low or low <= 0:
        return 0.0, 0.0, False
    edge_gp = high - low - high * tax_rate
    edge_flow = vol * edge_gp
    margin = edge_gp / low
    passes = (vol >= MIN_HOURLY_VOLUME
              and edge_flow >= MIN_HOURLY_EDGE_GP
              and margin >= cfg.min_net_margin)
    return (high - low) / low, edge_flow, passes


def _one_hour_gate(item: dict, one_hour: dict, cfg: Config, tax_rate: float):
    """The original single-snapshot gate. Returns the emit-dict extras (spread_1h,
    vol_1h, edge_flow, prefilter_path) if the item passes, else ``None``. Used
    both as the live path (no market store) and as the thin-history fallback
    (Change 1). ``prefilter_path`` is always ``"1h"`` here, so `flip explain`/
    audits can tell a one-lucky-hour pass apart from a persistence pass."""
    h = one_hour.get(str(item["id"]))
    if not h:
        return None
    high, low = h.get("avgHighPrice"), h.get("avgLowPrice")
    vol = (h.get("highPriceVolume") or 0) + (h.get("lowPriceVolume") or 0)
    spread, edge_flow, passes = _hour_gate(high, low, vol, cfg, tax_rate)
    if not passes:
        return None
    return {"spread_1h": spread, "vol_1h": vol, "edge_flow": edge_flow,
            "prefilter_path": "1h"}


def _multi_hour_gate(rows: list, cfg: Config, tax_rate: float):
    """Persistence gate over a window of hourly ``(high, low, vol)`` tuples read
    from market.db. Keep the item if it cleared the per-hour gates (volume,
    edge-flow, net margin) in at least PREFILTER_PASS_FRACTION of the hours it has
    data for. Returns the emit-dict extras (median hourly spread/vol/edge_flow
    over only the PASSING hours, so the MAX_PREFILTER_ITEMS truncation ranks by
    representative edge rather than being dragged toward the 0.0 values of
    failing hours; plus ``prefilter_path: "multi"`` so `flip explain`/audits can
    tell a persistence pass from a one-lucky-hour pass) if it passes, else
    ``None``. The pass-fraction denominator (``passes / len(rows)``) still
    covers ALL rows -- only the median inputs are restricted to passing hours.
    The caller only routes here once ``len(rows) >= PREFILTER_MIN_HISTORY_HOURS``,
    so ``rows`` is never empty; and since PREFILTER_PASS_FRACTION > 0, this
    function never returns non-None with zero passing hours, so the median is
    never taken over an empty list."""
    passing_edge_flows, passing_vols, passing_spreads, passes = [], [], [], 0
    for high, low, vol in rows:
        spread, edge_flow, ok = _hour_gate(high, low, vol, cfg, tax_rate)
        if ok:
            passing_edge_flows.append(edge_flow)
            passing_vols.append(vol)
            passing_spreads.append(spread)
            passes += 1
    if passes / len(rows) < PREFILTER_PASS_FRACTION:
        return None
    return {"spread_1h": float(np.median(passing_spreads)),
            "vol_1h": float(np.median(passing_vols)),
            "edge_flow": float(np.median(passing_edge_flows)),
            "prefilter_path": "multi"}


def prefilter(mapping: list[dict], one_hour: dict, cfg: Config,
              store=None, now: float | None = None) -> list[dict]:
    """Coarse cut of the full market down to items worth a timeseries fetch.

    Change 1 (2026-08-15): when a ``store`` (MarketStore) is given, an item with
    at least PREFILTER_MIN_HISTORY_HOURS of history in the last
    PREFILTER_WINDOW_HOURS is judged on the PERSISTENCE of its hourly gates
    (median/pass-fraction) rather than one live ``/1h`` snapshot; items with thin
    history — and every item when no store is supplied (`flip explain`, tests) —
    fall back to the original single-snapshot gate. Short history never drops an
    item on its own. Each emitted item carries ``prefilter_path`` ("multi" or
    "1h") recording which gate it passed through, so downstream audits (`flip
    explain`) can distinguish a persistence pass from a one-lucky-hour pass."""
    from .tax import TAX_RATE

    now = now if now is not None else time.time()
    hourly: dict = {}
    if store is not None:
        start = int(now - PREFILTER_WINDOW_HOURS * 3600)
        hourly = store.hourly_metrics(start, int(now))

    out = []
    blacklist = set(cfg.blacklist_ids)
    for item in mapping:
        item_id = item["id"]
        limit = item.get("limit")
        if item_id in blacklist:
            continue
        if not limit:
            # Missing limit (not a bad/negative one) -> unknown, not
            # untradeable. Give it the safe default (Change 4) instead of
            # dropping it; the emitted item carries the default onward so
            # ItemMeta.limit (cli.py) sees it too.
            limit = DEFAULT_BUY_LIMIT
        elif limit <= 0:
            continue
        if item.get("members", False) and not cfg.members:
            continue
        rows = hourly.get(item_id)
        if rows is not None and len(rows) >= PREFILTER_MIN_HISTORY_HOURS:
            extras = _multi_hour_gate(rows, cfg, TAX_RATE)
        else:
            # Thin (or absent) market-db history -> the live single-snapshot gate.
            # Do NOT drop an item merely because its history is short.
            extras = _one_hour_gate(item, one_hour, cfg, TAX_RATE)
        if extras is None:
            continue
        out.append({**item, "limit": limit, **extras})
    # If still too many, keep the most edge-rich in gp terms.
    out.sort(key=lambda x: x["edge_flow"], reverse=True)
    return out[:MAX_PREFILTER_ITEMS]


# --- value types -----------------------------------------------------------

@dataclass(frozen=True)
class ItemMeta:
    id: int
    name: str
    limit: int
    members: bool


@dataclass(frozen=True)
class Latest:
    """One item's ``/latest`` snapshot. ``latest=None`` (backtest, no snapshot)
    -> staleness SKIPS; ``Latest.missing()`` (item absent from a live snapshot)
    -> staleness FAILS. These two states must stay distinguishable."""

    high: int | None
    low: int | None
    high_ts: int | None
    low_ts: int | None

    @classmethod
    def missing(cls) -> "Latest":
        """The 'a /latest snapshot exists but this item is absent from it' state.
        All fields None -> the staleness check treats it as infinitely stale and
        FAILS. Use this instead of the bare all-None construction so the fragile
        sentinel has one named call site and is not confused with ``latest=None``
        (no snapshot at all, which SKIPS staleness)."""
        return cls(None, None, None, None)


@dataclass(frozen=True)
class Quote:
    """One priced plan at one q on the grid."""

    q: float
    buy: int
    sell: int
    net_unit: float
    qty: int
    p_buy: Estimate
    rt: RoundTrip
    slot_hours: float  # horizon/2 + p_sell_lcb*hold + (1-p_sell_lcb)*sell_window
    # Conservative (Q25) fillable units over the buy window on the thinner side,
    # BEFORE the queue-share/impact-free/buy-limit caps that produce `qty`. Read
    # by the `liquidity` check and shown in the shortlist `Flow` column.
    # Defaulted so older constructors and `dataclasses.replace` keep working.
    full_flow: float = 0.0

    @property
    def e_profit(self) -> float:
        """LCB-based expected profit: net * qty * P(buy).lcb * P(sell|buy).lcb."""
        return self.net_unit * self.qty * self.p_buy.lcb * self.rt.est.lcb

    def cycle_profit(self, limit: int) -> float:
        """LCB-based expected profit for one full buy-limit cycle (Change 2,
        2026-08-15): min(buy_limit, conservative_volume) * net_unit *
        P(buy).lcb * P(sell|buy).lcb. Used by the ``min_profit`` gate instead
        of ``e_profit``, which scales with the queue-share-capped ``qty`` — a
        single, often-thin shard of one cycle, not the full cycle the gate
        should judge. ``full_flow`` is the shared Change-3 conservative (Q25)
        volume, independent of ``qty``. Both ``limit`` (the buy_limit) and
        ``self.full_flow`` are counts of units for one 4-hour cycle, so taking
        their min is unit-consistent."""
        units = min(limit, self.full_flow)
        return self.net_unit * units * self.p_buy.lcb * self.rt.est.lcb

    @property
    def score(self) -> float:
        """gp per slot-hour — the ranking objective."""
        return self.e_profit / self.slot_hours if self.slot_hours > 0 else 0.0


@dataclass(frozen=True)
class Check:
    name: str
    passed: bool
    detail: str


@dataclass(frozen=True)
class Evaluation:
    """ALL facts, computed unconditionally, plus the full check audit."""

    item: ItemMeta
    half_life_h: float | None
    ou_source: str
    drift_per_horizon: float | None
    coverage_bid: float
    coverage_ask: float
    best: Quote | None
    checks: list[Check]
    # The /latest snapshot's own high/low (the wiki's "insta-buy"/"insta-sell"
    # prices -- the last actual trade seen, not a fitted quantile), carried
    # through unconditionally alongside `best` so callers can show it next to
    # the modeled buy/sell suggestion without a second /latest fetch. None
    # when `latest` was itself None or missing (see `Latest.missing`).
    latest_high: int | None = None
    latest_low: int | None = None

    @property
    def rejected(self) -> str | None:
        for c in self.checks:
            if not c.passed:
                return c.name
        return None


@dataclass(frozen=True)
class SellAdvice:
    """Holdings SELL advice — carries the same fields main's SellAdvice renders."""

    id: int
    name: str
    qty: int
    avg_cost: float
    ask: int = 0
    net_unit: float = 0.0
    p_fill_sell: float = 0.0
    underwater: bool = False
    no_data: bool = False


# --- cleaned-side extraction (dense -> sparse observed, matching main) -------

def _observed(price: np.ndarray, vol: np.ndarray, ts: np.ndarray):
    """The sparse observed subsequence (non-NaN price AND vol>=1) — exactly the
    per-side arrays main's ``clean_series`` carries."""
    keep = (~np.isnan(price)) & (vol >= 1)
    return price[keep], vol[keep], ts[keep]


def _grid_decay_total(total_buckets: int, bucket_hours: float,
                      half_life_hours: float) -> float:
    """``model.grid_decay_total``: total decay weight of a full regular bucket
    grid ending at ``now`` — the sizing normalizer that ``size_qty`` absorbs."""
    if half_life_hours <= 0:
        return float(total_buckets)
    r = 0.5 ** (bucket_hours / half_life_hours)
    return (1 - r ** total_buckets) / (1 - r)


def _clean_levels(s5m_clean: MarketSeries, now: float, q: float,
                  side: Side, weight: float = 1.0):
    """Volume-weighted quantile on the CLEANED side with vol*recency weights
    (half-life = LEVEL_HALF_LIFE_H). ``side='bid'`` uses quantile ``q`` (buy),
    ``'ask'`` uses ``1-q`` (sell) — the caller passes the already-adjusted q.
    Matches main's ``vw_quantile(prices, vols * decay_weights(ts, now, hl), q)``
    exactly (levels are cleaned in both)."""
    if side == "bid":
        price, vol, ts = _observed(s5m_clean.bid, s5m_clean.bid_vol, s5m_clean.ts())
    else:
        price, vol, ts = _observed(s5m_clean.ask, s5m_clean.ask_vol, s5m_clean.ts())
    if len(price) == 0:
        return None, price, vol, ts
    w = _decay(ts, now, LEVEL_HALF_LIFE_H)
    return vw_quantile(price, vol * w * weight, q), price, vol, ts


# --- sizing ----------------------------------------------------------------

@dataclass(frozen=True)
class Sizing:
    """The result of ``size_qty``: the queue-share/limit-capped ``qty`` plus the
    conservative ``full_flow`` it was derived from. ``full_flow`` is exposed so
    the ``liquidity`` check can gate on the market measurement directly (not on
    the capped ``qty``), and so the shortlist can display it."""

    qty: int
    full_flow: float


def _conservative_flow(prices: np.ndarray, vols: np.ndarray, weights: np.ndarray,
                       level: float, side: Side, w_grid: float,
                       buckets_in_horizon: float) -> float:
    """Conservative capturable volume over the buy window on one side (Change 3).

    Takes a LOW quantile (``VOLUME_QUANTILE`` ~ Q25) of the recency-weighted
    per-bucket volume that traded at-or-better than ``level`` — a per-bucket level
    the market beats in most active buckets — then scales it to the horizon by the
    recency-weighted count of active buckets it expects there
    (``freq * buckets_in_horizon``, where ``freq`` is the capturable weight as a
    fraction of the full decayed grid ``w_grid``). This is the mean flow's
    ``capturable_weight / w_grid * buckets_in_horizon`` with the per-bucket MEAN
    replaced by its Q25 — a conservative haircut (the ``wilson_lower_bound``
    idea), not the mean the fill probabilities never assume. No flow at ``level``
    -> 0.0 (the liquidity gate then drops it)."""
    hit = prices <= level if side is Side.BID else prices >= level
    v, w = vols[hit], weights[hit]
    wsum = float(w.sum())
    if v.sum() <= 0 or wsum <= 0:
        return 0.0
    q = vw_quantile(v, w, VOLUME_QUANTILE)   # low per-active-bucket volume
    freq = wsum / w_grid                     # recency-weighted active fraction
    return q * freq * buckets_in_horizon


def size_qty(s: MarketSeries, buy: int, sell: int, window_h: float,
             now: float, cfg: Config, limit: int | None = None) -> Sizing:
    """Size the quote from a CONSERVATIVE volume (Change 3; the ONLY producer of
    ``Quote.qty``).

    ``_conservative_flow`` per side on the CLEANED data with vol*recency
    (VOLUME_HALF_LIFE_H, matched to the buy window) weights: a low quantile
    (``VOLUME_QUANTILE`` ~ Q25) of per-bucket capturable volume scaled to the
    horizon -> ``min(cap_buy, cap_sell)`` (the thinner side) = ``full_flow`` ->
    ``qty = min(limit, max(QUEUE_SHARE * full_flow, min(full_flow,
    IMPACT_FREE_UNITS)))``, then gold caps (in ``allocate``). Sizing on the Q25
    (not the mean) makes the quantity consistent with the Wilson-LCB fill
    probabilities — both are safe low numbers, so you size a quantity the market
    actually gives you in most windows.

    ``s`` is the CLEANED, lookback-sliced 5m series (the caller passes
    ``s5m.clean()``). ``window_h`` is the buy window (horizon_hours).

    NOTE (2026-08-13, still true): the "No flow -> 0" behaviour is load-bearing as
    a LIQUIDITY GATE, not just impact control — an item that barely trades at
    these levels sizes to 0 and is then rejected by the named ``liquidity`` check,
    so barely-traded junk (e.g. Topaz ring, 17% ask coverage) never reaches the
    leaderboard. A brief experiment sizing to the raw buy-limit removed this gate
    and surfaced exactly that junk; reverted. Keep sizing tied to realized flow.

    ``QUEUE_SHARE`` is the share of that conservative flow you win from other
    players; the ``IMPACT_FREE_UNITS`` floor keeps thin high-value gear at a small
    usable size below that share (``min(full_flow, IMPACT_FREE_UNITS)``).
    """
    total_buckets = max(int(LOOKBACK_HOURS / BUCKET_5M_HOURS), 1)
    buckets_in_horizon = window_h / BUCKET_5M_HOURS
    # Volume flow and its grid normalizer share VOLUME_HALF_LIFE_H (Change 3):
    # both weight per-bucket volume over the buy window, not the 1h price half-life.
    w_grid = _grid_decay_total(total_buckets, BUCKET_5M_HOURS, VOLUME_HALF_LIFE_H)

    bid_p, bid_v, bid_ts = _observed(s.bid, s.bid_vol, s.ts())
    ask_p, ask_v, ask_ts = _observed(s.ask, s.ask_vol, s.ts())
    w_bid = _decay(bid_ts, now, VOLUME_HALF_LIFE_H)
    w_ask = _decay(ask_ts, now, VOLUME_HALF_LIFE_H)
    cap_buy = _conservative_flow(bid_p, bid_v, w_bid, buy, Side.BID, w_grid,
                                 buckets_in_horizon)
    cap_sell = _conservative_flow(ask_p, ask_v, w_ask, sell, Side.ASK, w_grid,
                                  buckets_in_horizon)
    full_flow = min(cap_buy, cap_sell)
    # Below impact_free_units, size to the thinner side's FULL conservative flow;
    # the queue-share fraction only binds beyond that. No flow -> 0.
    flow_qty = max(QUEUE_SHARE * full_flow,
                   min(full_flow, IMPACT_FREE_UNITS))
    qty = int(min(limit, flow_qty)) if limit is not None else int(flow_qty)
    return Sizing(qty=qty, full_flow=full_flow)


# --- per-q pricing ---------------------------------------------------------

def _quote_at(item: ItemMeta, s5m_raw: MarketSeries, s5m_clean: MarketSeries,
              s1h_clean: MarketSeries, q: float, cfg: Config,
              now: float) -> Quote | None:
    """Price one plan at ``q``. Levels on CLEANED data; fill probabilities on
    RAW data (divergence #1). Returns ``None`` if net_unit <= 0 after tax."""
    buy_f, *_ = _clean_levels(s5m_clean, now, q, "bid")
    sell_f, *_ = _clean_levels(s5m_clean, now, 1 - q, "ask")
    if buy_f is None or sell_f is None:
        return None
    # OSRS prices are integers; floor the cleaned/VWAP float level to int. The
    # floor (not round) is INTENTIONAL, parity-gated behaviour — see
    # plans/refactor-review-findings.md #9. Do not switch to round() without
    # regenerating the golden masters and re-checking the calibration gate.
    buy = int(buy_f)
    sell = int(sell_f)
    tax = ge_tax(sell, item.id)
    net = sell - tax - buy
    if net <= 0:
        return None

    # Buy fill: P(bid touches buy within the buy window), RAW (Rule 3 / #1).
    p_buy = touch_within(s5m_raw, Side.BID, buy, cfg.horizon_hours, now)

    # Round-trip (sell | buy) series policy (ported from main):
    #   sell_window_h > 12  -> cleaned 1h series.
    #   otherwise           -> 5m raw, refit on cleaned 1h if the 5m result is
    #                          starved (n_conditioning < RT_MIN_CONDITIONING).
    sell_window_h = cfg.sell_window_hours
    if sell_window_h > LONG_SELL_WINDOW_H:
        rt = round_trip(s1h_clean, buy, sell, buy_window_h=cfg.horizon_hours, sell_window_h=sell_window_h, now=now)
    else:
        rt = round_trip(s5m_raw, buy, sell, buy_window_h=cfg.horizon_hours, sell_window_h=sell_window_h, now=now)
        if rt.n_conditioning < RT_MIN_CONDITIONING and len(s1h_clean):
            rt = round_trip(s1h_clean, buy, sell, buy_window_h=cfg.horizon_hours, sell_window_h=sell_window_h, now=now)

    # Sizing on the CLEANED, lookback-sliced 5m series (GE buy-limit applied).
    sizing = size_qty(s5m_clean, buy, sell, cfg.horizon_hours, now, cfg,
                      limit=item.limit)
    qty = sizing.qty

    # Expected slot occupancy: half the buy window while the buy fills, then the
    # (recency-median) hold on a successful sell, or the FULL sell window on a
    # failed sell. Same p_sell_lcb in the slot cost and the numerator. Missing
    # hold estimate -> conservatively the sell window.
    p_sell_lcb = rt.est.lcb
    eff_hold = rt.hold_h if rt.hold_h is not None else sell_window_h
    slot_hours = (cfg.horizon_hours / 2.0
                  + p_sell_lcb * eff_hold
                  + (1 - p_sell_lcb) * sell_window_h)

    return Quote(q=q, buy=buy, sell=sell, net_unit=float(net), qty=qty,
                 p_buy=p_buy, rt=rt, slot_hours=slot_hours,
                 full_flow=sizing.full_flow)


# --- OU / drift facts ------------------------------------------------------

def _ou_half_life(s5m_clean: MarketSeries, s1h_clean: MarketSeries):
    """Mean-reversion half-life. On >= OU_SPARSE_MIN_MIDS same-bucket 5m mids,
    fit on the 5m mid series; else on the cleaned 1h mid series (sparse 5m fits
    misread multi-hour gaps as adjacent steps). Matches main's OU-source split.
    Returns ``(half_life, source)``."""
    mid5 = s5m_clean.mid()
    mid5 = mid5[~np.isnan(mid5)]
    if len(mid5) >= OU_SPARSE_MIN_MIDS:
        return ou_half_life(mid5, BUCKET_5M_HOURS), "5m"
    mid1 = s1h_clean.mid()
    mid1 = mid1[~np.isnan(mid1)]
    return ou_half_life(mid1, 1.0), "1h"


def _drift_per_horizon(s1h_raw: MarketSeries, cfg: Config,
                       now: float) -> float | None:
    """Adverse-drift slope over the last DRIFT_WINDOW_HOURS of 1h mids
    (Theil-Sen), scaled to one horizon. ``None`` when < 8 points in the window
    (the check is then skipped/passed). Uses the RAW 1h mids where both sides
    traded, matching main's drift computation (main reads raw series_1h)."""
    cutoff = now - DRIFT_WINDOW_HOURS * 3600
    ts = s1h_raw.ts()
    both = (~np.isnan(s1h_raw.bid)) & (~np.isnan(s1h_raw.ask)) & (ts >= cutoff)
    if int(np.count_nonzero(both)) < 8:
        return None
    mids = (s1h_raw.bid[both] + s1h_raw.ask[both]) / 2.0
    ts_h = ts[both] / 3600.0
    slope = theil_sen_drift(mids, ts_h)
    return slope * cfg.horizon_hours


# --- the orchestrator ------------------------------------------------------

def evaluate(item: ItemMeta, s5m: MarketSeries, s1h: MarketSeries,
             latest: Latest | None, cfg: Config, now: float | None = None) -> Evaluation:
    """Compute ALL facts unconditionally, price a Quote per q, then run the
    declarative check table. ``s1h`` is the RAW ``to_1h()`` rollup; this
    composes ``.clean()`` where Rule 3 wants cleaned data.
    """
    now = now if now is not None else time.time()

    # Lookback-slice the 5m series to the estimation window (matches main's
    # clean_series windowing: buckets with ts >= now - lookback*3600).
    cutoff = now - LOOKBACK_HOURS * 3600
    s5m_win = s5m.slice(int(cutoff), int(now)) if len(s5m) else s5m
    s5m_clean = s5m_win.clean()
    s1h_clean = s1h.clean()

    cov_bid = _coverage(s5m_clean, "bid")
    cov_ask = _coverage(s5m_clean, "ask")
    max_frac = _max_bucket_vol_frac(s5m_clean)

    hl, ou_src = _ou_half_life(s5m_clean, s1h_clean)
    drift = _drift_per_horizon(s1h, cfg, now)

    # Price the q grid (best = argmax score over q that yields net_unit > 0).
    best: Quote | None = None
    for q in Q_GRID:
        quote = _quote_at(item, s5m_win, s5m_clean, s1h_clean, q, cfg, now)
        if quote is None:
            continue
        if best is None or quote.score > best.score:
            best = quote

    checks: list[Check] = []

    def add(name: str, passed: bool, detail: str) -> None:
        checks.append(Check(name, passed, detail))

    # -- data quality --
    add("coverage",
        cov_bid >= MIN_COVERAGE and cov_ask >= MIN_COVERAGE,
        f"bid={cov_bid:.2f} ask={cov_ask:.2f} (min {MIN_COVERAGE})")
    if latest is not None:
        stale_s = max(now - (latest.high_ts or 0), now - (latest.low_ts or 0))
        add("staleness", stale_s <= MAX_STALENESS_MIN * 60,
            f"oldest side {stale_s / 60:.0f}m ago (max {MAX_STALENESS_MIN:.0f}m)")
    add("volume_concentration", max_frac <= MAX_BUCKET_VOLUME_FRAC,
        f"max bucket = {max_frac:.0%} of window volume")

    # -- mean reversion --
    add("mean_reversion", hl is not None,
        (f"beta >= 0 or too little data (trending / random walk; {ou_src} fit)"
         if hl is None else f"half-life {hl:.2f}h ({ou_src} fit)"))
    if hl is not None:
        add("half_life", hl <= cfg.sell_window_hours,
            f"{hl:.2f}h vs sell window {cfg.sell_window_hours}h")

    # -- has data / positive net --
    has_bid = int(np.count_nonzero(~np.isnan(s5m_clean.bid))) > 0
    has_ask = int(np.count_nonzero(~np.isnan(s5m_clean.ask))) > 0
    if not (has_bid and has_ask):
        add("has_data", False, "one side has no cleaned buckets")
    elif best is None:
        add("positive_net", False, "no q in grid yields net_unit > 0 after tax")
    else:
        add("positive_net", True,
            f"q={best.q:.2f} buy={best.buy} sell={best.sell} net={best.net_unit:.0f}")
        # Explicit, named liquidity gate on the raw fillable flow (a market
        # measurement), NOT on the capped qty — so a future sizing change can't
        # silently drop this protection. `full_flow` is q-dependent and `best` is
        # chosen by score, so we gate the plan we'd actually run. At the 1.0
        # default this is a no-op vs the min_qty check below (qty rounds to 0
        # exactly when full_flow < 1); it becomes a real filter only if raised.
        add("liquidity", best.full_flow >= MIN_FILLABLE_FLOW,
            f"fillable {best.full_flow:.1f}/horizon (min {MIN_FILLABLE_FLOW})")
        add("min_qty", best.qty >= 1, f"qty={best.qty}")
        # Buy-limit-aware cycle gate (Change 2, 2026-08-15): floors on the
        # profit for one full buy-limit cycle, not one queue-share-capped
        # shard, so a fast thin-margin flip (e.g. Snakeskin bandana) isn't
        # dropped for looking small at `qty`. `min_profit_per_slot` keeps its
        # operator key but now means the per-cycle floor (see config.py).
        cycle_profit = best.cycle_profit(item.limit)
        add("min_profit", cycle_profit >= cfg.min_profit_per_slot,
            f"cycle profit {cycle_profit:,.0f} (min {cfg.min_profit_per_slot:,})")

        # -- adverse drift guard --
        if drift is None:
            add("drift_guard", True,
                f"insufficient 1h history in {DRIFT_WINDOW_HOURS:g}h window; skipped")
        else:
            add("drift_guard", drift >= -DRIFT_GUARD_FRAC * best.net_unit,
                f"drift {drift:+.1f} gp/horizon vs "
                f"-{DRIFT_GUARD_FRAC * best.net_unit:.1f} threshold")

        # -- divergence: /latest inside the 24h [Q05, Q95] band --
        if latest is not None and latest.low and latest.high:
            lo_band = (_raw_quantile(s5m_clean, "bid", 0.05),
                       _raw_quantile(s5m_clean, "bid", 0.95))
            hi_band = (_raw_quantile(s5m_clean, "ask", 0.05),
                       _raw_quantile(s5m_clean, "ask", 0.95))
            ok = (lo_band[0] <= latest.low <= lo_band[1]
                  and hi_band[0] <= latest.high <= hi_band[1])
            add("divergence", ok,
                f"latest low={latest.low} in {lo_band}, "
                f"high={latest.high} in {hi_band}")

    return Evaluation(
        item=item, half_life_h=hl, ou_source=ou_src,
        drift_per_horizon=drift, coverage_bid=cov_bid, coverage_ask=cov_ask,
        best=best, checks=checks,
        latest_high=latest.high if latest is not None else None,
        latest_low=latest.low if latest is not None else None)


def _coverage(s_clean: MarketSeries, side: Side) -> float:
    """Coverage = observed buckets / expected buckets over the lookback window,
    matching main's ``len(prices)/total_buckets``. The dense grid may be shorter
    than the full lookback (the item's data starts partway in), so the
    denominator is the FULL lookback bucket count, not ``len(grid)``."""
    total_buckets = max(int(LOOKBACK_HOURS / BUCKET_5M_HOURS), 1)
    arr = s_clean.bid if side == "bid" else s_clean.ask
    vol = s_clean.bid_vol if side == "bid" else s_clean.ask_vol
    observed = int(np.count_nonzero((~np.isnan(arr)) & (vol >= 1)))
    return observed / total_buckets


def _max_bucket_vol_frac(s_clean: MarketSeries) -> float:
    """Largest single-bucket share of total (bid+ask) cleaned volume."""
    bid_p, bid_v, bid_t = _observed(s_clean.bid, s_clean.bid_vol, s_clean.ts())
    ask_p, ask_v, ask_t = _observed(s_clean.ask, s_clean.ask_vol, s_clean.ts())
    total_vol = float(bid_v.sum() + ask_v.sum())
    if total_vol <= 0:
        return 0.0
    by_bucket: dict[float, float] = {}
    for t, v in list(zip(bid_t, bid_v)) + list(zip(ask_t, ask_v)):
        by_bucket[t] = by_bucket.get(t, 0.0) + v
    return max(by_bucket.values()) / total_vol if by_bucket else 0.0


def _raw_quantile(s_clean: MarketSeries, side: Side, q: float) -> float:
    """Unweighted volume-weighted quantile on the cleaned side (main's
    ``vw_quantile(prices, vols, q)`` for the divergence band — no recency)."""
    if side == "bid":
        price, vol, _ = _observed(s_clean.bid, s_clean.bid_vol, s_clean.ts())
    else:
        price, vol, _ = _observed(s_clean.ask, s_clean.ask_vol, s_clean.ts())
    if len(price) == 0:
        return 0.0
    return vw_quantile(price, vol, q)


# --- holdings sell advice --------------------------------------------------

def advise_holding(item: ItemMeta, s5m: MarketSeries, s1h: MarketSeries,
                   holding, cfg: Config, now: float | None = None) -> SellAdvice:
    """Holdings SELL advice for ``flip run``. Sell-side probability via
    ``touch_within`` on the ask (divergence #6 — main used
    ``fill_probability(touch_fraction(...), ...)`` with rho, deleted here).

    Levels on the CLEANED ask with vol*recency (LEVEL_HALF_LIFE_H) weights, like
    main. Picks the q maximizing ``net * p_sell`` over the grid.
    """
    now = now if now is not None else time.time()
    adv_name = item.name
    cutoff = now - LOOKBACK_HOURS * 3600
    s5m_win = s5m.slice(int(cutoff), int(now)) if len(s5m) else s5m
    s5m_clean = s5m_win.clean()
    ask_p, ask_v, ask_ts = _observed(s5m_clean.ask, s5m_clean.ask_vol, s5m_clean.ts())
    if len(ask_p) == 0:
        return SellAdvice(id=holding.id, name=adv_name, qty=holding.qty,
                          avg_cost=holding.avg_cost, no_data=True)
    best = None
    for q in Q_GRID:
        sell_f, *_ = _clean_levels(s5m_clean, now, 1 - q, "ask")
        sell = int(sell_f)  # floor to int price — intentional; see #9 above
        net = sell - ge_tax(sell, holding.id)
        p_sell = touch_within(s5m_win, Side.ASK, sell, cfg.horizon_hours, now).p
        ev = net * p_sell
        if best is None or ev > best[0]:
            best = (ev, sell, net, p_sell)
    _, ask, net_unit, p_fill_sell = best
    return SellAdvice(
        id=holding.id, name=adv_name, qty=holding.qty, avg_cost=holding.avg_cost,
        ask=ask, net_unit=net_unit, p_fill_sell=p_fill_sell,
        underwater=net_unit < holding.avg_cost, no_data=False)


# --- allocation ------------------------------------------------------------

def cap_quote_to_budget(ev: Evaluation, quote: Quote, budget: int, cfg: Config,
                         limit: int | None = None) -> Quote | None:
    """Scale `quote` down to fit `budget` gold AND `limit` units if needed,
    re-checking the per-cycle `min_profit_per_slot` floor (`Quote.
    cycle_profit`, evaluated against `limit`) after any scale-down -- this
    floor judges the item's cycle capacity, not the scaled qty, so it must be
    re-derived from `out`, not `quote`.

    `limit` defaults to `ev.item.limit` (the item's full static buy limit) --
    a no-op for existing callers, since `quote.qty` is already `<= ev.item.
    limit` by construction (`size_qty` caps it upstream in `evaluate()`).
    Live callers pass the operator's REMAINING buy-limit capacity (full limit
    minus units already bought in the trailing 4h window, from
    `flip.tradelog.offers.OfferStore.recent_buy_qty_by_item`), so a
    suggestion never exceeds what the GE will actually still let them buy.

    Returns `quote` unchanged (same object) if it already fits both `budget`
    and `limit`. Returns a `dataclasses.replace`d COPY (never mutates
    `quote`) if it needs scaling and the scaled-down quote still clears the
    cycle-profit floor. Returns `None` if it doesn't fit at all (scales to
    qty < 1) or the scaled-down quote fails the recheck.

    Shared by `allocate` (per-row cap vs the full budget), `allocate_live`
    (per-row cap vs a running live balance), and `/api/quote/{item_id}`
    (cap vs live `remaining_gold`, single item, no running balance) -- one
    cap-then-recheck rule, not three copies of it.
    """
    if limit is None:
        limit = ev.item.limit
    out = quote
    capped = False
    if out.qty > limit:
        if limit < 1:
            return None
        out = dataclasses.replace(out, qty=limit)
        capped = True
    if out.buy * out.qty > budget:
        new_qty = budget // out.buy if out.buy > 0 else 0
        if new_qty < 1:
            return None
        out = dataclasses.replace(out, qty=new_qty)
        capped = True
    if capped and out.cycle_profit(limit) < cfg.min_profit_per_slot:
        return None
    return out


def allocate(evals: list[Evaluation], cfg: Config,
             recent_buys: dict[int, int] | None = None) -> list[tuple[Evaluation, Quote]]:
    """Rank passing items by gp/slot-hour, sizing each independently vs full gold.

    This is a *browse leaderboard*, not a joint slot allocation (see
    tuning/CHANGELOG.md 2026-08-13): every row is sized against the FULL
    ``available_gold`` as if it were the only trade, so one item's capital is
    never subtracted from another's. The operator reads the ranked list and
    picks which rows to actually run. Consequences vs the old greedy allocator:
      * no cross-item budget deduction — rows are never dropped because an
        earlier (pricier) pick "spent" the gold;
      * no ``n_slots`` cap and no category diversification cap — the caller
        truncates to ``shortlist_size``;
      * the only gold constraint is per-item: a single row can't cost more than
        ``available_gold``, so ``qty`` is scaled down to ``available_gold //
        buy`` when the full participation-sized order won't fit.

    ``recent_buys`` (item_id -> units already bought in the trailing 4h
    window) is ``None`` by default — the browse leaderboard's own hypothetical
    "if this were your only trade" view, sized to the item's FULL buy limit
    regardless of what you've actually bought recently, same as it already
    ignores your current gold/slots. Live callers (``allocate_live``, and
    ``flip run --live`` indirectly through it) pass real recent-purchase data
    so each row's buy-limit cap reflects what's ACTUALLY still purchasable.

    Returns ``(Evaluation, chosen Quote)`` pairs — the item->quote linkage is
    part of the return, so callers never re-pair by identity or value. The Quote
    is a scaled COPY (``dataclasses.replace``) for gold-scaled picks; the inputs
    are NEVER mutated. ``min_profit_per_slot`` is a gp floor on the per-cycle
    LCB profit (``Quote.cycle_profit``, Change 2), re-checked after any
    scale-down.
    """
    budget = int(cfg.available_gold)
    picked: list[tuple[Evaluation, Quote]] = []

    # Apply the per-item gold cap FIRST, then rank — so the leaderboard is
    # ordered by the gp/slot-hour you can ACTUALLY realize with your gold, not
    # by the (larger) full-buy-limit score. An expensive item you can only
    # partly afford is correctly demoted below a cheaper one you can fully
    # deploy into. e_profit and score scale linearly with qty; slot_hours is
    # qty-independent, so scaling qty scales the score proportionally.
    for ev in evals:
        if ev.rejected is not None or ev.best is None:
            continue
        limit = None
        if recent_buys is not None:
            limit = max(0, ev.item.limit - recent_buys.get(ev.item.id, 0))
        out = cap_quote_to_budget(ev, ev.best, budget, cfg, limit=limit)
        if out is None:
            continue
        picked.append((ev, out))

    picked.sort(key=lambda t: t[1].score, reverse=True)
    return picked


def allocate_live(evals: list[Evaluation], cfg: Config, remaining_gold: int,
                   remaining_slots: int,
                   recent_buys: dict[int, int] | None = None) -> list[tuple[Evaluation, Quote]]:
    """Session mode: a real shopping list sized to fit TOGETHER in what's
    actually left right now, for the RuneLite-plugin workflow of walking down
    the list placing trades one at a time.

    `allocate` (the default `flip run` output) is deliberately a *browse*
    leaderboard: every row sized independently against the FULL budget, with
    no cross-item deduction, because a joint allocator that depletes gold
    across rows starves out good-but-not-top-ranked items from view (see
    tuning/CHANGELOG.md 2026-08-13 -- a 7.56M top pick exhausted an 8.5M
    budget in ~3 slots and hid everything else by budget contention, not
    score). That failure mode is exactly the DESIRED behaviour here: the
    operator is actively spending real gold and filling real slots as they go,
    so row 5 should reflect what's actually still affordable after rows 1-4,
    not a hypothetical fresh budget.

    `remaining_gold`/`remaining_slots` are the caller's LIVE numbers (e.g.
    `cfg.available_gold`/`cfg.n_slots` minus gold and slots already tied up in
    open GE offers, from `flip.tradelog.offers`) -- resolved once, before
    scoring/ranking, so the whole shortlist reflects real capacity "from the
    beginning" rather than a post-hoc filter. `cfg` itself (and hence
    `allocate`'s browse mode) is never mutated. `recent_buys` (item_id ->
    units already bought in the trailing 4h window, from `OfferStore.
    recent_buy_qty_by_item`) additionally caps each row to the buy limit
    capacity ACTUALLY still available -- passed straight through to `allocate`
    (the ranking pass) so an item you've mostly already bought is correctly
    demoted, not just capped after the fact.

    Ranks by the achievable score against `remaining_gold`/`recent_buys` (same
    per-item cap-then-rank logic as `allocate`, just against the live budget
    instead of the full one), then walks that ranking top-down, deducting
    each pick's capital from a running gold balance and one slot from a
    running slot count, re-capping/dropping a row if it no longer fits what's
    left after earlier picks. Stops once slots or gold run out.
    """
    ranked = allocate(evals, dataclasses.replace(cfg, available_gold=remaining_gold),
                       recent_buys=recent_buys)
    picked: list[tuple[Evaluation, Quote]] = []
    gold = remaining_gold
    slots = remaining_slots
    for ev, quote in ranked:
        if slots <= 0 or gold <= 0:
            break
        limit = None
        if recent_buys is not None:
            limit = max(0, ev.item.limit - recent_buys.get(ev.item.id, 0))
        out = cap_quote_to_budget(ev, quote, gold, cfg, limit=limit)
        if out is None:
            continue
        picked.append((ev, out))
        gold -= out.buy * out.qty
        slots -= 1
    return picked
