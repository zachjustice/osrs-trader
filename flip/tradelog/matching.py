"""Read-time FIFO flip matching + GE tax, derived from `ge_offers`.

Nothing here is persisted. Given the raw offer ledger (OfferStore rows), this
module pairs completed *buy* fills to *later* completed *sell* fills, per item,
FIFO (oldest buy consumed first), producing "matched lots". A lot's P/L is the
sell revenue net of GE sell tax minus the buy cost, all quantity-weighted.

Architectural contract (plans/flip-frontend.md, "Architectural decisions"):
  - Matching is DERIVED at read time, never stored.
  - FIFO buy -> sell per item.
  - P/L is net of the 2% GE sell tax.
  - Profit is recognized at sell-completion time.

Which offers participate (per plan Phase 2):
  - Only fills with a nonzero `qty_filled` participate.
  - BOUGHT / SOLD participate fully.
  - CANCELLED_BUY / CANCELLED_SELL participate at their `qty_filled` (a partial
    fill before the cancel is a real trade).
  - BUYING / SELLING (in-flight) never participate.
  - A sell only matches buys whose completion time is <= the sell's completion
    time (you cannot sell stock you had not yet finished buying).

Unmatched buys and sells are exposed (later phases classify them as personal
purchases / collected-item sales); they are simply not flip lots.

Extension point for Phase 6 (overrides): `match_offers` accepts an optional
`excluded_uuids` set; any offer whose uuid is in it is dropped from the pool
before matching, so an "excluded uuids" concept slots in without a redesign.

Extension point for Phase 3 (date ranges): matching is done over the full
history (profit recognition is order-dependent, so we must FIFO the whole
ledger); callers filter the *resulting lots* by `sell_completed_at_ms`. See
the module-level `filter_lots_by_range` helper.

--- GE tax ---
The tax arithmetic and its rule set live in one place: `flip.tax` (rate, cap,
min price, id-keyed exempt set). Matching resolves tax through `TaxRules`
below, which wraps `flip.tax.ge_tax` and defaults to the `flip.tax` constants —
tax is not an operator knob (Rule 4) — so the suggestion engine and the web P/L
agree. See `flip/tax.py` for the wiki-researched rules.
"""

from __future__ import annotations

from collections import defaultdict, deque
from dataclasses import dataclass, field
from datetime import datetime, timedelta

from .. import clock
from ..tax import DEFAULT_EXEMPT_IDS, TAX_CAP_PER_ITEM, TAX_MIN_PRICE, TAX_RATE, ge_tax

# States whose qty_filled is a real, completed fill that participates.
_PARTICIPATING_STATES = frozenset(
    {"BOUGHT", "SOLD", "CANCELLED_BUY", "CANCELLED_SELL"}
)


@dataclass(frozen=True)
class TaxRules:
    """GE sell-tax parameters, delegating to `flip.tax.ge_tax`. Defaults are the
    `flip.tax` constants — tax is not an operator knob (Rule 4). Explicit
    construction is still allowed for tests / one-off overrides."""

    tax_rate: float = TAX_RATE
    tax_cap_per_item: int = TAX_CAP_PER_ITEM
    tax_min_price: int = TAX_MIN_PRICE
    exempt_ids: frozenset[int] = DEFAULT_EXEMPT_IDS

    def per_unit(self, price: int, item_id: int) -> int:
        """Floored GE sell tax for one unit of `item_id` sold at `price`."""
        return ge_tax(
            price,
            item_id,
            tax_rate=self.tax_rate,
            tax_cap=self.tax_cap_per_item,
            tax_min_price=self.tax_min_price,
            exempt_ids=self.exempt_ids,
        )


DEFAULT_TAX_RULES = TaxRules()


def sell_tax_per_unit(
    price: int, item_id: int = -1, rules: TaxRules = DEFAULT_TAX_RULES
) -> int:
    """Floored GE sell tax for one unit of `item_id` sold at `price` (gp).

    Thin wrapper over `TaxRules.per_unit` / `model.ge_tax`, kept for callers and
    tests that want a bare function. `item_id=-1` never matches an exempt id.
    """
    return rules.per_unit(price, item_id)


