package com.flipcopilot.highlight;

import static org.junit.Assert.assertEquals;

import com.flipcopilot.api.TaxConfig;
import java.util.Arrays;
import org.junit.Test;

/**
 * Verifies the Java port of flip/tax.py:101-118 against the same literal
 * values asserted in tests/test_tax.py (rate 2%, cap 5M, floor 50gp, bond
 * exempt) -- no live RuneLite client needed for this part.
 */
public class BreakEvenTest
{
	private static final int NOT_EXEMPT_ITEM = 554;
	private static final int EXEMPT_BOND = 13190;

	private static TaxConfig defaultTaxConfig()
	{
		return new TaxConfig(0.02, 5_000_000L, 50, Arrays.asList(13190, 558, 379));
	}

	@Test
	public void taxPerUnitMatchesPythonReference()
	{
		TaxConfig taxConfig = defaultTaxConfig();
		assertEquals(0, BreakEven.taxPerUnit(49, NOT_EXEMPT_ITEM, taxConfig));
		assertEquals(1, BreakEven.taxPerUnit(50, NOT_EXEMPT_ITEM, taxConfig));
		assertEquals(20, BreakEven.taxPerUnit(1_000, NOT_EXEMPT_ITEM, taxConfig));
		assertEquals(5_000_000, BreakEven.taxPerUnit(300_000_000, NOT_EXEMPT_ITEM, taxConfig));
	}

	@Test
	public void taxPerUnitZeroForExemptItem()
	{
		TaxConfig taxConfig = defaultTaxConfig();
		assertEquals(0, BreakEven.taxPerUnit(1_000, EXEMPT_BOND, taxConfig));
	}

	@Test
	public void breakEvenPriceCoversCostBasisAfterTax()
	{
		TaxConfig taxConfig = defaultTaxConfig();
		long lastBuyPrice = 1_000;
		long breakEven = BreakEven.breakEvenPrice(lastBuyPrice, NOT_EXEMPT_ITEM, taxConfig);

		// The break-even price must be the *smallest* price that nets at
		// least the cost basis -- one gp less must fall short.
		assertEquals(true, BreakEven.netProceeds(breakEven, NOT_EXEMPT_ITEM, taxConfig) >= lastBuyPrice);
		assertEquals(true, BreakEven.netProceeds(breakEven - 1, NOT_EXEMPT_ITEM, taxConfig) < lastBuyPrice);
	}

	@Test
	public void breakEvenPriceIsExactForExemptItem()
	{
		// No tax at all -> break-even is exactly the cost basis.
		TaxConfig taxConfig = defaultTaxConfig();
		assertEquals(1_000, BreakEven.breakEvenPrice(1_000, EXEMPT_BOND, taxConfig));
	}
}
