package com.qualityflippingalgorithm.history;

import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.List;

/**
 * One loaded range for one offer view. The time window is fixed when the
 * request is sent and never moves afterwards, so the axis stays put through
 * Price and Quantity Prompts.
 */
public final class PriceSnapshot
{
	public enum Outcome
	{
		TRADES,
		NO_TRADES,
		UNAVAILABLE
	}

	public final long startSec;
	public final long endSec;
	public final long stepSec;
	/** Inside the window, oldest first. Empty unless the outcome is TRADES. */
	public final List<PricePoint> points;
	public final Outcome outcome;

	private PriceSnapshot(long startSec, long endSec, long stepSec, List<PricePoint> points, Outcome outcome)
	{
		this.startSec = startSec;
		this.endSec = endSec;
		this.stepSec = stepSec;
		this.points = points;
		this.outcome = outcome;
	}

	public static PriceSnapshot unavailable(long startSec, long endSec, long stepSec)
	{
		return new PriceSnapshot(startSec, endSec, stepSec, Collections.emptyList(), Outcome.UNAVAILABLE);
	}

	/** Keeps the points inside [startSec, endSec]; No trades when neither side has a value there. */
	public static PriceSnapshot of(long startSec, long endSec, long stepSec, List<PricePoint> points)
	{
		List<PricePoint> kept = new ArrayList<>();
		boolean traded = false;
		for (PricePoint point : points)
		{
			if (point.timestampSec < startSec || point.timestampSec > endSec)
			{
				continue;
			}
			kept.add(point);
			traded |= point.high != null || point.low != null;
		}
		if (!traded)
		{
			return new PriceSnapshot(startSec, endSec, stepSec, Collections.emptyList(), Outcome.NO_TRADES);
		}
		kept.sort(Comparator.comparingLong(p -> p.timestampSec));
		return new PriceSnapshot(startSec, endSec, stepSec, Collections.unmodifiableList(kept), Outcome.TRADES);
	}
}
