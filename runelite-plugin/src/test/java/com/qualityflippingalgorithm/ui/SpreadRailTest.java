package com.qualityflippingalgorithm.ui;

import static org.junit.Assert.assertEquals;

import org.junit.Test;

public class SpreadRailTest
{
	private static final double EPS = 1e-9;

	@Test
	public void rangeCoversTheSpreadAndInstaPricesWithPadding()
	{
		SpreadRail.Range range = SpreadRail.range(1_000, 1_100, 1_120, 980, null);

		// Known prices span 980..1120 (140 gp); each side gets 12% padding.
		assertEquals(980 - 16.8, range.lo, EPS);
		assertEquals(1_120 + 16.8, range.hi, EPS);
	}

	// A far-off break-even from an old buy stretches the rail. That is why
	// the panel passes one only while the operator still holds the item.
	@Test
	public void rangeStretchesToIncludeABreakEven()
	{
		SpreadRail.Range range = SpreadRail.range(1_000, 1_100, 1_120, 980, 2_000L);

		double pad = (2_000 - 980) * 0.12d;
		assertEquals(980 - pad, range.lo, EPS);
		assertEquals(2_000 + pad, range.hi, EPS);
	}

	@Test
	public void flatRangeStillHasWidth()
	{
		SpreadRail.Range range = SpreadRail.range(500, 500, null, null, null);

		assertEquals(499, range.lo, EPS);
		assertEquals(501, range.hi, EPS);
	}
}
