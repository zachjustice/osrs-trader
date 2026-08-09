"""Phase 2 tax unification: flip.tax owns ALL tax data + arithmetic.

The arithmetic body was copied verbatim from the old flip.model.ge_tax; this
asserts byte-equal results across a representative sweep of prices/items while
model.py is still alive (deleted in Phase 4). Also verifies matching.py now
routes through flip.tax.ge_tax.
"""

from __future__ import annotations

import pytest

from flip import model
from flip import tax
from flip.tradelog.matching import DEFAULT_TAX_RULES, TaxRules, sell_tax_per_unit


PRICES = [0, 1, 49, 50, 51, 99, 100, 999, 1_000, 49_999, 50_000,
          123_456, 250_000_000, 300_000_000, 999_999_999]
ITEMS = [-1, 0, 554, 9731, 1221, 13190, 558, 379]  # incl. exempt (13190 bond, 558 mind, 379 lobster)


class TestGeTaxParity:
    def test_ge_tax_matches_model_verbatim(self):
        """flip.tax.ge_tax == flip.model.ge_tax on a representative sweep."""
        exempt = tax.DEFAULT_EXEMPT_IDS
        max_err = 0
        for p in PRICES:
            for item_id in ITEMS:
                a = tax.ge_tax(p, item_id, exempt_ids=exempt)
                b = model.ge_tax(p, item_id, exempt_ids=exempt)
                assert a == b, f"mismatch p={p} item={item_id}: tax={a} model={b}"
                max_err = max(max_err, abs(a - b))
        assert max_err == 0

    def test_default_args_match(self):
        """Same defaults (rate 0.02, cap 5M, min 50, DEFAULT_EXEMPT_IDS)."""
        for p in PRICES:
            for item_id in ITEMS:
                assert tax.ge_tax(p, item_id) == model.ge_tax(
                    p, item_id, exempt_ids=tax.DEFAULT_EXEMPT_IDS)

    def test_exemptions_and_floor(self):
        assert tax.ge_tax(1_000, 13190) == 0          # bond exempt
        assert tax.ge_tax(1_000, 558) == 0            # mind rune exempt
        assert tax.ge_tax(49, 554) == 0               # below min price
        assert tax.ge_tax(50, 554) == 1               # floor(50*0.02) == 1
        assert tax.ge_tax(1_000, 554) == 20           # floor(1000*0.02)
        assert tax.ge_tax(300_000_000, 554) == 5_000_000  # capped

    def test_constants_are_frozen_effective(self):
        assert tax.TAX_RATE == 0.02
        assert tax.TAX_CAP_PER_ITEM == 5_000_000
        assert tax.TAX_MIN_PRICE == 50


class TestMatchingRoutesThroughTax:
    def test_taxrules_delegates_to_tax_ge_tax(self):
        rules = TaxRules()
        for p in PRICES:
            for item_id in ITEMS:
                assert rules.per_unit(p, item_id) == tax.ge_tax(
                    p, item_id, exempt_ids=rules.exempt_ids)

    def test_sell_tax_per_unit_wrapper(self):
        assert sell_tax_per_unit(1_000, 554) == tax.ge_tax(1_000, 554)
        assert sell_tax_per_unit(1_000, 13190) == 0

    def test_ge_tax_is_taxs_symbol(self):
        # matching imports ge_tax from flip.tax, not flip.model.
        import flip.tradelog.matching as m
        assert m.ge_tax is tax.ge_tax
