"""Pipeline: prefilter → clean → estimate → score → risk filters → allocation."""

from __future__ import annotations

import time
from dataclasses import dataclass, field

import numpy as np

from .config import Config
from .model import (
    capturable_volume,
    censor_safe_grid,
    decay_weights,
    fill_probability,
    ge_tax,
    grid_decay_total,
    hampel_mask,
    expected_hold_hours,
    ou_half_life,
    overlap_capped_n_eff,
    round_trip_conditioning,
    round_trip_fraction,
    start_span_hours,
    theil_sen_drift,
    touch_fraction,
    vw_quantile,
    wilson_lower_bound,
    window_touch_fraction,
)

BUCKET_5M_HOURS = 5 / 60
BUCKET_5M_SECONDS = 300
BUCKET_1H_SECONDS = 3600

# Below this many censor-safe conditioning buckets on the 5m series, the
# round-trip estimate is refit on the coarser (but longer-reaching, less
# right-censored) 1h series.
_MIN_ROUND_TRIP_CONDITIONING = 8


def _clean_1h_side(series_1h: list[dict], price_key: str, vol_key: str,
                   cfg: Config) -> tuple[np.ndarray, np.ndarray]:
    """Clean one side of the 1h series like clean_series does the 5m side:
    non-null price, volume >= 1, then Hampel. Returns (prices, ts)."""
    rows = [b for b in series_1h
            if b.get(price_key) is not None and (b.get(vol_key) or 0) >= 1]
    prices = np.array([b[price_key] for b in rows], dtype=float)
    ts = np.array([b["timestamp"] for b in rows], dtype=float)
    if len(prices):
        mask = hampel_mask(prices, cfg.hampel_window, cfg.hampel_k)
        prices, ts = prices[mask], ts[mask]
    return prices, ts

# Name-suffix families for the diversification cap. /mapping has no category
# field, so this is a heuristic: bulk commodities that crash together share a
# last word. Items outside these families are never capped.
_FAMILIES = {
    "seed", "herb", "rune", "ore", "bar", "logs", "bolts", "arrow", "arrows",
    "dart", "hide", "leather", "bones", "essence", "shard", "uncut", "gem",
}


def categorize(name: str) -> str | None:
    tokens = name.lower().replace("(", " ").replace(")", " ").split()
    if not tokens:
        return None
    if tokens[-1].isdigit() and len(tokens) > 1:  # potions: "Prayer potion(4)"
        return "potion"
    if tokens[-1] in _FAMILIES:
        return tokens[-1]
    if tokens[0] in ("grimy", "clean") and len(tokens) > 1:
        return "herb"
    return None


# ---------------------------------------------------------------------------
# Prefilter
# ---------------------------------------------------------------------------

def prefilter(mapping: list[dict], one_hour: dict, cfg: Config) -> list[dict]:
    """Coarse cut of the full market down to items worth a timeseries fetch."""
    out = []
    blacklist = set(cfg.blacklist_ids)
    for item in mapping:
        item_id = item["id"]
        limit = item.get("limit")
        if item_id in blacklist or not limit or limit <= 0:
            continue
        if item.get("members", False) and not cfg.members:
            continue
        h = one_hour.get(str(item_id))
        if not h:
            continue
        high, low = h.get("avgHighPrice"), h.get("avgLowPrice")
        vol = (h.get("highPriceVolume") or 0) + (h.get("lowPriceVolume") or 0)
        if not high or not low or low <= 0:
            continue
        if vol < cfg.min_hourly_volume:
            continue
        # Gate on gp of gross edge flowing per hour, not raw volume: a 25%-spread
        # item trading 15/h carries far more capturable edge than a 2%-spread
        # item trading 500/h.
        edge_gp = high - low - high * cfg.tax_rate
        if vol * edge_gp < cfg.min_hourly_edge_gp:
            continue
        if (high - low) / low < cfg.tax_rate + cfg.min_edge:
            continue
        if limit * low > cfg.available_gold * cfg.max_position_frac:
            continue
        out.append({**item, "spread_1h": (high - low) / low, "vol_1h": vol,
                    "edge_flow": vol * edge_gp})
    # If still too many, keep the most edge-rich in gp terms.
    out.sort(key=lambda x: x["edge_flow"], reverse=True)
    return out[: cfg.max_prefilter_items]


