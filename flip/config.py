"""Configuration: defaults, YAML loading, CLI overrides."""

from __future__ import annotations

from dataclasses import dataclass, field, fields
from pathlib import Path

import yaml

from .tax import DEFAULT_EXEMPT_IDS


@dataclass
class Holding:
    id: int
    qty: int
    avg_cost: float


@dataclass
class Config:
    available_gold: int = 50_000_000
    n_slots: int = 8
    members: bool = True
    horizon_hours: float = 4.0            # buy window (revisit cycle)
    sell_window_hours: float = 36.0       # sell window after the buy fills; a
                                          # starting point from operator hold
                                          # history, validated by `flip grade`
    lookback_hours: float = 24.0
    min_hourly_volume: int = 5        # absolute dead-item floor
    min_hourly_edge_gp: int = 5_000   # hourly volume × per-unit gross edge (gp/h);
                                      # lets wide-spread low-volume items through
    min_edge: float = 0.02
    participation: float = 0.10
    impact_free_units: int = 8            # orders this small don't move the book:
                                          # size up to full capturable flow (not
                                          # participation×flow) below this many
                                          # units; 0 disables the floor
    max_position_frac: float = 0.35
    cash_reserve_frac: float = 0.15
    min_profit_per_slot: int = 50_000
    shortlist_size: int = 10

    # fill model
    rho: float = 0.6                      # serial-correlation haircut on touch prob
    ou_sparse_min_mids: int = 24          # fewer same-bucket 5m mids than this →
                                          # fit the OU half-life on 1h mids
                                          # instead (sparse 5m fits are invalid:
                                          # gaps get treated as adjacent steps)
    q_grid: list[float] = field(default_factory=lambda: [0.10, 0.20, 0.30, 0.40, 0.50])
    recency_half_life_hours: float = 8.0  # decay for levels/fill estimates; 0 = flat window

    # cleaning
    hampel_window: int = 12               # buckets (1h of 5m data)
    hampel_k: float = 3.0

    # risk filters
    min_coverage: float = 0.5
    max_staleness_min: float = 30.0
    max_bucket_volume_frac: float = 0.30
    drift_guard_frac: float = 0.5         # reject if adverse drift > frac * net_unit
    drift_window_hours: float = 48.0      # trend window for the drift guard
    max_per_category: int = 3

    # GE tax (verify against the wiki). Exemptions are id-keyed so the
    # suggestion engine and the web P/L agree; see flip.tax.DEFAULT_EXEMPT_IDS
    # for the wiki-researched id<->name mapping this default is drawn from.
    tax_rate: float = 0.02
    tax_cap_per_item: int = 5_000_000
    tax_min_price: int = 50
    tax_exempt_item_ids: list[int] = field(
        default_factory=lambda: list(DEFAULT_EXEMPT_IDS)
    )

    blacklist_ids: list[int] = field(default_factory=list)

    holdings: list[Holding] = field(default_factory=list)

    # plumbing
    cache_dir: str = ".cache"
    user_agent: str = "flip-research/1.0 - contact: claude@zachjustice.dev"
    max_prefilter_items: int = 200        # hard cap on timeseries fetches
    concurrency: int = 5

    # storage
    db_path: str = "data/market.db"
    backfill_hours: float = 24.0
    min_window_rows: int = 1              # a /5m window with fewer rows than
                                         # this is treated as an empty/degraded
                                         # fetch: not marked collected, and
                                         # re-offered for backfill. Default 1
                                         # catches only fully empty windows
                                         # (zero false positives); raise it
                                         # (a healthy full-market window has
                                         # thousands of rows) to also re-collect
                                         # partially degraded windows.


def load_config(path: str | None = None, **overrides) -> Config:
    """Load config from YAML (if given) and apply non-None keyword overrides."""
    data: dict = {}
    if path:
        data = yaml.safe_load(Path(path).read_text()) or {}
    known = {f.name for f in fields(Config)}
    unknown = set(data) - known
    if unknown:
        raise ValueError(f"Unknown config keys: {sorted(unknown)}")
    data["holdings"] = [Holding(**h) for h in data.get("holdings", [])]
    for k, v in overrides.items():
        if v is not None:
            data[k] = v
    return Config(**data)
