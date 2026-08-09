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

The `Config` dataclass still carries the removed keys as transitional
compatibility fields with their frozen effective defaults: the untouched
Phase-4 modules (`pipeline.py`, `model.py`, `backtest.py`, `grade.py`,
`cli collect`) still read `cfg.<key>` and are deleted/rewritten in Phase 4
against the new code constants. New Phase-2 code (`evaluate.py`) never reads
those fields — it reads the module constants. Phase 4 removes these fields
when it removes their last reader.
"""

from __future__ import annotations

from dataclasses import dataclass, field, fields
from pathlib import Path

import yaml

from .tax import DEFAULT_EXEMPT_IDS, TAX_CAP_PER_ITEM, TAX_MIN_PRICE, TAX_RATE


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
    "sell_window_hours", "min_profit_per_slot", "shortlist_size",
    "blacklist_ids", "holdings", "user_agent", "db_path", "journal_path",
})

# Config keys that existed on main but are removed from the OPERATOR surface in
# the rewrite (relocated to code constants or deleted). A stale config.yaml
# carrying any of them must fail loudly, pointing the operator at the plan.
# `None` = deleted, no replacement; a string names the code location that now
# owns the value.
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
    "min_edge": "flip.evaluate.MIN_EDGE",
    "participation": "flip.estimators.PARTICIPATION",
    "impact_free_units": "flip.evaluate.IMPACT_FREE_UNITS",
    "q_grid": "flip.evaluate.Q_GRID",
    "hampel_window": "flip.series.HAMPEL_WINDOW",
    "hampel_k": "flip.series.HAMPEL_K",
    "min_coverage": "flip.evaluate.MIN_COVERAGE",
    "max_staleness_min": "flip.evaluate.MAX_STALENESS_MIN",
    "max_bucket_volume_frac": "flip.evaluate.MAX_BUCKET_VOLUME_FRAC",
    "drift_guard_frac": "flip.evaluate.DRIFT_GUARD_FRAC",
    "drift_window_hours": "flip.evaluate.DRIFT_WINDOW_HOURS",
    "max_per_category": "flip.evaluate.MAX_PER_CATEGORY",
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
    min_profit_per_slot: int = 50_000     # absolute gp floor on LCB E[profit]
    shortlist_size: int = 10
    blacklist_ids: list[int] = field(default_factory=list)
    holdings: list[Holding] = field(default_factory=list)

    # -- plumbing (paths / infra the code needs; not strategy knobs) --------
    user_agent: str = "flip-research/1.0 - contact: claude@zachjustice.dev"
    db_path: str = "data/market.db"           # re-derivable market cache
    journal_path: str = "data/journal.db"     # irreplaceable operator record
    cache_dir: str = ".cache"
    concurrency: int = 5

    # -- tax exemptions: id-keyed (wiki-researched, not an operator knob),
    #    resolved from flip.tax so the suggestion engine and web P/L share one
    #    exempt set. New code reads flip.tax directly; these fields let a
    #    TaxRules be built from a Config without importing flip.tax at the call.
    tax_rate: float = TAX_RATE
    tax_cap_per_item: int = TAX_CAP_PER_ITEM
    tax_min_price: int = TAX_MIN_PRICE
    tax_exempt_item_ids: list[int] = field(
        default_factory=lambda: list(DEFAULT_EXEMPT_IDS)
    )

    # -- TRANSITIONAL compatibility fields (Phase 4 deletes these with their
    #    readers). The frozen effective values below are the values used to
    #    capture the Phase 0 goldens (config.yaml if present there, else the
    #    old config.py default). New Phase-2 code never reads them; only the
    #    still-alive pipeline/model/backtest/grade/cli modules do. See
    #    plans/rewrite.md "Config surface".
    lookback_hours: float = 24.0
    min_hourly_volume: int = 5
    min_hourly_edge_gp: int = 5_000
    min_edge: float = 0.02
    participation: float = 0.10
    impact_free_units: int = 8
    max_position_frac: float = 0.35
    cash_reserve_frac: float = 0.15
    rho: float = 0.6
    ou_sparse_min_mids: int = 24
    q_grid: list[float] = field(default_factory=lambda: [0.10, 0.20, 0.30, 0.40, 0.50])
    recency_half_life_hours: float = 8.0
    hampel_window: int = 12
    hampel_k: float = 3.0
    min_coverage: float = 0.5
    max_staleness_min: float = 30.0
    max_bucket_volume_frac: float = 0.30
    drift_guard_frac: float = 0.5
    drift_window_hours: float = 48.0
    max_per_category: int = 3
    max_prefilter_items: int = 200
    backfill_hours: float = 24.0
    min_window_rows: int = 1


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
            where = "deleted (no replacement)" if dest is None else f"now a code constant: {dest}"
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
