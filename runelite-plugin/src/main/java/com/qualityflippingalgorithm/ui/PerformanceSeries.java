package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.FlipStats.Lot;
import java.util.ArrayList;
import java.util.List;

/** Partition the selected sales once for both chart measures. */
final class PerformanceSeries
{
	static final class Interval
	{
		final long from;
		final long through;
		long net;
		long units;

		Interval(long from, long through)
		{
			this.from = from;
			this.through = through;
		}
	}

	final List<Interval> intervals = new ArrayList<>();
	long tax;
	long units;
	int wins;
	int losses;

	/**
	 * Equal rolling intervals start at the selected boundary, or the first
	 * sale for All. The final interval includes now and any later client
	 * timestamps admitted by StatsLedger's lower-bound-only filter.
	 */
	PerformanceSeries(List<Lot> sales, long start, long now, StatsWindow window)
	{
		if (sales.isEmpty())
		{
			return;
		}
		if (window == StatsWindow.ALL)
		{
			start = sales.stream().mapToLong(Lot::getSellCompletedAtMs).min().getAsLong();
		}
		long end = Math.max(now, sales.stream().mapToLong(Lot::getSellCompletedAtMs).max().getAsLong());
		int count = (int) Math.min(end - start + 1, columns(window));
		long width = Math.max(1, (end - start) / count);
		for (int i = 0; i < count; i++)
		{
			long through = i == count - 1 ? end : start + (i + 1) * width - 1;
			intervals.add(new Interval(start + i * width, through));
		}
		for (Lot sale : sales)
		{
			int index = (int) Math.min(count - 1, (sale.getSellCompletedAtMs() - start) / width);
			Interval interval = intervals.get(index);
			interval.net += sale.getProfit();
			interval.units += sale.getQty();
			tax += sale.getTax();
			units += sale.getQty();
			if (sale.getProfit() > 0)
			{
				wins++;
			}
			else if (sale.getProfit() < 0)
			{
				losses++;
			}
		}
	}

	private static int columns(StatsWindow window)
	{
		switch (window)
		{
			case W1: return 7;
			case D30: return 10;
			default: return 12;
		}
	}
}
