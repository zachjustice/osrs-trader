"""Generates ge_tax_parity.json: Python flip.tax.ge_tax outputs over a dense
sweep of prices (around every branch boundary: the 50gp min-price threshold,
the 5,000,000gp cap, and several exempt vs. non-exempt item ids) and several
quantities, to pin the Go port (internal/taxes.GeTax) against the reference
implementation.

Run from the repo root:

    uv run python internal/taxes/testdata/gen_fixtures.py \
        > internal/taxes/testdata/ge_tax_parity.json

Each row is {price, item_id, qty, exempt, tax_per_unit, lot_tax}. lot_tax is
tax_per_unit * qty, included explicitly so the Go test can also catch a bug
where someone floors qty*price*rate instead of flooring per unit (the exact
hazard flip/tax.py's docstring warns about -- see price=49, qty=1000 below).
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[3]))

from flip import tax  # noqa: E402

# Dense sweep around the price=50 min-price boundary and the 5,000,000gp cap
# boundary (5_000_000 / 0.02 = 250_000_000 is where the tax stops growing
# past the cap), plus assorted round numbers.
PRICES = sorted(set(
    list(range(0, 60))  # 0..59: brackets the 50gp threshold densely
    + [60, 61, 99, 100, 101, 249, 250, 251, 999, 1000, 1001]
    + list(range(249_999_995, 250_000_006))  # brackets the 5M cap boundary
    + [250_000_000, 250_000_001, 300_000_000, 999_999_999, 2_147_483_647]
))

# A mix of exempt (13190 bond, 558 mind rune, 379 lobster, 806 bronze dart)
# and non-exempt (554 fire rune -- NOT exempt despite trading near-free;
# 9731 rune dart -- NOT exempt despite "dart" being in the exemption list
# for bronze/iron/steel only; 1221 -- arbitrary ordinary item; -1, 0 --
# edge-case ids) item ids.
ITEMS = [-1, 0, 554, 9731, 1221, 13190, 558, 379, 806]

QTYS = [0, 1, 7, 1000, 10_000]

rows = []
for price in PRICES:
    for item_id in ITEMS:
        exempt = item_id in tax.DEFAULT_EXEMPT_IDS
        per_unit = tax.ge_tax(price, item_id)
        for qty in QTYS:
            rows.append({
                "price": price,
                "item_id": item_id,
                "qty": qty,
                "exempt": exempt,
                "tax_per_unit": per_unit,
                "lot_tax": per_unit * qty,
            })

print(json.dumps(rows))
