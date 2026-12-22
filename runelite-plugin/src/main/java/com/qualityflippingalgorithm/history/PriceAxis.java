package com.qualityflippingalgorithm.history;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * The shared GP scale for both lines. It covers every plotted value,
 * isolated spikes included, padded by 10% of the spread on each side and
 * rounded outward to a readable unit, never below zero. Flat data gets at
 * least 1 GP on each side where zero allows. Arithmetic stays in whole GP
 * tenths so 100-200 GP lands exactly on 90-210 GP.
 */
public final class PriceAxis
{
	private static final int MAX_INTERVALS = 4;

	public final long lower;
	public final long upper;

	PriceAxis(long lower, long upper)
	{
		this.lower = lower;
		this.upper = upper;
	}

	/** Null when the snapshot has no values to scale. */
	@Nullable
	static PriceAxis fit(PriceSnapshot snapshot)
	{
		long min = Long.MAX_VALUE;
		long max = Long.MIN_VALUE;
		for (PricePoint point : snapshot.points)
		{
			for (PricePoint.Side side : PricePoint.Side.values())
			{
				Integer value = point.value(side);
				if (value != null)
				{
					min = Math.min(min, value);
					max = Math.max(max, value);
				}
			}
		}
		return min > max ? null : fit(min, max);
	}

	static PriceAxis fit(long min, long max)
	{
		long spread = max - min;
		// Ten times the padding on each side: 10% of the spread, or 1 GP when flat.
		long padTenths = spread > 0 ? spread : 10;
		long rangeTenths = 10 * spread + 2 * padTenths;
		long unit = readableAtMost(rangeTenths / 100);
		long lower = Math.max(0, Math.floorDiv(10 * min - padTenths, 10 * unit) * unit);
		long upper = -Math.floorDiv(-(10 * max + padTenths), 10 * unit) * unit;
		return new PriceAxis(lower, Math.max(upper, lower + 1));
	}

	/** GP labels at a readable step inside the axis, lowest first. */
	List<Long> ticks(int availableIntervals)
	{
		int intervals = Math.min(MAX_INTERVALS, availableIntervals);
		long step = readableAtLeast((upper - lower + intervals - 1) / intervals);
		List<Long> ticks = new ArrayList<>();
		for (long tick = -Math.floorDiv(-lower, step) * step; tick <= upper; tick += step)
		{
			ticks.add(tick);
		}
		// A coarse step can leave just one multiple inside a short plot.
		return ticks.size() < 2 ? List.of(lower, upper) : Collections.unmodifiableList(ticks);
	}

	/** The largest 1, 2 or 5 times a power of ten not above the limit, at least 1. */
	static long readableAtMost(long limit)
	{
		long best = 1;
		for (long power = 1; power <= limit && power > 0; power *= 10)
		{
			for (long factor : new long[] {1, 2, 5})
			{
				if (factor * power <= limit)
				{
					best = factor * power;
				}
			}
		}
		return best;
	}

	/** The smallest 1, 2 or 5 times a power of ten not below the floor. */
	static long readableAtLeast(long floor)
	{
		for (long power = 1; ; power *= 10)
		{
			for (long factor : new long[] {1, 2, 5})
			{
				if (factor * power >= floor)
				{
					return factor * power;
				}
			}
		}
	}
}
