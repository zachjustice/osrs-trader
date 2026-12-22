package com.qualityflippingalgorithm.history;

import javax.annotation.Nullable;

/**
 * The Price History graph's one state value for the current offer view,
 * changed only through the pure transitions below. Every open of a new
 * view and every close takes a new generation, so a reply sent for an
 * earlier view never applies, even when the same item is reopened.
 */
final class PriceHistoryView
{
	enum Stage
	{
		CLOSED,
		LOADING,
		READY
	}

	final Stage stage;
	final long generation;
	final OfferScreen offer;
	@Nullable
	final PriceSnapshot snapshot;

	private PriceHistoryView(Stage stage, long generation, OfferScreen offer, @Nullable PriceSnapshot snapshot)
	{
		this.stage = stage;
		this.generation = generation;
		this.offer = offer;
		this.snapshot = snapshot;
	}

	static PriceHistoryView initial()
	{
		return new PriceHistoryView(Stage.CLOSED, 0, OfferScreen.NONE, null);
	}

	/** Starts loading a new view, unless this offer's view is already open. */
	PriceHistoryView open(OfferScreen offer)
	{
		if (stage != Stage.CLOSED && this.offer.sameOffer(offer))
		{
			return this;
		}
		return new PriceHistoryView(Stage.LOADING, generation + 1, offer, null);
	}

	/** Discards the view and its snapshot. */
	PriceHistoryView close()
	{
		return stage == Stage.CLOSED ? this : new PriceHistoryView(Stage.CLOSED, generation + 1, OfferScreen.NONE, null);
	}

	/** Applies a reply only to the loading view it was requested for. */
	PriceHistoryView receive(long generation, PriceSnapshot snapshot)
	{
		if (stage != Stage.LOADING || generation != this.generation)
		{
			return this;
		}
		return new PriceHistoryView(Stage.READY, generation, offer, snapshot);
	}
}