# ---------------------------------------------------------------------------
# Cleaning
# ---------------------------------------------------------------------------

@dataclass
class CleanedSeries:
    total_buckets: int                # expected 5m buckets in the lookback window
    bid_prices: np.ndarray            # cleaned avgLowPrice (what you buy into)
    bid_vols: np.ndarray
    bid_ts: np.ndarray
    ask_prices: np.ndarray            # cleaned avgHighPrice (what you sell into)
    ask_vols: np.ndarray
    ask_ts: np.ndarray
    mid: np.ndarray                   # cleaned mid where both sides present
    coverage_bid: float
    coverage_ask: float
    max_bucket_vol_frac: float


def clean_series(series_5m: list[dict], cfg: Config, now: float | None = None) -> CleanedSeries:
    now = now if now is not None else time.time()
    cutoff = now - cfg.lookback_hours * 3600
    window = [b for b in series_5m if b["timestamp"] >= cutoff]
    total_buckets = max(int(cfg.lookback_hours / BUCKET_5M_HOURS), 1)

    def side(price_key: str, vol_key: str):
        rows = [b for b in window if b.get(price_key) is not None and (b.get(vol_key) or 0) >= 1]
        prices = np.array([b[price_key] for b in rows], dtype=float)
        vols = np.array([b[vol_key] for b in rows], dtype=float)
        ts = np.array([b["timestamp"] for b in rows], dtype=float)
        if len(prices):
            mask = hampel_mask(prices, cfg.hampel_window, cfg.hampel_k)
            prices, vols, ts = prices[mask], vols[mask], ts[mask]
        return prices, vols, ts

    bid_p, bid_v, bid_t = side("avgLowPrice", "lowPriceVolume")
    ask_p, ask_v, ask_t = side("avgHighPrice", "highPriceVolume")

    # Mid series where both cleaned sides exist in the same bucket.
    bid_by_t = dict(zip(bid_t, bid_p))
    mid = np.array(
        [(bid_by_t[t] + p) / 2 for t, p in zip(ask_t, ask_p) if t in bid_by_t], dtype=float
    )

    total_vol = float(bid_v.sum() + ask_v.sum())
    by_bucket: dict[float, float] = {}
    for t, v in list(zip(bid_t, bid_v)) + list(zip(ask_t, ask_v)):
        by_bucket[t] = by_bucket.get(t, 0.0) + v
    max_frac = max(by_bucket.values()) / total_vol if total_vol > 0 else 0.0

    return CleanedSeries(
        total_buckets=total_buckets,
        bid_prices=bid_p, bid_vols=bid_v, bid_ts=bid_t,
        ask_prices=ask_p, ask_vols=ask_v, ask_ts=ask_t,
        mid=mid,
        coverage_bid=len(bid_p) / total_buckets,
        coverage_ask=len(ask_p) / total_buckets,
        max_bucket_vol_frac=max_frac,
    )


# ---------------------------------------------------------------------------
# Evaluation
# ---------------------------------------------------------------------------

@dataclass
class Candidate:
    id: int
    name: str
    limit: int
    buy_price: int = 0
    sell_price: int = 0
    qty: int = 0
    net_unit: float = 0.0
    e_profit: float = 0.0            # LCB-based expected profit (gp)
    score: float = 0.0               # gp per slot-hour — the ranking objective
    p_fill_buy: float = 0.0          # point estimate P(buy) — calibration judged on this
    p_fill_sell: float = 0.0         # point estimate P(sell|buy)
    p_fill_buy_lcb: float = 0.0      # Wilson LCB used for ranking/allocation
    p_fill_sell_lcb: float = 0.0
    n_eff_buy: float = 0.0           # overlap-capped effective sample size (buy)
    n_eff_sell: float = 0.0
    expected_hold_h: float | None = None  # recency-wtd median buy→sell hold (h)
    slot_hours: float = 0.0          # expected slot occupancy (h) for ranking
    q: float = 0.0
    half_life_h: float | None = None
    drift_per_horizon: float = 0.0
    category: str | None = None
    checks: list[tuple[str, bool, str]] = field(default_factory=list)
    rejected: str | None = None

    @property
    def capital(self) -> int:
        return self.buy_price * self.qty

    @property
    def wiki_url(self) -> str:
        return f"https://prices.runescape.wiki/osrs/item/{self.id}"

    def check(self, name: str, passed: bool, detail: str = "") -> bool:
        self.checks.append((name, passed, detail))
        if not passed and self.rejected is None:
            self.rejected = name
        return passed