@dataclass
class Fill:
    """A completed (or partially-completed) participating fill, normalized."""

    uuid: str
    item_id: int
    item_name: str
    is_buy: bool
    price: int
    qty: int  # == qty_filled, always > 0 for participating fills
    completed_at_ms: int | None
    posted_at_ms: int | None


@dataclass
class MatchedLot:
    """One FIFO-paired buy->sell slice, quantity-weighted across boundaries."""

    item_id: int
    item_name: str
    qty: int
    buy_price: int
    sell_price: int
    buy_posted_at_ms: int | None
    buy_completed_at_ms: int | None
    sell_completed_at_ms: int | None
    buy_uuid: str
    sell_uuid: str
    tax_rules: TaxRules = DEFAULT_TAX_RULES

    @property
    def buy_cost(self) -> int:
        return self.buy_price * self.qty

    @property
    def tax(self) -> int:
        return self.tax_rules.per_unit(self.sell_price, self.item_id) * self.qty

    @property
    def sell_revenue_net(self) -> int:
        return self.sell_price * self.qty - self.tax

    @property
    def profit(self) -> int:
        return self.sell_revenue_net - self.buy_cost

    @property
    def standing_ms(self) -> int | None:
        """Time the position stood: buy posted -> sell completed.

        Returns None when the buy's posted time is unknown (~15% of real
        offers have no `tradeStartedAt`) -- never a garbage negative value.
        """
        if self.buy_posted_at_ms is None or self.sell_completed_at_ms is None:
            return None
        delta = self.sell_completed_at_ms - self.buy_posted_at_ms
        return delta if delta >= 0 else None

    def to_dict(self) -> dict:
        return {
            "item_id": self.item_id,
            "item_name": self.item_name,
            "qty": self.qty,
            "buy_price": self.buy_price,
            "sell_price": self.sell_price,
            "buy_posted_at_ms": self.buy_posted_at_ms,
            "buy_completed_at_ms": self.buy_completed_at_ms,
            "sell_completed_at_ms": self.sell_completed_at_ms,
            "buy_uuid": self.buy_uuid,
            "sell_uuid": self.sell_uuid,
            "buy_cost": self.buy_cost,
            "tax": self.tax,
            "sell_revenue_net": self.sell_revenue_net,
            "profit": self.profit,
            "standing_ms": self.standing_ms,
        }


@dataclass
class Unmatched:
    """Leftover buy or sell quantity that never paired (exposed for later phases)."""

    uuid: str
    item_id: int
    item_name: str
    is_buy: bool
    price: int
    qty: int
    completed_at_ms: int | None
    posted_at_ms: int | None
    reason: str = ""  # why this fill didn't pair (e.g. "unknown_completion")

    def to_dict(self) -> dict:
        return {
            "uuid": self.uuid,
            "item_id": self.item_id,
            "item_name": self.item_name,
            "is_buy": self.is_buy,
            "price": self.price,
            "qty": self.qty,
            "completed_at_ms": self.completed_at_ms,
            "posted_at_ms": self.posted_at_ms,
            "reason": self.reason,
        }


@dataclass
class MatchResult:
    lots: list[MatchedLot] = field(default_factory=list)
    unmatched_buys: list[Unmatched] = field(default_factory=list)
    unmatched_sells: list[Unmatched] = field(default_factory=list)


def _sort_key(fill: Fill) -> tuple:
    # Order by completion time (FIFO). Fills reaching here always have a
    # non-None completed_at_ms (unknown-completion fills are excluded up front,
    # see match_offers); fall back to posted time then uuid for determinism.
    return (
        fill.completed_at_ms,
        fill.posted_at_ms if fill.posted_at_ms is not None else float("inf"),
        fill.uuid,
    )


def _to_fill(o: dict) -> Fill:
    return Fill(
        uuid=o["uuid"],
        item_id=o["item_id"],
        item_name=o["item_name"],
        is_buy=bool(o["is_buy"]),
        price=o["price"],
        qty=o["qty_filled"],
        completed_at_ms=o.get("completed_at_ms"),
        posted_at_ms=o.get("posted_at_ms"),
    )


def _is_participating(o: dict) -> bool:
    if o["state"] not in _PARTICIPATING_STATES:
        return False
    qty = o["qty_filled"]
    return bool(qty) and qty > 0


