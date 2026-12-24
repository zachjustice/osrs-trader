package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.HeldBuy;
import javax.annotation.Nullable;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.List;

/**
 * Immutable Character snapshot. Keep the server lots in sell-completion
 * order for local History and Stats filters. Held purchases stay separate,
 * including when a Character has yet to sell anything.
 */
public class StatsLedger
{
	private static final StatsLedger EMPTY = new StatsLedger(List.of(), null, new long[0], new long[1], new long[1]);

	/** Sell-completion times, ascending. */
	private final long[] times;

	/** profitPrefix[i] is the profit of the first i lots. Length times.length + 1. */
	private final long[] profitPrefix;

	private final long[] costPrefix;

	private final List<FlipStats.Lot> sales;
	@Nullable private final List<HeldBuy> held;

	@Nullable
	public List<HeldBuy> heldBuys()
	{
		return held;
	}

	private StatsLedger(List<FlipStats.Lot> sales, @Nullable List<HeldBuy> held,
		long[] times, long[] profitPrefix, long[] costPrefix)
	{
		this.sales = List.copyOf(sales);
		this.held = held == null ? null : List.copyOf(held);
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
		if (lots.isEmpty() && stats.getHeldBuys() == null)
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
		return new StatsLedger(lots, stats.getHeldBuys(), times, profitPrefix, costPrefix);
	}

	/** Use buy time only for the unsold remainder. Undated evidence belongs to All. */
	List<HeldBuy> heldSince(long startMs, ItemFilter filter)
	{
		if (held == null)
		{
			return List.of();
		}
		List<HeldBuy> rows = new ArrayList<>();
		for (HeldBuy buy : held)
		{
			Long time = buy.boughtAtMs();
			if ((time == null ? startMs == Long.MIN_VALUE : time >= startMs)
				&& filter.matches(buy.itemId(), buy.name()))
			{
				rows.add(buy);
			}
		}
		rows.sort(Comparator.comparing(HeldBuy::boughtAtMs, Comparator.nullsLast(Comparator.reverseOrder())));
		return rows;
	}

	HistoryResults results(long startMs, ItemFilter filter, HistoryResults.Sort sort)
	{
		return new HistoryResults(sales.subList(lowerBound(startMs), sales.size()), filter, sort);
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
