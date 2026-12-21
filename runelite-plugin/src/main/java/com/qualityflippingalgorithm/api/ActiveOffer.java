package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Comparator;
import java.util.HashSet;
import java.util.List;
import java.util.Objects;
import java.util.Set;

/** One active buy or sell in a complete live GE snapshot; terminal offers are absent. */
public final class ActiveOffer
{
	private final int slot;
	@SerializedName("item_id")
	private final int itemId;
	@SerializedName("is_buy")
	private final boolean buy;

	public ActiveOffer(int slot, int itemId, boolean buy)
	{
		if (slot < 0 || slot >= RecommendationRequest.MAX_SLOTS || itemId < 1)
		{
			throw new IllegalArgumentException("invalid active offer");
		}
		this.slot = slot;
		this.itemId = itemId;
		this.buy = buy;
	}

	public int slot() { return slot; }

	/** Validate and freeze a complete snapshot. An absent snapshot is never an empty one. */
	public static List<ActiveOffer> snapshot(Collection<ActiveOffer> offers)
	{
		if (offers == null || offers.size() > RecommendationRequest.MAX_SLOTS)
		{
			throw new IllegalArgumentException("complete active offers required");
		}
		List<ActiveOffer> copy = new ArrayList<>(offers);
		Set<Integer> slots = new HashSet<>();
		for (ActiveOffer offer : copy)
		{
			if (offer == null || !slots.add(offer.slot))
			{
				throw new IllegalArgumentException("duplicate active slot");
			}
		}
		copy.sort(Comparator.comparingInt(offer -> offer.slot));
		return List.copyOf(copy);
	}

	@Override
	public boolean equals(Object other)
	{
		if (!(other instanceof ActiveOffer))
		{
			return false;
		}
		ActiveOffer o = (ActiveOffer) other;
		return slot == o.slot && itemId == o.itemId && buy == o.buy;
	}

	@Override
	public int hashCode()
	{
		return Objects.hash(slot, itemId, buy);
	}
}
