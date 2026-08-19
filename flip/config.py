"""Operator configuration.

Phase 2 (plans/rewrite.md) slims the OPERATOR surface — the set of keys a
YAML file may set — to the fixed list in the plan's "Config surface". Rule 4
("no new knobs"): every strategy value that used to be a tunable config key is
now a named code constant in its owning module:
  - Hampel window/k                      -> flip.series
  - participation, Wilson z              -> flip.estimators
  - q grid, LEVEL_HALF_LIFE_H, impact_free_units, prefilter thresholds,
    coverage / staleness / divergence / volume-concentration thresholds,
    drift window, OU sparse threshold, RT_MIN_CONDITIONING
                                         -> flip.evaluate
  - tax rate / cap / min price           -> flip.tax
Changing any of them is a `/tune` action with a tuning/CHANGELOG.md entry.

`load_config` (the operator entry point) enforces the slim surface: it rejects
unknown keys AND rejects known-REMOVED keys with a LOUD error naming the plan,
so a stale main-era config.yaml (e.g. one carrying `rho:` or
`recency_half_life_hours:`) fails fast instead of silently dropping intent.

`Config` itself now carries ONLY the operator surface, plumbing (paths), and
the tax-exemption fields (Phase 4, plans/rewrite.md): the transitional
compatibility fields Phases 2-3 kept for the not-yet-rewritten pipeline.py/
model.py/backtest.py/grade.py/cli.py bodies are gone now that those modules
are deleted/rewritten and read the module constants directly.
"""

from __future__ import annotations

from dataclasses import dataclass, field, fields
from pathlib import Path

import yaml


@dataclass
class Holding:
    id: int
    qty: int
    avg_cost: float


# The complete operator surface (plans/rewrite.md "Config surface"): the ONLY
# keys a YAML file / operator may set. Everything else on `Config` is either
# infrastructure plumbing (paths) or a transitional compatibility field for the
# not-yet-rewritten Phase-4 modules.
OPERATOR_KEYS: frozenset[str] = frozenset({
    "available_gold", "n_slots", "members", "horizon_hours",
    "sell_window_hours", "min_profit_per_slot", "min_net_margin", "shortlist_size",
    "blacklist_ids", "holdings", "user_agent", "db_path", "journal_path",
})

# Config keys that existed on main but are removed from the OPERATOR surface in
# the rewrite (relocated to code constants or deleted). A stale config.yaml
# carrying any of them must fail loudly, pointing the operator at the plan.
# `None` = deleted, no replacement; a string names where the value went now
# (a code constant in its owning module, or the operator key that replaced it).
REMOVED_KEYS: dict[str, str | None] = {
    "rho": None,                       # serial-correlation haircut, deleted
    "recency_half_life_hours": "flip.evaluate.LEVEL_HALF_LIFE_H (levels only)",
    "ou_sparse_min_mids": "flip.evaluate.OU_SPARSE_MIN_MIDS",
    "min_window_rows": "flip.store (Phase 3 constant)",
    "max_position_frac": None,         # neutralized; allocation uses gold directly
    "cash_reserve_frac": None,         # neutralized; allocation uses gold directly
    "lookback_hours": "flip.evaluate.LOOKBACK_HOURS",
    "min_hourly_volume": "flip.evaluate.MIN_HOURLY_VOLUME",
    "min_hourly_edge_gp": "flip.evaluate.MIN_HOURLY_EDGE_GP",
    "min_edge": "the operator key `min_net_margin` (net take-home margin, after tax)",
    "participation": "flip.estimators.QUEUE_SHARE (sizing) + REPLAY_FILL_RATE (replay)",
    "impact_free_units": "flip.evaluate.IMPACT_FREE_UNITS",
    "q_grid": "flip.evaluate.Q_GRID",
    "hampel_window": "flip.series.HAMPEL_WINDOW",
    "hampel_k": "flip.series.HAMPEL_K",
    "min_coverage": "flip.evaluate.MIN_COVERAGE",
    "max_staleness_min": "flip.evaluate.MAX_STALENESS_MIN",
    "max_bucket_volume_frac": "flip.evaluate.MAX_BUCKET_VOLUME_FRAC",
    "drift_guard_frac": "flip.evaluate.DRIFT_GUARD_FRAC",
    "drift_window_hours": "flip.evaluate.DRIFT_WINDOW_HOURS",
    "max_per_category": None,          # removed; browse leaderboard shows all rows (2026-08-13)
    "tax_rate": "flip.tax.TAX_RATE",
    "tax_cap_per_item": "flip.tax.TAX_CAP_PER_ITEM",
    "tax_min_price": "flip.tax.TAX_MIN_PRICE",
    "tax_exempt_item_ids": "flip.tax.DEFAULT_EXEMPT_IDS",
    "max_prefilter_items": "flip.evaluate.MAX_PREFILTER_ITEMS",
    "backfill_hours": "flip.store (Phase 3 constant)",
}


