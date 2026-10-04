package com.flipcopilot.offers;

import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/**
 * Which items the operator still holds an unsold part of a GE buy of, and
 * the price of that buy, worked out from their own offer history -- never
 * from market prices. The Sidebar shows break-even only for these items
 * (issue #151): once a buy is fully sold, a break-even against it is noise
 * that stretches the Spread Rail.
 *
 * Per item, the offers are walked in time order as a running balance:
 * filled buy units add to it and filled sell units take from it. The balance
 * never goes below zero, because a sale of units the operator did not buy on
 * the GE (loot) is not part of a flip and must not cancel a later buy. An
 * item is held while its balance is above zero, and its price is the last
 * buy in that walk that filled at least one unit. A buy cancelled with
 * nothing filled is not a cost basis, so it never sets the price.
 *
 * The price is local on purpose. The server's last buy price learns of a
 * new buy only when the observation outbox next drains, so a break-even
 * against it would briefly come back at the old, far-off price after a
 * re-buy -- the same staleness LastBuyPriceCache avoids by taking the price
 * from the client.
 *
 * An offer's time is when it finished, falling back to when it was posted,
 * then to zero. An offer still unfinished in a GE slot counts as the latest
 * one: its fills are happening now. An unfinished record that is not in a
 * slot (a row the class doc of OfferTracker calls frozen, or one that ended
 * while the plugin was off) keeps its own time instead, so a later sell
 * still clears it. When a buy and a sell of one item fill at the same time
 * this order is approximate, which can only err toward still showing
 * break-even while a buy is open.
 *
 * Pure on purpose: {@link OfferTracker} calls it on the client thread and
 * publishes the result for the EDT.
 */
final class Holdings
{
	private Holdings()
	{
	}

	/**
	 * @param liveFilled the current cumulative fill of each offer still in a
	 *                   GE slot, by uuid. The compact history only records an
	 *                   offer's post and its end, so without this a buy that
	 *                   is partly filled would count as zero.
	 * @return the held items' buy prices, by item id; an item not held is absent.
	 */
	static Map<Integer, Long> heldBuyPrices(OfferHistoryFile.PluginJson model, Map<String, Integer> liveFilled)
	{
		Map<Integer, Long> held = new HashMap<>();
		for (OfferHistoryFile.TradeEntry entry : model.trades)
		{
			List<OfferHistoryFile.OfferRecord> offers = new ArrayList<>(entry.h.offers);
			// List.sort is stable, so offers with the same time keep the order
			// the tracker first saw them in.
			offers.sort(Comparator.comparingLong(offer -> orderMs(offer, liveFilled)));
			long balance = 0;
			Long buyPrice = null;
			for (OfferHistoryFile.OfferRecord offer : offers)
			{
				long filled = Math.max(offer.qtyFilled, liveFilled.getOrDefault(offer.uuid, 0));
				if (filled == 0)
				{
					continue;
				}
				if (offer.buy)
				{
					balance += filled;
					buyPrice = offer.price;
				}
				else
				{
					balance = Math.max(0, balance - filled);
				}
			}
			if (balance > 0)
			{
				held.put(entry.id, buyPrice);
			}
		}
		return Collections.unmodifiableMap(held);
	}

	private static long orderMs(OfferHistoryFile.OfferRecord offer, Map<String, Integer> liveFilled)
	{
		if (liveFilled.containsKey(offer.uuid) && !OfferTracker.isTerminalState(offer.state))
		{
			return Long.MAX_VALUE;
		}
		if (offer.completedAtMs != null)
		{
			return offer.completedAtMs;
		}
		return offer.tradeStartedAt != null ? offer.tradeStartedAt : 0;
	}
}
