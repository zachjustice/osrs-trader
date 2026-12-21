package com.qualityflippingalgorithm.highlight;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.api.TaxConfig;
import com.google.gson.Gson;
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

	// The /api/tax-config body the server sends, so the cap and rate come from
	// the server's rule rather than constants typed into the plugin.
	static TaxConfig serverTaxConfig()
	{
		return new Gson().fromJson("{\"tax_rate\":0.02,\"tax_cap_per_item\":5000000,"
			+ "\"tax_min_price\":50,\"exempt_item_ids\":[13190,558,379]}", TaxConfig.class);
	}

	@Test
	public void proceedsNearTheCapTransition()
	{
		// Checked by hand: 2% of the price floored, at most 5,000,000 gp.
		TaxConfig taxConfig = serverTaxConfig();
		assertEquals(299_999_999, BreakEven.netProceeds(304_999_999, NOT_EXEMPT_ITEM, taxConfig));
		assertEquals(300_000_000, BreakEven.netProceeds(305_000_000, NOT_EXEMPT_ITEM, taxConfig));
		assertEquals(245_000_000, BreakEven.netProceeds(249_999_999, NOT_EXEMPT_ITEM, taxConfig));
		assertEquals(245_000_246, BreakEven.netProceeds(250_000_246, NOT_EXEMPT_ITEM, taxConfig));
		assertEquals(245_000_245, BreakEven.netProceeds(250_000_245, NOT_EXEMPT_ITEM, taxConfig));
	}

	@Test
	public void cappedPurchaseBreaksEvenAtCostPlusTheCap()
	{
		// A search around the percentage estimate returned 306,122,444 gp.
		assertEquals(305_000_000, BreakEven.breakEvenPrice(300_000_000, NOT_EXEMPT_ITEM, serverTaxConfig()));
	}

	@Test
	public void purchaseJustAboveTheCapTransitionBreaksEvenAtCostPlusTheCap()
	{
		// The percentage estimate (250,000,252 gp) already recovers this cost
		// but is six coins above the lowest price that does.
		assertEquals(250_000_246, BreakEven.breakEvenPrice(245_000_246, NOT_EXEMPT_ITEM, serverTaxConfig()));
	}

	@Test
	public void purchasesAroundTheCapTransitionBreakEvenAtTheLowestCoveringPrice()
	{
		TaxConfig taxConfig = serverTaxConfig();
		long[] costs = {244_999_999L, 245_000_000L, 245_000_001L, 245_000_245L, 245_000_246L, 245_000_247L};
		for (long cost : costs)
		{
			long breakEven = BreakEven.breakEvenPrice(cost, NOT_EXEMPT_ITEM, taxConfig);
			assertTrue("covers " + cost, BreakEven.netProceeds(breakEven, NOT_EXEMPT_ITEM, taxConfig) >= cost);
			assertTrue("lowest for " + cost, BreakEven.netProceeds(breakEven - 1, NOT_EXEMPT_ITEM, taxConfig) < cost);
		}
	}

	@Test
	public void uncappedPurchaseBreaksEvenAtThePercentagePrice()
	{
		// 2% of 1,020,408 floors to 20,408 gp, leaving exactly 1,000,000; one
		// coin less leaves 999,999.
		assertEquals(1_020_408, BreakEven.breakEvenPrice(1_000_000, NOT_EXEMPT_ITEM, serverTaxConfig()));
	}

	@Test
	public void exemptPurchaseAboveTheCapBreaksEvenAtCost()
	{
		assertEquals(300_000_000, BreakEven.breakEvenPrice(300_000_000, EXEMPT_BOND, serverTaxConfig()));
	}

	@Test
	public void purchaseBelowTheTaxFloorBreaksEvenAtCost()
	{
		assertEquals(49, BreakEven.breakEvenPrice(49, NOT_EXEMPT_ITEM, serverTaxConfig()));
	}
}
