package com.qualityflippingalgorithm.history;

import java.util.EnumMap;
import java.util.Map;
import javax.annotation.Nullable;

/**
 * The offer view and its range requests. A missing map entry is unrequested,
 * a null value is pending, and a snapshot is a completed request, including
 * empty and failed replies. Generations isolate replies from earlier offers.
 */
final class PriceHistoryView
{
	final long generation;
	final OfferScreen offer;
	private final Map<PriceHistoryRange, PriceSnapshot> snapshots;

	private PriceHistoryView(long generation, OfferScreen offer, Map<PriceHistoryRange, PriceSnapshot> snapshots)
	{
		this.generation = generation;
		this.offer = offer;
		this.snapshots = snapshots;
	}

	static PriceHistoryView initial()
	{
		return new PriceHistoryView(0, OfferScreen.NONE, new EnumMap<>(PriceHistoryRange.class));
	}

	boolean isClosed()
	{
		return offer == OfferScreen.NONE;
	}

	PriceHistoryView open(OfferScreen offer)
	{
		return this.offer.sameOffer(offer) ? this
			: new PriceHistoryView(generation + 1, offer, new EnumMap<>(PriceHistoryRange.class));
	}

	PriceHistoryView close()
	{
		return isClosed() ? this : open(OfferScreen.NONE);
	}

	boolean requested(PriceHistoryRange range)
	{
		return snapshots.containsKey(range);
	}

	@Nullable
	PriceSnapshot snapshot(PriceHistoryRange range)
	{
		return snapshots.get(range);
	}

	PriceHistoryView request(PriceHistoryRange range)
	{
		return withSnapshot(range, null);
	}

	PriceHistoryView receive(long generation, PriceHistoryRange range, PriceSnapshot snapshot)
	{
		if (isClosed() || generation != this.generation || !requested(range) || snapshot(range) != null)
		{
			return this;
		}
		return withSnapshot(range, snapshot);
	}

	private PriceHistoryView withSnapshot(PriceHistoryRange range, @Nullable PriceSnapshot snapshot)
	{
		Map<PriceHistoryRange, PriceSnapshot> updated = new EnumMap<>(PriceHistoryRange.class);
		updated.putAll(snapshots);
		updated.put(range, snapshot);
		return new PriceHistoryView(generation, offer, updated);
	}
}
