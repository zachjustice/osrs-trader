package com.flipcopilot.offers;

import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;

/**
 * Which items the operator still holds an unsold part of a GE buy of, worked
 * out from their own offer history -- never from market prices. The Sidebar
 * shows break-even only for these items (issue #151): once a buy is fully
 * sold, a break-even against it is noise that stretches the Spread Rail.
 *
 * Per item, the offers are walked in time order as a running balance:
 * filled buy units add to it and filled sell units take from it. The balance
 * never goes below zero, because a sale of units the operator did not buy on
 * the GE (loot) is not part of a flip and must not cancel a later buy. An
 * item is held while its balance is above zero.
 *
 * An offer's time is when it finished (falling back to when it was posted).
 * An offer that has not finished counts as the latest one: its fills are
 * happening now. When a buy and a sell of one item fill at the same time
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
	 */
	static Set<Integer> heldItemIds(OfferHistoryFile.PluginJson model, Map<String, Integer> liveFilled)
	{
		Set<Integer> held = new HashSet<>();
		for (OfferHistoryFile.TradeEntry entry : model.trades)
		{
			List<OfferHistoryFile.OfferRecord> offers = new ArrayList<>(entry.h.offers);
			// List.sort is stable, so offers with the same time keep the order
			// the tracker first saw them in.
			offers.sort(Comparator.comparingLong(Holdings::orderMs));
			long balance = 0;
			for (OfferHistoryFile.OfferRecord offer : offers)
			{
				long filled = Math.max(offer.qtyFilled, liveFilled.getOrDefault(offer.uuid, 0));
				balance = offer.buy ? balance + filled : Math.max(0, balance - filled);
			}
			if (balance > 0)
			{
				held.add(entry.id);
			}
		}
		return Collections.unmodifiableSet(held);
	}

	private static long orderMs(OfferHistoryFile.OfferRecord offer)
	{
		if (!OfferTracker.isTerminalState(offer.state))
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