def normalize_fills(
    offers: list[dict], excluded_uuids: frozenset[str] | set[str] | None = None
) -> list[Fill]:
    """Filter the raw ledger down to participating fills, normalized to `Fill`.

    Drops: in-flight states, zero-fill offers, and any uuid in `excluded_uuids`.
    """
    excluded = excluded_uuids or frozenset()
    fills: list[Fill] = []
    for o in offers:
        if o["uuid"] in excluded:
            continue
        if not _is_participating(o):
            continue
        fills.append(_to_fill(o))
    return fills


def excluded_fills(
    offers: list[dict], excluded_uuids: frozenset[str] | set[str] | None = None
) -> list[Fill]:
    """The participating fills that WERE excluded from matching by uuid.

    Phase 6 (`not_flip` overrides): an excluded offer's value must not vanish --
    it flows into the non-flip income/spend series instead of a flip lot. This
    returns those fills so `match_offers` can surface them as `Unmatched` with
    `reason="not_flip"`. Only genuinely participating fills are returned (an
    override on an in-flight or zero-fill offer is a no-op, same as excluding
    nothing).
    """
    excluded = excluded_uuids or frozenset()
    if not excluded:
        return []
    return [_to_fill(o) for o in offers if o["uuid"] in excluded and _is_participating(o)]


@dataclass
class _OpenBuy:
    fill: Fill
    remaining: int


