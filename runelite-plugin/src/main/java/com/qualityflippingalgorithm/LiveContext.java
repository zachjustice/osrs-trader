package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.ActiveOffer;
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
	private final String membership;
	private final boolean f2pWorld;

	public LiveContext(long gold, int freeSlots, Collection<ActiveOffer> activeOffers, long revision)
	{
		this.gold = gold;
		this.freeSlots = freeSlots;
		this.activeOffers = ActiveOffer.snapshot(activeOffers);
		this.revision = revision;
		this.membership = "member";
		this.f2pWorld = false;
	}

	public LiveContext(long gold, int freeSlots, Collection<ActiveOffer> activeOffers, long revision,
		String membership, boolean f2pWorld)
	{
		if (!"member".equals(membership) && !"f2p".equals(membership))
		{
			throw new IllegalArgumentException("current membership is required");
		}
		int usable = "member".equals(membership) ? 8 : 3;
		if (freeSlots < 0 || freeSlots + activeOffers.size() > usable || activeOffers.stream().anyMatch(o -> o.slot() >= usable))
		{
			throw new IllegalArgumentException("live Slots exceed the current game context");
		}
		this.gold = gold;
		this.freeSlots = freeSlots;
		this.activeOffers = ActiveOffer.snapshot(activeOffers);
		this.revision = revision;
		this.membership = membership;
		this.f2pWorld = f2pWorld;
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

	public String membership() { return membership; }
	public boolean f2pWorld() { return f2pWorld; }

	@Override
	public boolean equals(Object other)
	{
		if (!(other instanceof LiveContext))
		{
			return false;
		}
		LiveContext o = (LiveContext) other;
		return gold == o.gold && freeSlots == o.freeSlots && revision == o.revision && f2pWorld == o.f2pWorld
			&& membership.equals(o.membership) && activeOffers.equals(o.activeOffers);
	}

	@Override
	public int hashCode()
	{
		return Objects.hash(gold, freeSlots, activeOffers, revision, membership, f2pWorld);
	}
}
