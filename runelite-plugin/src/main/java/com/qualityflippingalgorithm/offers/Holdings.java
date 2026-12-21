package com.qualityflippingalgorithm.offers;

import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import javax.annotation.Nullable;

/**
 * Which items the operator still holds an unsold part of a GE buy of, and
 * the price of that buy, from their own offers.
 *
 * Break-even is worked out from this price while an item is held. Once the
 * buy is fully sold, an old break-even only stretches the Spread Rail, so
 * the card uses its own buy price instead.
 *
 * The price is local, not the server's last buy price: the server learns of
 * a new buy only when the evidence is next delivered, so after a re-buy it
 * would briefly bring back the old, far-off price.
 *
 * Units are a running balance per item, clamped at zero. A sale of units the
 * operator never bought on the GE (loot) is not part of a flip and must not
 * cancel a later buy. A buy that filled nothing is not a cost basis.
 *
 * Offers are ordered by when they finished, else when they were posted. An
 * offer still filling in a slot counts as the latest, because its fills are
 * happening now; an unfinished record in no slot keeps its own time, so a
 * later sell still clears it. Ties put sells before buys, so a tie can only
 * err toward still showing break-even while a buy is open, never hide it.
 *
 * The partition's evidence feeds the walk through {@link Fill}.
 *
 * Pure: {@link OfferTracker} calls it on the client thread and publishes the
 * result for the EDT.
 */
final class Holdings
{
	private static final Comparator<Fill> WALK_ORDER = Comparator
		.comparing((Fill fill) -> fill.live)
		.thenComparingLong(fill -> fill.settledMs)
		.thenComparing(fill -> fill.buy)
		.thenComparingLong(fill -> fill.postedMs)
		.thenComparing(fill -> fill.uuid, Comparator.nullsFirst(Comparator.<String>naturalOrder()));

	private Holdings()
	{
	}

	/** What the walk needs of one offer, whichever store recorded it. */
	static final class Fill
	{
		final int itemId;
		@Nullable
		final String uuid;
		final boolean buy;
		final long price;
		final int filled;
		/** Still filling in a GE slot, so the latest thing that happened. */
		final boolean live;
		final long settledMs;
		final long postedMs;

		private Fill(int itemId, @Nullable String uuid, boolean buy, long price, int filled, boolean live,
			long settledMs, long postedMs)
		{
			this.itemId = itemId;
			this.uuid = uuid;
			this.buy = buy;
			this.price = price;
			this.filled = filled;
			this.live = live;
			this.settledMs = settledMs;
			this.postedMs = postedMs;
		}

		static Fill of(int itemId, @Nullable String uuid, boolean buy, long price, int filled, boolean live,
			@Nullable Long completedAtMs, @Nullable Long postedAtMs)
		{
			long posted = postedAtMs != null ? postedAtMs : 0;
			return new Fill(itemId, uuid, buy, price, filled, live,
				completedAtMs != null ? completedAtMs : posted, posted);
		}
	}

	/** @return the held items' buy prices, by item id; an item not held is absent. */
	static Map<Integer, Long> heldBuyPrices(List<Fill> all)
	{
		Map<Integer, List<Fill>> byItem = new HashMap<>();
		for (Fill fill : all)
		{
			if (fill.filled > 0)
			{
				byItem.computeIfAbsent(fill.itemId, id -> new ArrayList<>()).add(fill);
			}
		}
		Map<Integer, Long> held = new HashMap<>();
		for (Map.Entry<Integer, List<Fill>> entry : byItem.entrySet())
		{
			List<Fill> fills = entry.getValue();
			fills.sort(WALK_ORDER);
			long balance = 0;
			Long buyPrice = null;
			for (Fill fill : fills)
			{
				if (fill.buy)
				{
					balance += fill.filled;
					buyPrice = fill.price;
				}
				else
				{
					balance = Math.max(0, balance - fill.filled);
				}
			}
			if (balance > 0)
			{
				held.put(entry.getKey(), buyPrice);
			}
		}
		return Collections.unmodifiableMap(held);
	}
}
