package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.FlipStats;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.List;

/**
 * Every flip the server has matched, arranged so any time range is a lookup
 * rather than a scan.
 *
 * The Stats card offers six ranges and the operator flips between them
 * freely, so re-asking the server per range would be six requests for data
 * that never changed. Instead one GET /api/flips is folded into this: lots
 * sorted by sell-completion time, with running totals beside them. A range
 * is then a binary search for its first lot plus two subtractions -- O(log
 * n), no allocation, and no network. A refetch only happens when a flip
 * actually closes.
 *
 * Immutable once built; the plugin swaps the whole ledger on each fetch,
 * which is what lets the client thread build one while the EDT still reads
 * the old one.
 */
public class StatsLedger
{
	private static final StatsLedger EMPTY = new StatsLedger(new long[0], new long[1], new long[1]);

	/** Sell-completion times, ascending. */
	private final long[] times;

	/** profitPrefix[i] is the profit of the first i lots. Length times.length + 1. */
	private final long[] profitPrefix;

	private final long[] costPrefix;

	private StatsLedger(long[] times, long[] profitPrefix, long[] costPrefix)
	{
		this.times = times;
		this.profitPrefix = profitPrefix;
		this.costPrefix = costPrefix;
	}

	public static StatsLedger empty()
	{
		return EMPTY;
	}

	/**
	 * Lots with no sell-completion time are dropped, not bucketed at zero:
	 * the server itself refuses to date them (flip/tradelog/matching.py
	 * surfaces them as unmatched), and a lot placed at the epoch would sit
	 * in "All" while vanishing from every rolling range, which reads as a
	 * bug rather than as missing data.
	 */
	public static StatsLedger of(FlipStats stats)
	{
		List<FlipStats.Lot> lots = new ArrayList<>();
		for (FlipStats.Item item : stats.getItems())
		{
			for (FlipStats.Lot lot : item.getLots())
			{
				if (lot.getSellCompletedAtMs() != null)
				{
					lots.add(lot);
				}
			}
		}
		if (lots.isEmpty())
		{
			return EMPTY;
		}
		lots.sort(Comparator.comparingLong(lot -> lot.getSellCompletedAtMs()));

		int n = lots.size();
		long[] times = new long[n];
		long[] profitPrefix = new long[n + 1];
		long[] costPrefix = new long[n + 1];
		for (int i = 0; i < n; i++)
		{
			FlipStats.Lot lot = lots.get(i);
			times[i] = lot.getSellCompletedAtMs();
			profitPrefix[i + 1] = profitPrefix[i] + lot.getProfit();
			costPrefix[i + 1] = costPrefix[i] + lot.getBuyCost();
		}
		return new StatsLedger(times, profitPrefix, costPrefix);
	}

	/** Every flip that closed at or after {@code startMs}. */
	public StatsView slice(long startMs)
	{
		int from = lowerBound(startMs);
		int n = times.length;
		return new StatsView(
			profitPrefix[n] - profitPrefix[from],
			n - from,
			costPrefix[n] - costPrefix[from]);
	}

	/**
	 * Index of the first lot at or after {@code startMs}, or the array length
	 * if there is none. Hand-rolled rather than Arrays.binarySearch, which
	 * picks an arbitrary index among equal keys -- the boundary is inclusive,
	 * so a lot that closed exactly on it must count.
	 */
	private int lowerBound(long startMs)
	{
		int lo = 0;
		int hi = times.length;
		while (lo < hi)
		{
			int mid = (lo + hi) >>> 1;
			if (times[mid] < startMs)
			{
				lo = mid + 1;
			}
			else
			{
				hi = mid;
			}
		}
		return lo;
	}
}