def evaluate_item(
    item: dict,
    cleaned: CleanedSeries,
    series_1h: list[dict],
    latest_entry: dict | None,
    cfg: Config,
    now: float | None = None,
) -> Candidate:
    now = now if now is not None else time.time()
    cand = Candidate(id=item["id"], name=item["name"], limit=item["limit"],
                     category=categorize(item["name"]))
    exempt = frozenset(cfg.tax_exempt_item_ids)

    # -- data quality -------------------------------------------------------
    cand.check(
        "coverage",
        cleaned.coverage_bid >= cfg.min_coverage and cleaned.coverage_ask >= cfg.min_coverage,
        f"bid={cleaned.coverage_bid:.2f} ask={cleaned.coverage_ask:.2f} (min {cfg.min_coverage})",
    )
    # `latest_entry` is only available in the live pipeline (`/latest` has no
    # history). When it's genuinely absent from a live `/latest` response
    # (item missing from that payload) the caller passes an empty dict `{}`,
    # which still fails the check below; `None` means "no /latest snapshot
    # to check at all" (the backtest replay path, which has no live-freshness
    # signal by construction) and the check is skipped rather than failed.
    if latest_entry is not None:
        stale_s = max(now - (latest_entry.get("highTime") or 0),
                      now - (latest_entry.get("lowTime") or 0))
        cand.check("staleness", stale_s <= cfg.max_staleness_min * 60,
                   f"oldest side {stale_s / 60:.0f}m ago (max {cfg.max_staleness_min:.0f}m)")
    cand.check("volume_concentration",
               cleaned.max_bucket_vol_frac <= cfg.max_bucket_volume_frac,
               f"max bucket = {cleaned.max_bucket_vol_frac:.0%} of window volume")

    # -- mean reversion ------------------------------------------------------
    # The 5m mid only exists where both sides traded in the same bucket; on
    # illiquid items that leaves a few points with multi-hour gaps that
    # np.diff would treat as adjacent 5-minute steps — a structurally invalid
    # AR(1). Below ou_sparse_min_mids, fit on the 1h mid series instead:
    # hourly buckets aggregate ~12x more trades, so both sides are almost
    # always present and steps are genuinely adjacent.
    if len(cleaned.mid) >= cfg.ou_sparse_min_mids:
        hl, ou_src = ou_half_life(cleaned.mid, BUCKET_5M_HOURS), "5m"
    else:
        mid_1h = np.array([(b["avgHighPrice"] + b["avgLowPrice"]) / 2
                           for b in series_1h
                           if b.get("avgHighPrice") and b.get("avgLowPrice")],
                          dtype=float)
        if len(mid_1h):
            mid_1h = mid_1h[hampel_mask(mid_1h, cfg.hampel_window, cfg.hampel_k)]
        hl, ou_src = ou_half_life(mid_1h, 1.0), "1h"
    cand.half_life_h = hl
    cand.check("mean_reversion", hl is not None,
               f"β >= 0 or too little data (trending / random walk; {ou_src} fit)"
               if hl is None else f"half-life {hl:.2f}h ({ou_src} fit)")
    if hl is not None:
        # The position may take the whole sell window to revert, not just the
        # buy window — gate against sell_window_hours, not horizon_hours.
        cand.check("half_life", hl <= cfg.sell_window_hours,
                   f"{hl:.2f}h vs sell window {cfg.sell_window_hours}h")

    if len(cleaned.bid_prices) == 0 or len(cleaned.ask_prices) == 0:
        cand.check("has_data", False, "one side has no cleaned buckets")
        return cand

    # -- level estimation + q grid search ------------------------------------
    # Recency decay: recent buckets dominate levels, touch probs, and flow, so
    # the plan tracks where the market is now rather than the 24h average.
    buckets_in_horizon = cfg.horizon_hours / BUCKET_5M_HOURS
    # Two windows now (Phase 3): the buy fill is estimated over the buy window
    # (horizon_hours), the round-trip sell over the longer sell window
    # (sell_window_hours). Both windowed estimators weight their start
    # populations by recency with a half-life equal to their own window length
    # (not recency_half_life_hours, which weights *levels* only).
    buy_window_buckets_5m = max(1, int(round(cfg.horizon_hours / BUCKET_5M_HOURS)))
    # Sell-side round-trip window. When the sell window is longer than 12h the
    # 5m series is too short to be censor-safe over it (a 24h lookback leaves
    # almost no start point with a full window after it), so estimate on the
    # cleaned 1h series; otherwise keep 5m (with the Phase-1 starved-set fallback).
    sell_on_1h = cfg.sell_window_hours > 12
    sell_window_buckets_5m = max(1, int(round(cfg.sell_window_hours / BUCKET_5M_HOURS)))
    sell_window_buckets_1h = max(1, int(round(cfg.sell_window_hours)))
    buy_fill_hl = cfg.horizon_hours       # window-length half-life, buy side
    sell_fill_hl = cfg.sell_window_hours  # window-length half-life, sell side
    hl_w = cfg.recency_half_life_hours
    w_bid = decay_weights(cleaned.bid_ts, now, hl_w)
    w_ask = decay_weights(cleaned.ask_ts, now, hl_w)
    w_grid = grid_decay_total(cleaned.total_buckets, BUCKET_5M_HOURS, hl_w)

    # Start-point weights for window_touch_fraction (buy side), aligned to the
    # censor-safe grid over the buy window (half-life = buy window length).
    bid_start_grid = censor_safe_grid(cleaned.bid_ts, buy_window_buckets_5m, BUCKET_5M_SECONDS)
    bid_start_w = decay_weights(bid_start_grid, now, buy_fill_hl) if len(bid_start_grid) else None
    # Conditioning weights for round_trip_fraction (sell side), aligned to the
    # full bid series (the estimator applies the touched + censor-safe masks
    # itself); half-life = sell window length.
    bid_cond_w = decay_weights(cleaned.bid_ts, now, sell_fill_hl)

    # 1h series (cleaned per-side): the primary round-trip series when the sell
    # window is long, and the Phase-1 fallback when the 5m conditioning set is
    # starved by right-censoring.
    bid1h_p, bid1h_ts = _clean_1h_side(series_1h, "avgLowPrice", "lowPriceVolume", cfg)
    ask1h_p, ask1h_ts = _clean_1h_side(series_1h, "avgHighPrice", "highPriceVolume", cfg)
    bid1h_cond_w = decay_weights(bid1h_ts, now, sell_fill_hl) if len(bid1h_ts) else None
    has_1h = bool(len(bid1h_ts) and len(ask1h_ts))

    # Overlap-capped ESS for the buy side is q-independent: the censor-safe
    # start grid and its weights don't move with the level. window == horizon.
    buy_span_h = start_span_hours(bid_start_grid)
    n_eff_buy = overlap_capped_n_eff(bid_start_w, buy_span_h, cfg.horizon_hours)

    best = None
    for q in cfg.q_grid:
        buy = int(vw_quantile(cleaned.bid_prices, cleaned.bid_vols * w_bid, q))
        sell = int(vw_quantile(cleaned.ask_prices, cleaned.ask_vols * w_ask, 1 - q))
        tax = ge_tax(sell, cand.id, cfg.tax_rate, cfg.tax_cap_per_item,
                     cfg.tax_min_price, exempt)
        net = sell - tax - buy
        if net <= 0:
            continue
        # Windowed fill estimators (rho / fill_probability no longer in the
        # scoring path). p_buy: P(bid touches buy within the buy window).
        # p_sell: P(ask touches sell within the SELL window | bid touched buy)
        # — the identical sequential event the grader scores.
        p_buy, _n_buy = window_touch_fraction(
            cleaned.bid_prices, cleaned.bid_ts, buy, "buy",
            buy_window_buckets_5m, BUCKET_5M_SECONDS, weights=bid_start_w)
        # Round-trip series choice: the cleaned 1h series when the sell window
        # is long (a 1h *average* touching the level is a stricter event than the
        # grader's 5m average, so long-window predictions run conservative — this
        # is expected, per the Phase 3 spec, and not corrected for). Otherwise
        # 5m, with the Phase-1 starved-conditioning fallback to 1h.
        if sell_on_1h and has_1h:
            rt_args = (bid1h_p, bid1h_ts, ask1h_p, ask1h_ts,
                       sell_window_buckets_1h, BUCKET_1H_SECONDS, bid1h_cond_w)
            cond_args = (bid1h_p, bid1h_ts, ask1h_ts,
                         sell_window_buckets_1h, BUCKET_1H_SECONDS, bid1h_cond_w)
        else:
            rt_args = (cleaned.bid_prices, cleaned.bid_ts,
                       cleaned.ask_prices, cleaned.ask_ts,
                       sell_window_buckets_5m, BUCKET_5M_SECONDS, bid_cond_w)
            cond_args = (cleaned.bid_prices, cleaned.bid_ts, cleaned.ask_ts,
                         sell_window_buckets_5m, BUCKET_5M_SECONDS, bid_cond_w)
        (rt_bidp, rt_bidts, rt_askp, rt_askts, rt_wb, rt_bs, rt_w) = rt_args
        p_sell, n_cond = round_trip_fraction(
            rt_bidp, rt_bidts, rt_askp, rt_askts, buy, sell,
            rt_wb, rt_bs, weights=rt_w)
        sell_ts, sell_w = round_trip_conditioning(*cond_args[:3], buy, *cond_args[3:])
        # 5m starved-set fallback to 1h (only relevant on the 5m path).
        if (not sell_on_1h and n_cond < _MIN_ROUND_TRIP_CONDITIONING and has_1h):
            p_sell, n_cond = round_trip_fraction(
                bid1h_p, bid1h_ts, ask1h_p, ask1h_ts, buy, sell,
                sell_window_buckets_1h, BUCKET_1H_SECONDS, weights=bid1h_cond_w)
            sell_ts, sell_w = round_trip_conditioning(
                bid1h_p, bid1h_ts, ask1h_ts, buy,
                sell_window_buckets_1h, BUCKET_1H_SECONDS, weights=bid1h_cond_w)
            rt_bidp, rt_bidts, rt_askp, rt_askts, rt_wb, rt_bs, rt_w = (
                bid1h_p, bid1h_ts, ask1h_p, ask1h_ts,
                sell_window_buckets_1h, BUCKET_1H_SECONDS, bid1h_cond_w)
        # Sell-side ESS window is now the sell window (not the buy horizon).
        n_eff_sell = overlap_capped_n_eff(
            sell_w, start_span_hours(sell_ts), cfg.sell_window_hours)
        # Recency-weighted median hold (buy-touch → first sell-touch) among the
        # successful conditioning outcomes, on whichever series was scored.
        hold_h = expected_hold_hours(
            rt_bidp, rt_bidts, rt_askp, rt_askts, buy, sell,
            rt_wb, rt_bs, weights=rt_w)
        # Lower confidence bounds: rank on a conservative EV so an over-lucky
        # estimate built on a handful of effective observations can't win
        # (winner's curse). Point estimates are kept for calibration/journal.
        p_buy_lcb = wilson_lower_bound(p_buy, n_eff_buy)
        p_sell_lcb = wilson_lower_bound(p_sell, n_eff_sell)
        # Only volume trading at-or-better than each level is interceptable;
        # the round trip is capped by the thinner of the two sides. Decayed
        # volume / decayed grid weight = recency-weighted volume per bucket.
        cap_buy = capturable_volume(cleaned.bid_prices, cleaned.bid_vols * w_bid, buy, "buy")
        cap_sell = capturable_volume(cleaned.ask_prices, cleaned.ask_vols * w_ask, sell, "sell")
        full_flow = min(cap_buy, cap_sell) / w_grid * buckets_in_horizon
        # Participation guards against moving the market, which is an issue of
        # absolute size, not share: a handful of gear units is invisible to the
        # book even if it's 100% of that hour's flow. Below impact_free_units,
        # size up to the thinner side's full capturable flow; the participation
        # fraction only binds beyond that. No flow at the level still means 0.
        flow_qty = max(cfg.participation * full_flow,
                       min(full_flow, cfg.impact_free_units))
        qty = int(min(cand.limit, flow_qty))
        # LCB-based expected profit (still the numerator).
        e_profit_lcb = net * qty * p_buy_lcb * p_sell_lcb
        # Expected slot occupancy in hours. The slot is held on average half the
        # buy window while the buy fills, then either the (recency-median) hold
        # on a successful sell, or the FULL sell window on a failed sell — a
        # position that never sells occupies the slot until the operator gives
        # up. Same p_sell_lcb as the numerator so a shaky sell is penalised in
        # both places. Missing hold estimate → conservatively use the sell window.
        eff_hold = hold_h if hold_h is not None else cfg.sell_window_hours
        slot_hours = (cfg.horizon_hours / 2
                      + p_sell_lcb * eff_hold
                      + (1 - p_sell_lcb) * cfg.sell_window_hours)
        # Rank/allocate on gp per slot-hour: the binding constraint is GE slots,
        # so a fast modest flip can beat a slow fat one.
        score = e_profit_lcb / slot_hours if slot_hours > 0 else 0.0
        if best is None or score > best[0]:
            best = (score, e_profit_lcb, q, buy, sell, net, qty, p_buy, p_sell,
                    p_buy_lcb, p_sell_lcb, n_eff_buy, n_eff_sell, hold_h, slot_hours)

    if best is None:
        cand.check("positive_net", False, "no q in grid yields net_unit > 0 after tax")
        return cand

    cand.score, cand.e_profit, cand.q, cand.buy_price, cand.sell_price, \
        cand.net_unit, cand.qty, cand.p_fill_buy, cand.p_fill_sell, \
        cand.p_fill_buy_lcb, cand.p_fill_sell_lcb, \
        cand.n_eff_buy, cand.n_eff_sell, cand.expected_hold_h, cand.slot_hours = best
    cand.check("positive_net", True,
               f"q={cand.q:.2f} buy={cand.buy_price} sell={cand.sell_price} net={cand.net_unit:.0f}")
    cand.check("min_qty", cand.qty >= 1, f"qty={cand.qty}")
    cand.check("min_profit", cand.e_profit >= cfg.min_profit_per_slot,
               f"expected profit {cand.e_profit:,.0f} (min {cfg.min_profit_per_slot:,})")

    # -- adverse drift guard (recent 1h mids, Theil–Sen) ----------------------
    cutoff = now - cfg.drift_window_hours * 3600
    rows = [b for b in series_1h
            if b["timestamp"] >= cutoff
            and b.get("avgHighPrice") is not None and b.get("avgLowPrice") is not None]
    if len(rows) >= 8:
        mids = np.array([(b["avgHighPrice"] + b["avgLowPrice"]) / 2 for b in rows])
        ts_h = np.array([b["timestamp"] / 3600 for b in rows])
        slope = theil_sen_drift(mids, ts_h)
        cand.drift_per_horizon = slope * cfg.horizon_hours
        cand.check("drift_guard",
                   cand.drift_per_horizon >= -cfg.drift_guard_frac * cand.net_unit,
                   f"drift {cand.drift_per_horizon:+.1f} gp/horizon vs "
                   f"-{cfg.drift_guard_frac * cand.net_unit:.1f} threshold")
    else:
        cand.check("drift_guard", True,
                   f"insufficient 1h history in {cfg.drift_window_hours:g}h window; skipped")

    # -- divergence: /latest must sit inside the 24h [Q05, Q95] band ----------
    if latest_entry and latest_entry.get("low") and latest_entry.get("high"):
        lo_band = (vw_quantile(cleaned.bid_prices, cleaned.bid_vols, 0.05),
                   vw_quantile(cleaned.bid_prices, cleaned.bid_vols, 0.95))
        hi_band = (vw_quantile(cleaned.ask_prices, cleaned.ask_vols, 0.05),
                   vw_quantile(cleaned.ask_prices, cleaned.ask_vols, 0.95))
        ok = (lo_band[0] <= latest_entry["low"] <= lo_band[1]
              and hi_band[0] <= latest_entry["high"] <= hi_band[1])
        cand.check("divergence", ok,
                   f"latest low={latest_entry['low']} in {lo_band}, "
                   f"high={latest_entry['high']} in {hi_band}")

    return cand


