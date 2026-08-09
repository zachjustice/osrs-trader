"""Single source of truth for the GE sell-tax rule set, its arithmetic, and
its exemptions.

Phase 2 (plans/rewrite.md) unified ALL tax data + arithmetic into this one
module: the arithmetic body was copied verbatim from the pre-rewrite
`model.ge_tax` (that module was deleted in Phase 4; this is a copy from
before the deletion, not an import), and `matching.TaxRules` now delegates
here. This module owns the exemption data (id-keyed), the tax constants, and
the per-unit arithmetic, so the suggestion engine (`flip run`) and the web
P/L (`flip web`) agree on all of it.

--- Tax constants (were operator config knobs on main; now code constants,
Rule 4 / plan Config surface). Values match main's frozen effective config
(config.yaml froze them at the same values as the config.py defaults). ---

--- GE tax rules (researched against the OSRS Wiki, 2026-08) ---
As of 2025-05-29 the Grand Exchange sell tax is 2% (was 1%; this codebase is
post-2%). The wiki states the tax "applies individually to each item sold",
is "capped at a maximum of 5 million coins per item", and "rounds down to the
nearest whole number, so items sold for below 50 coins have a tax of less than
one coin, and so have no tax obligation."

So per unit sold at price `p`:
    tax_per_unit = 0                              if item exempt or p < 50
                 = min(floor(p * 0.02), 5_000_000)  otherwise
    lot_tax = tax_per_unit * qty

Flooring and the 5M cap are both PER ITEM (per unit), matching the wiki.

--- Exemptions ---
A handful of item types are fully tax-exempt (bonds, low-tier arrows/darts,
mind runes, cheap food, basic teleports/jewelry/tools). We key exemptions by
item id (not name) so overrides and config stay unambiguous. The price-floor
rule already zeroes tax on most cheap items; truly exempt items must pay
nothing even above 50 gp (none in the local dataset trade that high, but
correctness first). Note **Rune/Amethyst darts are NOT exempt** (only
bronze/iron/steel darts are) and **Fire rune is NOT exempt** (only mind runes
are) -- Fire rune trades at ~6 gp so its floored 2% tax is 0 regardless.

Item ids below are the canonical OSRS item ids (from the OSRS Wiki / cache).
Ids marked "# not in local data" were looked up from the wiki rather than the
plugin ledger; the name is kept in the comment as the fallback reference.
"""

from __future__ import annotations

# id -> canonical name (name is documentation / fallback only).
EXEMPT_ITEMS: dict[int, str] = {
    13190: "Old school bond",
    # Low-tier arrows
    882: "Bronze arrow",
    884: "Iron arrow",
    886: "Steel arrow",
    # Low-tier darts (rune/amethyst are NOT exempt)
    806: "Bronze dart",
    807: "Iron dart",
    808: "Steel dart",
    # Mind runes
    558: "Mind rune",
    # Cheap food
    363: "Bass",
    2309: "Bread",  # not in local data
    1891: "Cake",  # not in local data
    2140: "Chicken",  # not in local data
    347: "Herring",  # not in local data
    379: "Lobster",
    355: "Mackerel",  # not in local data
    351: "Pike",  # not in local data
    329: "Salmon",
    315: "Shrimps",  # not in local data
    361: "Tuna",
    # Teleports / jewelry
    8011: "Ardougne teleport",  # not in local data
    8010: "Camelot teleport",  # not in local data
    8009: "Falador teleport",
    8008: "Lumbridge teleport",  # not in local data
    8007: "Varrock teleport",  # not in local data
    3853: "Games necklace(8)",  # not in local data
    2552: "Ring of dueling(8)",  # not in local data
    # Basic tools
    1755: "Chisel",
    2347: "Hammer",  # not in local data
    1733: "Needle",  # not in local data
    5341: "Rake",  # not in local data
    8794: "Saw",  # not in local data
    952: "Spade",  # not in local data
    1735: "Shears",  # not in local data
}

DEFAULT_EXEMPT_IDS: frozenset[int] = frozenset(EXEMPT_ITEMS)

# GE sell-tax constants. Frozen effective values = config.yaml where the key
# is present, else config.py's dataclass default. All three keys ARE present
# in the frozen config.yaml (tax_rate: 0.02, tax_cap_per_item: 5_000_000,
# tax_min_price: 50) and equal config.py's defaults, so there is no trap here.
TAX_RATE: float = 0.02
TAX_CAP_PER_ITEM: int = 5_000_000
TAX_MIN_PRICE: int = 50


def ge_tax(
    sell_price: int,
    item_id: int,
    tax_rate: float = TAX_RATE,
    tax_cap: int = TAX_CAP_PER_ITEM,
    tax_min_price: int = TAX_MIN_PRICE,
    exempt_ids: frozenset[int] | set[int] = DEFAULT_EXEMPT_IDS,
) -> int:
    """GE tax per unit sold, rounded down, capped, with exemptions.

    Body copied verbatim from the pre-rewrite `model.ge_tax` (Phase 2
    unification; a parity test asserted byte-equal results against it before
    that module was deleted in Phase 4 -- see tests/test_tax.py). Flooring and
    the 5M cap are both PER UNIT, matching the wiki.
    """
    if item_id in exempt_ids or sell_price < tax_min_price:
        return 0
    return min(int(sell_price * tax_rate), tax_cap)