def match_offers(
    offers: list[dict],
    excluded_uuids: frozenset[str] | set[str] | None = None,
    tax_rules: TaxRules = DEFAULT_TAX_RULES,
    force_flip_uuids: frozenset[str] | set[str] | None = None,
) -> MatchResult:
    """FIFO-match buy fills to later sell fills, per item. Pure/read-only.

    Returns matched lots (flips) plus unmatched buy and sell remainders.

    Fills with an unknown completion time (`completed_at_ms is None`) cannot
    honor the "a sell only matches earlier buys" rule, so they are excluded
    from matching and surfaced directly as unmatched with
    `reason="unknown_completion"`. This is the ONLY population the default
    heuristic excludes.

    `force_flip_uuids` is the honest, real semantic of the `force_flip`
    override: a forced offer whose fill has `completed_at_ms is None` is
    re-included in matching, treated as completed at its `posted_at_ms`
    (`tradeStartedAt`) -- a deterministic ordering anchor. A forced offer with
    NEITHER a completion NOR a posted time has no deterministic place in the
    FIFO order, so it stays excluded (surfaced as `unknown_completion`); the UI
    tooltip says so. Forcing an offer that already has a completion time is a
    no-op (it was already matched). `excluded_uuids` (not_flip) wins over
    `force_flip` if a uuid somehow appears in both (not_flip is the stronger,
    explicit exclusion).
    """
    forced = frozenset(force_flip_uuids or frozenset())
    fills = normalize_fills(offers, excluded_uuids)

    result = MatchResult()

    # Phase 6 overrides: offers marked `not_flip` are pulled out of the FIFO
    # pool, but their value must NOT disappear -- it becomes non-flip
    # income/spend. Surface each excluded participating fill directly as an
    # Unmatched with reason="not_flip" (a buy -> non-flip spend, a sell ->
    # non-flip income), never entering matching so it can't re-pair.
    for f in excluded_fills(offers, excluded_uuids):
        (result.unmatched_buys if f.is_buy else result.unmatched_sells).append(
            Unmatched(
                uuid=f.uuid, item_id=f.item_id, item_name=f.item_name,
                is_buy=f.is_buy, price=f.price, qty=f.qty,
                completed_at_ms=f.completed_at_ms, posted_at_ms=f.posted_at_ms,
                reason="not_flip",
            )
        )

    by_item_buys: dict[int, list[Fill]] = defaultdict(list)
    by_item_sells: dict[int, list[Fill]] = defaultdict(list)
    for f in fills:
        if f.completed_at_ms is None:
            # force_flip re-includes an unknown-completion offer IF it has a
            # deterministic ordering anchor (posted_at_ms). Treat posted time
            # as the effective completion time for FIFO ordering.
            if f.uuid in forced and f.posted_at_ms is not None:
                f = Fill(
                    uuid=f.uuid, item_id=f.item_id, item_name=f.item_name,
                    is_buy=f.is_buy, price=f.price, qty=f.qty,
                    completed_at_ms=f.posted_at_ms, posted_at_ms=f.posted_at_ms,
                )
                (by_item_buys if f.is_buy else by_item_sells)[f.item_id].append(f)
                continue
            (result.unmatched_buys if f.is_buy else result.unmatched_sells).append(
                Unmatched(
                    uuid=f.uuid, item_id=f.item_id, item_name=f.item_name,
                    is_buy=f.is_buy, price=f.price, qty=f.qty,
                    completed_at_ms=None, posted_at_ms=f.posted_at_ms,
                    reason="unknown_completion",
                )
            )
            continue
        (by_item_buys if f.is_buy else by_item_sells)[f.item_id].append(f)

    item_ids = set(by_item_buys) | set(by_item_sells)
    for item_id in item_ids:
        buys = sorted(by_item_buys.get(item_id, []), key=_sort_key)
        sells = sorted(by_item_sells.get(item_id, []), key=_sort_key)

        open_buys: deque[_OpenBuy] = deque()
        buy_iter = iter(buys)
        next_buy = next(buy_iter, None)

        for sell in sells:
            # Admit every buy that completed at or before this sell's
            # completion. Buys with an unknown (None) completion sort last
            # (inf) and thus are only admitted for sells that also have
            # unknown completion -- conservative and deterministic.
            sell_key = _sort_key(sell)
            while next_buy is not None and _sort_key(next_buy) <= sell_key:
                open_buys.append(_OpenBuy(fill=next_buy, remaining=next_buy.qty))
                next_buy = next(buy_iter, None)

            sell_remaining = sell.qty
            while sell_remaining > 0 and open_buys:
                head = open_buys[0]
                take = min(head.remaining, sell_remaining)
                result.lots.append(
                    MatchedLot(
                        item_id=item_id,
                        item_name=sell.item_name or head.fill.item_name,
                        qty=take,
                        buy_price=head.fill.price,
                        sell_price=sell.price,
                        buy_posted_at_ms=head.fill.posted_at_ms,
                        buy_completed_at_ms=head.fill.completed_at_ms,
                        sell_completed_at_ms=sell.completed_at_ms,
                        buy_uuid=head.fill.uuid,
                        sell_uuid=sell.uuid,
                        tax_rules=tax_rules,
                    )
                )
                head.remaining -= take
                sell_remaining -= take
                if head.remaining == 0:
                    open_buys.popleft()

            if sell_remaining > 0:
                # Sold more than we had bought (by this time): the remainder
                # is a collected-item / unmatched sell.
                result.unmatched_sells.append(
                    Unmatched(
                        uuid=sell.uuid, item_id=item_id, item_name=sell.item_name,
                        is_buy=False, price=sell.price, qty=sell_remaining,
                        completed_at_ms=sell.completed_at_ms,
                        posted_at_ms=sell.posted_at_ms,
                    )
                )

        # Any buys still open (fully or partially) never sold: personal buys.
        for ob in open_buys:
            result.unmatched_buys.append(
                Unmatched(
                    uuid=ob.fill.uuid, item_id=item_id, item_name=ob.fill.item_name,
                    is_buy=True, price=ob.fill.price, qty=ob.remaining,
                    completed_at_ms=ob.fill.completed_at_ms,
                    posted_at_ms=ob.fill.posted_at_ms,
                )
            )
        # And any buys not yet admitted (completed after the last sell).
        while next_buy is not None:
            result.unmatched_buys.append(
                Unmatched(
                    uuid=next_buy.uuid, item_id=item_id, item_name=next_buy.item_name,
                    is_buy=True, price=next_buy.price, qty=next_buy.qty,
                    completed_at_ms=next_buy.completed_at_ms,
                    posted_at_ms=next_buy.posted_at_ms,
                )
            )
            next_buy = next(buy_iter, None)

    return result


def _lot_matches_item(lot: MatchedLot, item: str) -> bool:
    """A lot matches `item` if the trimmed string is a case-insensitive name
    substring, or (when all-digits) an exact item-id match."""
    needle = item.strip()
    if not needle:
        return True  # empty-after-strip is treated as no filter
    if needle.isdigit():
        return lot.item_id == int(needle)
    return needle.lower() in lot.item_name.lower()