# ---------------------------------------------------------------------------
# Allocation
# ---------------------------------------------------------------------------

def allocate(candidates: list[Candidate], cfg: Config) -> list[Candidate]:
    """Greedy: fill slots by gp/slot-hour under the gold budget and category caps.

    The binding constraint is GE slots, so items are ranked by expected profit
    per slot-hour (`score`), not by raw E[profit]. `min_profit_per_slot` remains
    an absolute gp floor on the LCB E[profit]."""
    budget = int(cfg.available_gold * (1 - cfg.cash_reserve_frac))
    picked: list[Candidate] = []
    cat_counts: dict[str, int] = {}
    for cand in sorted(candidates, key=lambda c: c.score, reverse=True):
        if len(picked) >= cfg.n_slots:
            break
        if cand.category and cat_counts.get(cand.category, 0) >= cfg.max_per_category:
            continue
        cost = cand.capital
        if cost > budget:
            # scale qty down to fit remaining gold, re-check profitability
            new_qty = budget // cand.buy_price if cand.buy_price > 0 else 0
            if new_qty < 1:
                continue
            scale = new_qty / cand.qty
            cand.qty = new_qty
            # E[profit] and gp/slot-hour both scale linearly with qty
            # (slot_hours is qty-independent).
            cand.e_profit *= scale
            cand.score *= scale
            if cand.e_profit < cfg.min_profit_per_slot:
                continue
            cost = cand.capital
        picked.append(cand)
        budget -= cost
        if cand.category:
            cat_counts[cand.category] = cat_counts.get(cand.category, 0) + 1
    return picked