@dataclass
class Config:
    # -- operator surface (the plan's Config surface) -----------------------
    available_gold: int = 50_000_000
    n_slots: int = 8
    members: bool = True
    horizon_hours: float = 4.0            # buy window (revisit cycle)
    sell_window_hours: float = 36.0       # sell window after the buy fills
    # Per-cycle gp floor (Change 2, 2026-08-15; was a floor on the LCB profit
    # of one queue-share-capped shard). Now gates
    # min(buy_limit, conservative_volume) x net_unit x P(buy).lcb x
    # P(sell|buy).lcb -- the profit for one full 4h buy-limit cycle -- so it no
    # longer removes fast, thin-margin flips (high gp/slot-hr, small qty) for
    # looking small at one shard. See flip.evaluate.Quote.cycle_profit.
    min_profit_per_slot: int = 50_000
    # Per-unit drift buffer (Change 5, 2026-08-15; was a 2% throughput floor).
    # The prefilter's edge-flow gate (MIN_HOURLY_EDGE_GP) already floors
    # hourly edge (gp) throughput, so this per-unit floor only needs to block margins too thin
    # to survive normal price noise/drift before the sell window closes -- not
    # tax a liquid, low-margin item like Helm of neitiznot (1.6% margin, 324
    # sells/hr, already clears MIN_HOURLY_EDGE_GP). Lowered 2% -> 1%: 7d
    # market.db evidence shows sub-1% "margins" among items that also clear
    # MIN_HOURLY_EDGE_GP are dominated by single-gp/near-zero-% spreads
    # (Cosmic rune 0.81%, Scythe of vitur (uncharged) 0.01%, Elder maul 0.05%)
    # -- noise, not durable edge -- while 1%-2% items include real liquid
    # edge (Helm of neitiznot 1.65%, Ancient staff 1.01%).
    min_net_margin: float = 0.01          # prefilter floor: after-tax take-home / buy price
    shortlist_size: int = 10
    blacklist_ids: list[int] = field(default_factory=list)
    holdings: list[Holding] = field(default_factory=list)

    # -- plumbing (paths / infra the code needs; not strategy knobs) --------
    user_agent: str = "flip-research/1.0 - contact: claude@zachjustice.dev"
    db_path: str = "data/market.db"           # re-derivable market cache
    journal_path: str = "data/journal.db"     # irreplaceable operator record
    cache_dir: str = ".cache"
    concurrency: int = 5

    # The transitional compatibility fields that lived here through Phases
    # 2-3 (lookback_hours, min_hourly_volume, min_hourly_edge_gp, min_edge,
    # participation, impact_free_units, max_position_frac, cash_reserve_frac,
    # rho, ou_sparse_min_mids, q_grid, recency_half_life_hours, hampel_window,
    # hampel_k, min_coverage, max_staleness_min, max_bucket_volume_frac,
    # drift_guard_frac, drift_window_hours, max_per_category,
    # max_prefilter_items, backfill_hours, min_window_rows) are REMOVED here
    # (Phase 4, plans/rewrite.md): their last legacy readers (pipeline.py,
    # model.py, the old backtest.py/grade.py/cli.py bodies) are gone. Every
    # one of them is now a named code constant in its owning module -- see
    # REMOVED_KEYS above for the destination of each.


def load_config(path: str | None = None, **overrides) -> Config:
    """Load config from YAML (if given) and apply non-None keyword overrides.

    Enforces the slim OPERATOR surface: rejects unknown keys, and rejects
    known-REMOVED keys with a message naming `plans/rewrite.md` (so a stale
    main-era config.yaml fails loudly rather than silently dropping intent).
    Keyword `overrides` (CLI plumbing) bypass the operator-surface check —
    they are code, not operator YAML.
    """
    data: dict = {}
    if path:
        data = yaml.safe_load(Path(path).read_text()) or {}

    stale = [k for k in data if k in REMOVED_KEYS]
    if stale:
        lines = []
        for k in sorted(stale):
            dest = REMOVED_KEYS[k]
            where = "deleted (no replacement)" if dest is None else f"relocated -> {dest}"
            lines.append(f"  - {k}: {where}")
        raise ValueError(
            "Config key(s) removed from the operator surface in the flip-engine "
            f"rewrite are still present in {path or 'the config'}:\n"
            + "\n".join(lines) +
            "\n\nThese are no longer operator knobs (Rule 4, \"no new knobs\"). "
            "Remove them from the YAML; change the value via /tune with a "
            "tuning/CHANGELOG.md entry. See plans/rewrite.md, \"Config surface\"."
        )
    unknown = set(data) - OPERATOR_KEYS
    if unknown:
        raise ValueError(f"Unknown config keys: {sorted(unknown)}")

    data["holdings"] = [Holding(**h) for h in data.get("holdings", [])]
    for k, v in overrides.items():
        if v is not None:
            data[k] = v
    return Config(**data)