def filter_lots(
    lots: list[MatchedLot],
    item: str | None = None,
    start_ms: int | None = None,
    end_ms: int | None = None,
) -> list[MatchedLot]:
    """Filter matched lots by item and/or sell-completion time range.

    Single reusable helper for the API handler and later phases. Range bounds
    are applied to `sell_completed_at_ms` (the profit-recognition anchor);
    every matched lot has a known sell-completion time (fills with unknown
    completion are excluded before matching), so a given bound never silently
    drops an otherwise-in-range lot. Matching itself always runs over full
    history so FIFO cost basis is stable; only the resulting lots are filtered.

    `item`: case-insensitive name substring, or an exact item id if all-digits;
    empty/whitespace means no item filter. `start_ms`/`end_ms`: inclusive epoch
    ms bounds (the API converts from epoch seconds).
    """
    out = []
    for lot in lots:
        t = lot.sell_completed_at_ms
        if start_ms is not None and t < start_ms:
            continue
        if end_ms is not None and t > end_ms:
            continue
        if item is not None and not _lot_matches_item(lot, item):
            continue
        out.append(lot)
    return out


def summarize(lots: list[MatchedLot]) -> dict:
    """Group lots by item with per-item and grand totals, for the API/UI."""
    by_item: dict[int, dict] = {}
    for lot in lots:
        grp = by_item.get(lot.item_id)
        if grp is None:
            grp = {
                "item_id": lot.item_id,
                "item_name": lot.item_name,
                "qty": 0,
                "profit": 0,
                "buy_cost": 0,
                "tax": 0,
                "lots": [],
            }
            by_item[lot.item_id] = grp
        grp["qty"] += lot.qty
        grp["profit"] += lot.profit
        grp["buy_cost"] += lot.buy_cost
        grp["tax"] += lot.tax
        grp["lots"].append(lot.to_dict())

    for g in by_item.values():
        g["lot_count"] = len(g["lots"])

    items = sorted(by_item.values(), key=lambda g: g["profit"], reverse=True)
    grand = {
        "qty": sum(g["qty"] for g in items),
        "profit": sum(g["profit"] for g in items),
        "buy_cost": sum(g["buy_cost"] for g in items),
        "tax": sum(g["tax"] for g in items),
        "lot_count": sum(g["lot_count"] for g in items),
    }
    return {"items": items, "totals": grand}


# Metrics `/api/top-items` can sort by, each a one-line derivation from the
# fields `summarize` already computes per item (never re-derives tax/pairing).
TOP_ITEM_METRICS = ("profit", "roi", "profit_per_unit", "qty", "lot_count")


def rank_items(lots: list[MatchedLot]) -> list[dict]:
    """Per-item aggregates for the Top Earners view (Phase 5).

    Thin wrapper over `summarize(lots)["items"]`: each group already carries
    `qty`/`profit`/`buy_cost`/`tax`/`lot_count`. Adds two derived ratios:
      - `roi`: profit / buy_cost. `buy_cost` is 0 only when every matched lot
        of the item had a zero buy price (degenerate/free items) -- guarded
        to avoid a ZeroDivisionError; `roi` is `None` in that case (not 0 or
        inf, which would misleadingly rank as "worst" or "best").
      - `profit_per_unit`: profit / qty (units sold). `qty` is always > 0 for
        any item with at least one lot (a lot is created only for qty > 0),
        so no zero-guard is needed there, but guarded anyway for safety.

    Does not itself filter by range -- callers should `filter_lots(...)`
    before calling this, exactly like `/api/timeseries` filters lots before
    `build_timeseries`. Not sorted here (sorting/tie-breaking is presentation
    concern owned by the caller/frontend); returned in `summarize`'s default
    profit-descending order.
    """
    items = summarize(lots)["items"]
    ranked = []
    for g in items:
        roi = g["profit"] / g["buy_cost"] if g["buy_cost"] else None
        profit_per_unit = g["profit"] / g["qty"] if g["qty"] else None
        # Omit `lots` (per-lot detail): top-items is a per-item aggregate
        # view, not the trade log; dropping it keeps the response small.
        row = {k: v for k, v in g.items() if k != "lots"}
        row["roi"] = roi
        row["profit_per_unit"] = profit_per_unit
        ranked.append(row)
    return ranked