# ---------------------------------------------------------------------------
# Holdings (sell side)
# ---------------------------------------------------------------------------

@dataclass
class SellAdvice:
    id: int
    name: str
    qty: int
    avg_cost: float
    ask: int = 0
    net_unit: float = 0.0
    p_fill_sell: float = 0.0
    underwater: bool = False
    no_data: bool = False


def advise_sell(holding, item: dict, cleaned: CleanedSeries, cfg: Config,
                now: float | None = None) -> SellAdvice:
    now = now if now is not None else time.time()
    adv = SellAdvice(id=holding.id, name=item.get("name", str(holding.id)),
                     qty=holding.qty, avg_cost=holding.avg_cost)
    if len(cleaned.ask_prices) == 0:
        adv.no_data = True
        return adv
    exempt = frozenset(cfg.tax_exempt_item_ids)
    buckets_in_horizon = cfg.horizon_hours / BUCKET_5M_HOURS
    w_ask = decay_weights(cleaned.ask_ts, now, cfg.recency_half_life_hours)
    w_grid = grid_decay_total(cleaned.total_buckets, BUCKET_5M_HOURS,
                              cfg.recency_half_life_hours)
    best = None
    for q in cfg.q_grid:
        sell = int(vw_quantile(cleaned.ask_prices, cleaned.ask_vols * w_ask, 1 - q))
        net = sell - ge_tax(sell, holding.id, cfg.tax_rate, cfg.tax_cap_per_item,
                            cfg.tax_min_price, exempt)
        p_sell = fill_probability(
            touch_fraction(cleaned.ask_prices, sell, "sell", cleaned.total_buckets,
                           weights=w_ask, total_weight=w_grid),
            buckets_in_horizon, cfg.rho)
        ev = net * p_sell
        if best is None or ev > best[0]:
            best = (ev, sell, net, p_sell)
    _, adv.ask, adv.net_unit, adv.p_fill_sell = best
    adv.underwater = adv.net_unit < holding.avg_cost
    return adv
