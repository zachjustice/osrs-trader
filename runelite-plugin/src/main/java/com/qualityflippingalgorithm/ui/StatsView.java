package com.qualityflippingalgorithm.ui;

import javax.annotation.Nullable;

/**
 * One time range's realized performance, in the shape the Stats card draws
 * it. Produced by {@link StatsLedger#slice}; pure and Swing-free so the
 * arithmetic is testable without a panel, same as {@link TradeView}.
 */
public class StatsView
{
	/** After-tax gold across every flip in the range. Negative on a loss. */
	public final long profit;

	/** Matched lots in the range -- one buy quantity paired to one sell. */
	public final int flips;

	/** Gold spent on the buy side of those lots, the denominator of ROI. */
	public final long buyCost;

	StatsView(long profit, int flips, long buyCost)
	{
		this.profit = profit;
		this.flips = flips;
		this.buyCost = buyCost;
	}

	/** True when no flip closed in this range at all. */
	public boolean isEmpty()
	{
		return flips == 0;
	}

	/**
	 * Profit as a part of the gold committed, matching the server's own
	 * definition in flip/tradelog/matching.py's rank_items.
	 *
	 * @return null when nothing was spent -- a return on no outlay is
	 *         undefined, and the card must draw that as unknown rather than
	 *         as 0%, which would read as "you broke even".
	 */
	@Nullable
	public Double roi()
	{
		return buyCost == 0 ? null : (double) profit / (double) buyCost;
	}
}
