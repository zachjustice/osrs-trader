package com.qualityflippingalgorithm.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.Random;
import org.junit.Test;

public class HoldingsTest
{
	private static final int ITEM = 6332;

	private static Holdings.Fill buy(String uuid, long price, int filled, boolean live, Long completedAt, Long postedAt)
	{
		return Holdings.Fill.of(ITEM, uuid, true, price, filled, live, completedAt, postedAt);
	}

	private static Holdings.Fill sell(String uuid, int filled, boolean live, Long completedAt, Long postedAt)
	{
		return Holdings.Fill.of(ITEM, uuid, false, 0, filled, live, completedAt, postedAt);
	}

	/** The result must not depend on the order the store happens to list offers in. */
	private static void assertHeldPriceInEveryOrder(Long expected, List<Holdings.Fill> fills)
	{
		Random random = new Random(7);
		for (int i = 0; i < 50; i++)
		{
			List<Holdings.Fill> shuffled = new ArrayList<>(fills);
			Collections.shuffle(shuffled, random);
			Map<Integer, Long> held = Holdings.heldBuyPrices(shuffled);
			assertEquals(expected, held.get(ITEM));
		}
	}

	// The reported case: a filled buy, a cancelled sell that sold nothing, and
	// a live sell with no fills yet.
	@Test
	public void aLiveSellWithNoFillsLeavesTheBuyHeld()
	{
		assertHeldPriceInEveryOrder(118L, Arrays.asList(
			buy("b", 118, 11000, false, 100L, 50L),
			sell("cancelled", 0, false, 200L, 150L),
			sell("live", 0, true, null, 300L)));
	}

	// A live buy and a live sell of one item tie as "latest". The buy must stay
	// held whichever order they are listed in.
	@Test
	public void aLiveBuyAndALiveSellTieWithoutHidingTheBuy()
	{
		assertHeldPriceInEveryOrder(120L, Arrays.asList(
			sell("live-sell", 40, true, null, 10L),
			buy("live-buy", 120, 40, true, null, 20L)));
	}

	@Test
	public void theLastBuyOfSeveralLiveBuysSetsThePrice()
	{
		assertHeldPriceInEveryOrder(125L, Arrays.asList(
			buy("early", 120, 10, true, null, 10L),
			buy("late", 125, 10, true, null, 20L)));
	}

	@Test
	public void sellsSameMillisecondAsTheirBuyDoNotCancelIt()
	{
		assertHeldPriceInEveryOrder(5L, Arrays.asList(
			buy("b", 5, 10, false, 100L, 90L),
			sell("s", 10, false, 100L, 95L),
			buy("b2", 5, 3, false, 100L, 99L)));
	}

	@Test
	public void aFullySoldItemIsNotHeld()
	{
		assertNull(Holdings.heldBuyPrices(Arrays.asList(
			buy("b", 5, 10, false, 100L, 90L),
			sell("s", 10, false, 200L, 150L))).get(ITEM));
	}
}
