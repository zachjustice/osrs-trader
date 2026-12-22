package com.qualityflippingalgorithm.history;

import org.junit.Test;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class OtherPriceGraphsTest
{
	@Test
	public void inactivePluginCannotClaimTheChatboxEvenWithChartsEnabled()
	{
		assertFalse(OtherPriceGraphs.offerChartEnabled(false, "true"));
	}

	@Test
	public void activePluginClaimsTheChatboxUnlessOfferChartsAreDisabled()
	{
		assertTrue(OtherPriceGraphs.offerChartEnabled(true, null));
		assertTrue(OtherPriceGraphs.offerChartEnabled(true, "true"));
		assertFalse(OtherPriceGraphs.offerChartEnabled(true, "false"));
	}
}
