package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.TradeDisplay.Card;
import javax.annotation.Nullable;

/**
 * The last buy or empty result for this Sidebar context. Refresh releases
 * the Decision pin immediately. The visible snapshot can outlive it until
 * a replacement arrives, even across a detour to an open offer.
 *
 * This value never supplies game input, Decisions or search suggestions.
 * Skip, acceptance and binding changes retire it. A membership recheck
 * leaves prices for reference only until capacity and prices are known.
 */
final class ShortlistDisplay
{
	static final ShortlistDisplay PENDING = new ShortlistDisplay(Card.PENDING, null, null);
	private static final ShortlistDisplay FULL = new ShortlistDisplay(Card.FULL, null, null);

	private final Card kind;
	@Nullable final RecommendationSession.Pin buy;
	@Nullable final Double scoredAt;
	@Nullable final PersonalQuotes.Failure failure;

	private ShortlistDisplay(Card kind, @Nullable RecommendationSession.Pin buy, @Nullable Double scoredAt)
	{
		this(kind, buy, scoredAt, null);
	}

	private ShortlistDisplay(Card kind, @Nullable RecommendationSession.Pin buy, @Nullable Double scoredAt,
		@Nullable PersonalQuotes.Failure failure)
	{
		this.kind = kind;
		this.failure = failure;
		this.buy = buy;
		this.scoredAt = scoredAt;
	}

	ShortlistDisplay answered(@Nullable RecommendationSession.Pin pin, int remainingSlots, @Nullable Double generatedAt)
	{
		if (pin == null)
		{
			return new ShortlistDisplay(remainingSlots <= 0 ? Card.FULL : Card.EMPTY, null, generatedAt);
		}
		// A new list that no longer contains the pin cannot freshen its last price.
		return pin.stage == RecommendationSession.Pin.Stage.LISTED
			? new ShortlistDisplay(Card.BUY, pin, generatedAt)
			: new ShortlistDisplay(Card.PREVIOUS, pin, scoredAt);
	}

	ShortlistDisplay selected(RecommendationSession.Pin pin, @Nullable Double generatedAt)
	{
		return new ShortlistDisplay(Card.BUY, pin, generatedAt);
	}

	/** The previous allocation has not been verified under the new capacity. */
	ShortlistDisplay checkingCapacity()
	{
		return buy == null ? PENDING : new ShortlistDisplay(Card.PREVIOUS, buy, scoredAt);
	}

	/** A known full GE takes precedence over a pending or older list. Keep a full answer's own age. */
	ShortlistDisplay withCapacity(@Nullable Integer freeSlots)
	{
		return freeSlots != null && freeSlots == 0 && kind != Card.FULL ? FULL : this;
	}

	/** The Decision pin may hold an earlier Quote while the current context has no price. */
	ShortlistDisplay checked(@Nullable RecommendationSession.Pin pin, boolean received,
		@Nullable PersonalQuotes.Failure failure)
	{
		if (pin == null)
		{
			return this;
		}
		return new ShortlistDisplay(received && failure == null ? Card.BUY : Card.PREVIOUS, pin, scoredAt, failure);
	}

	Card card()
	{
		return kind;
	}
}