def _local_day_key(ms: int) -> str:
    """Bucket an epoch-ms timestamp into its LOCAL calendar day (`YYYY-MM-DD`).

    Uses `datetime.fromtimestamp`, which converts to the server process's
    local timezone (whatever the OS/`TZ` env reports) -- not UTC. This is a
    deliberate, documented choice (see Phase 4 log entry): the plan asks for
    "local time" day boundaries and this app runs as a single-user localhost
    server, so "local" unambiguously means the machine running `flip web`.
    """
    return datetime.fromtimestamp(ms / 1000).strftime("%Y-%m-%d")


def _today_end_ms() -> int:
    """Epoch ms for the current server-local moment (used as an open range's
    upper zero-fill boundary -- resolves to today's local calendar day).

    Routed through `clock.now()` (not `datetime.now()`) so `FLIP_NOW` freezes
    it for the conformance suite -- both resolve to the same epoch value,
    since `datetime.now().timestamp()` is just the local wall clock read
    back out as epoch seconds.
    """
    return int(clock.now() * 1000)


def _day_key_to_ms(day_key: str) -> int:
    """Epoch ms for local midnight of a `YYYY-MM-DD` day key."""
    d = datetime.strptime(day_key, "%Y-%m-%d")
    return int(d.timestamp() * 1000)


def _daterange_keys(start_ms: int, end_ms: int) -> list[str]:
    """Every local calendar day key from start_ms's day to end_ms's day, inclusive."""
    start_day = datetime.fromtimestamp(start_ms / 1000).replace(
        hour=0, minute=0, second=0, microsecond=0
    )
    end_day = datetime.fromtimestamp(end_ms / 1000).replace(
        hour=0, minute=0, second=0, microsecond=0
    )
    keys = []
    d = start_day
    while d <= end_day:
        keys.append(d.strftime("%Y-%m-%d"))
        # timedelta(days=1) advances the calendar-day field directly (not a
        # raw +86400s), so this is correct across DST transitions.
        d = d + timedelta(days=1)
    return keys


