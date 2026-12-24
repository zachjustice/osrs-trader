package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.FlipStats.Lot;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.function.ToLongFunction;

/** One filtered set of realized lots. The item and trade views use the same sales. */
final class HistoryResults
{
	enum Sort
	{
		RECENT, HIGHEST, LOWEST;

		<T> Comparator<T> order(ToLongFunction<T> recent, ToLongFunction<T> net)
		{
			Comparator<T> newest = Comparator.comparingLong(recent).reversed();
			Comparator<T> profit = Comparator.comparingLong(net);
			switch (this)
			{
				case HIGHEST: return profit.reversed().thenComparing(newest);
				case LOWEST: return profit.thenComparing(newest);
				default: return newest;
			}
		}
	}

	static final class Item
	{
		final int id;
		final String name;
		long lastSale;
		long net;
		long units;
		int count;

		Item(int id, String name)
		{
			this.id = id;
			this.name = name;
		}

		void add(Lot lot)
		{
			lastSale = Math.max(lastSale, lot.getSellCompletedAtMs());
			net += lot.getProfit();
			units += lot.getQty();
			count++;
		}
	}

	final List<Lot> sales = new ArrayList<>();
	final List<Item> items;
	final StatsView totals;

	HistoryResults(List<Lot> range, ItemFilter filter, Sort sort)
	{
		Map<Integer, Item> grouped = new LinkedHashMap<>();
		long profit = 0;
		long cost = 0;
		for (Lot lot : range)
		{
			if (filter.matches(lot.getItemId(), lot.getItemName()))
			{
				sales.add(lot);
				grouped.computeIfAbsent(lot.getItemId(), id -> new Item(id, lot.getItemName())).add(lot);
				profit += lot.getProfit();
				cost += lot.getBuyCost();
			}
		}
		totals = new StatsView(profit, sales.size(), cost);
		items = new ArrayList<>(grouped.values());
		items.sort(sort.order(item -> item.lastSale, item -> item.net));
		sales.sort(sort.order(Lot::getSellCompletedAtMs, Lot::getProfit));
	}
}
