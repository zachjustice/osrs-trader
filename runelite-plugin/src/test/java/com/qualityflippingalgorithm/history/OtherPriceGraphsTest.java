package com.qualityflippingalgorithm.history;

import com.qualityflippingalgorithm.history.OtherPriceGraphs.Toggle;
import java.util.Arrays;
import java.util.Collections;
import org.junit.Test;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class OtherPriceGraphsTest
{
	private static final Toggle UNRELATED = new Toggle("tradeHistory", "Trade history", "true");

	@Test
	public void aDisabledOfferChartLeavesTheChatboxFree()
	{
		assertFalse(OtherPriceGraphs.offerChartEnabled(Arrays.asList(UNRELATED,
			new Toggle("offerPageGraph", "Show graph on offer page", "false"),
			new Toggle("slotGraph", "Graph in slot history", "true"))));
	}

	@Test
	public void anEnabledOrNeverChangedOfferChartClaimsTheChatbox()
	{
		assertTrue(OtherPriceGraphs.offerChartEnabled(Collections.singletonList(
			new Toggle("offerPageGraph", "Show graph on offer page", "true"))));
		assertTrue("an unset setting is at its default, on", OtherPriceGraphs.offerChartEnabled(Collections.singletonList(
			new Toggle("offerPageGraph", "Show graph on offer page", null))));
	}

	@Test
	public void withoutAnOfferSpecificSettingAnyChartSettingDecides()
	{
		assertFalse(OtherPriceGraphs.offerChartEnabled(Arrays.asList(UNRELATED, new Toggle("priceChart", "Price chart", "false"))));
		assertTrue(OtherPriceGraphs.offerChartEnabled(Arrays.asList(UNRELATED, new Toggle("priceChart", "Price chart", "true"))));
	}

	@Test
	public void noRecognisableChartSettingYields()
	{
		assertTrue(OtherPriceGraphs.offerChartEnabled(Collections.singletonList(
			new Toggle("tradeHistory", "Trade history", "false"))));
	}
}
