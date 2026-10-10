package com.flipcopilot;

import com.flipcopilot.api.ActiveOffer;
import java.util.Collection;
import java.util.List;
import java.util.Objects;

/**
 * The personal context one Quote or Recommendation request is asked under:
 * the game's spendable gold, free Slots and complete active Offer snapshot,
 * plus the revision of accepted shared history. Captured together so a request
 * never mixes one read's Slots with another read's Offers, and compared whole
 * so any change makes earlier answers stale.
 */
public final class LiveContext
{
	private final long gold;
	private final int freeSlots;
	private final List<ActiveOffer> activeOffers;
	private final long revision;

	public LiveContext(long gold, int freeSlots, Collection<ActiveOffer> activeOffers, long revision)
	{
		this.gold = gold;
		this.freeSlots = freeSlots;
		this.activeOffers = ActiveOffer.snapshot(activeOffers);
		this.revision = revision;
	}

	public long gold()
	{
		return gold;
	}

	public int freeSlots()
	{
		return freeSlots;
	}

	public List<ActiveOffer> activeOffers()
	{
		return activeOffers;
	}

	public long revision()
	{
		return revision;
	}

	@Override
	public boolean equals(Object other)
	{
		if (!(other instanceof LiveContext))
		{
			return false;
		}
		LiveContext o = (LiveContext) other;
		return gold == o.gold && freeSlots == o.freeSlots && revision == o.revision && activeOffers.equals(o.activeOffers);
	}

	@Override
	public int hashCode()
	{
		return Objects.hash(gold, freeSlots, activeOffers, revision);
	}
}
