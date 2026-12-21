package com.qualityflippingalgorithm.history;

import javax.annotation.Nullable;

/**
 * One Wiki average interval: insta-buy is the high average and insta-sell
 * the low average, in GP per item. Either is null when nobody traded that
 * side during the interval.
 */
public final class PricePoint
{
	public final long timestampSec;
	@Nullable
	public final Integer high;
	@Nullable
	public final Integer low;

	public PricePoint(long timestampSec, @Nullable Integer high, @Nullable Integer low)
	{
		this.timestampSec = timestampSec;
		this.high = high;
		this.low = low;
	}

	@Nullable
	Integer value(Side side)
	{
		return side == Side.HIGH ? high : low;
	}

	/** The two plotted lines. */
	public enum Side
	{
		HIGH,
		LOW
	}
}