def build_timeseries(
    lots: list[MatchedLot],
    unmatched_buys: list[Unmatched],
    unmatched_sells: list[Unmatched],
    start_ms: int | None = None,
    end_ms: int | None = None,
    tax_rules: TaxRules = DEFAULT_TAX_RULES,
) -> dict:
    """Per-local-day series: flip profit, non-flip income, non-flip spend.

    Reuses the matching layer's own outputs -- no tax/pairing re-derivation:
      - flip_profit: sum of `MatchedLot.profit` (already net of tax), bucketed
        by `sell_completed_at_ms` (the profit-recognition anchor, consistent
        with `filter_lots`/`/api/flips`).
      - non_flip_income: sum of `Unmatched` SELL revenue net of tax, bucketed
        by `completed_at_ms`. Unmatched sells with `reason="unknown_completion"`
        have no timestamp (see matching.py docstring on `match_offers`) and are
        EXCLUDED from the day series -- there's no day to put them in -- but
        their total is reported separately as `unrecognized_income` so callers
        can see it wasn't silently discarded. In practice no observed record
        lacks a completion time, so this is a defensive edge rather than a
        common case.
      - non_flip_spend: sum of `Unmatched` BUY cost, bucketed by
        `completed_at_ms` (a completed/cancelled-with-fill buy always has one;
        unmatched buys are never "unknown_completion" by construction --
        that reason is only assigned in `match_offers` before the buy/sell
        split, and it can occur on either side, so the same exclude+report
        policy applies here for symmetry/defensiveness).

    Days with zero activity are zero-filled, not omitted (per Phase 4
    acceptance criteria: "days with no activity plot as zero, not gaps"). The
    fill boundary is resolved so the preset ranges users actually hit (7d/30d
    send end=null) still zero-fill correctly:
      - both bounds given (and start<=end): fill every local day in
        [start_ms, end_ms].
      - only start_ms given (the 7d/30d preset case, end=null): fill from
        start_ms's day up to *today* (server-local), so a quiet day inside the
        window plots as zero rather than collapsing the gap.
      - only end_ms given: fill from the first active day up to end_ms's day.
      - neither bound: fill from the first active day to the last active day.
      - inverted range (start>end) or no data with an unbounded side: the day
        list is just the sorted keys that actually have data.
    "today" means the server-local calendar day (consistent with the
    documented local-day bucketing), obtained from the current wall clock.

    Bucketing is LOCAL calendar day (see `_local_day_key`).

    Non-flip income/spend do NOT apply GE tax to buys (buys are never taxed;
    only sells are) -- `Unmatched.price * qty` is the buy cost. Sells apply
    the same `tax_rules` the lots were matched with, via `sell_tax_per_unit`.

    Side effect worth noting (range-independence): `unrecognized_income` /
    `unrecognized_spend` (unmatched fills with no completion timestamp) can't
    be placed in any day bucket, so they are NOT range-filtered -- they are
    all-time totals regardless of `start_ms`/`end_ms`. In practice every
    observed record carries a completion time, so this is a defensive edge; the
    frontend labels them "all-time" to make the policy honest.
    """
    by_day: dict[str, dict] = defaultdict(
        lambda: {"flip_profit": 0, "non_flip_income": 0, "non_flip_spend": 0}
    )

    for lot in lots:
        t = lot.sell_completed_at_ms
        if start_ms is not None and t < start_ms:
            continue
        if end_ms is not None and t > end_ms:
            continue
        by_day[_local_day_key(t)]["flip_profit"] += lot.profit

    unrecognized_income = 0
    for u in unmatched_sells:
        if u.completed_at_ms is None:
            unrecognized_income += u.price * u.qty - tax_rules.per_unit(u.price, u.item_id) * u.qty
            continue
        t = u.completed_at_ms
        if start_ms is not None and t < start_ms:
            continue
        if end_ms is not None and t > end_ms:
            continue
        net = u.price * u.qty - tax_rules.per_unit(u.price, u.item_id) * u.qty
        by_day[_local_day_key(t)]["non_flip_income"] += net

    unrecognized_spend = 0
    for u in unmatched_buys:
        if u.completed_at_ms is None:
            unrecognized_spend += u.price * u.qty
            continue
        t = u.completed_at_ms
        if start_ms is not None and t < start_ms:
            continue
        if end_ms is not None and t > end_ms:
            continue
        by_day[_local_day_key(t)]["non_flip_spend"] += u.price * u.qty

    # Resolve the zero-fill boundary so quiet days plot as zero, including for
    # the 7d/30d presets which send end=None (see docstring for the rules).
    fill_start_ms = start_ms
    fill_end_ms = end_ms
    data_keys = sorted(by_day.keys())
    if fill_end_ms is None and fill_start_ms is not None:
        # Open-ended range (7d/30d preset): fill up to "today" (server-local).
        fill_end_ms = _today_end_ms()
    if fill_start_ms is None and fill_end_ms is not None and data_keys:
        # Only an upper bound: fill from the first active day.
        fill_start_ms = _day_key_to_ms(data_keys[0])
    if fill_start_ms is None and fill_end_ms is None and data_keys:
        # Fully unbounded: fill between the first and last active day.
        fill_start_ms = _day_key_to_ms(data_keys[0])
        fill_end_ms = _day_key_to_ms(data_keys[-1])

    if fill_start_ms is not None and fill_end_ms is not None and fill_start_ms <= fill_end_ms:
        day_keys = _daterange_keys(fill_start_ms, fill_end_ms)
        # Defend against data outside the fill window (shouldn't happen when the
        # caller filtered, but never silently drop a day that has value).
        for k in data_keys:
            if k not in set(day_keys):
                day_keys.append(k)
        day_keys = sorted(set(day_keys))
    else:
        day_keys = data_keys

    days = [
        {
            "date": key,
            "flip_profit": by_day[key]["flip_profit"],
            "non_flip_income": by_day[key]["non_flip_income"],
            "non_flip_spend": by_day[key]["non_flip_spend"],
        }
        for key in day_keys
    ]

    return {
        "days": days,
        "unrecognized_income": unrecognized_income,
        "unrecognized_spend": unrecognized_spend,
    }
