package com.qualityflippingalgorithm.history;

import java.util.Arrays;
import java.util.List;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;

public class PriceAxisTest
{
	private static void assertAxis(long lower, long upper, PriceAxis axis)
	{
		assertEquals("lower", lower, axis.lower);
		assertEquals("upper", upper, axis.upper);
	}

	@Test
	public void hundredToTwoHundredPadsTenPercentEachSide()
	{
		assertAxis(90, 210, PriceAxis.fit(100, 200));
	}

	@Test
	public void paddingRoundsOutwardToAReadableUnit()
	{
		// Spread 65,433 pads 6,543.3 a side to 1,228,023.7-1,306,543.3; a 5,000 GP unit rounds outward.
		assertAxis(1_225_000, 1_310_000, PriceAxis.fit(1_234_567, 1_300_000));
		// A sub-GP padding still widens the axis by a whole GP on each side.
		assertAxis(99, 102, PriceAxis.fit(100, 101));
	}

	@Test
	public void flatDataGetsOneGpEachSideWhereZeroAllows()
	{
		assertAxis(999, 1001, PriceAxis.fit(1000, 1000));
		assertAxis(0, 2, PriceAxis.fit(1, 1));
		assertAxis(0, 1, PriceAxis.fit(0, 0));
	}

	@Test
	public void paddingNeverGoesBelowZero()
	{
		// 5-100 would pad to -4.5.
		assertAxis(0, 110, PriceAxis.fit(5, 100));
	}

	@Test
	public void bothLinesAndIsolatedSpikesSetTheScale()
	{
		PriceSnapshot snapshot = PriceSnapshot.of(0, 3000, 300, Arrays.asList(
			new PricePoint(300, 150, 140),
			new PricePoint(600, 200, null),
			new PricePoint(900, null, 100),
			new PricePoint(1200, 150, 140)));

		assertAxis(90, 210, PriceAxis.fit(snapshot));
	}

	@Test
	public void shortPlotsStillShowAScaleWhenOnlyOneRoundTickFits()
	{
		// A 100 GP step would leave only 200 inside the 110-220 GP axis.
		assertEquals(Arrays.asList(110L, 220L), PriceAxis.fit(120, 210).ticks(2));
	}

	@Test
	public void ticksAreReadableAndInsideTheAxis()
	{
		PriceAxis axis = PriceAxis.fit(100, 200);
		List<Long> ticks = axis.ticks(4);

		assertEquals(Arrays.asList(100L, 150L, 200L), ticks);
		for (long tick : PriceAxis.fit(1_234_567, 1_300_000).ticks(4))
		{
			assertTrue(tick >= 1_225_000 && tick <= 1_310_000);
			assertEquals("readable multiple", 0, tick % 10_000);
		}
	}
}
