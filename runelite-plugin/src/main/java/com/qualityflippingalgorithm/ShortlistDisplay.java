package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.ui.QfaPanel;
import java.util.function.Predicate;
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
	private enum Kind
	{
		PENDING, FULL, EMPTY, BUY, PREVIOUS
	}

	static final ShortlistDisplay PENDING = new ShortlistDisplay(Kind.PENDING, null, null);
	private static final ShortlistDisplay FULL = new ShortlistDisplay(Kind.FULL, null, null);

	private final Kind kind;
	@Nullable final RecommendationSession.Pin buy;
	@Nullable private final Double scoredAt;
	@Nullable private final PersonalQuotes.Failure failure;

	private ShortlistDisplay(Kind kind, @Nullable RecommendationSession.Pin buy, @Nullable Double scoredAt)
	{
		this(kind, buy, scoredAt, null);
	}

	private ShortlistDisplay(Kind kind, @Nullable RecommendationSession.Pin buy, @Nullable Double scoredAt,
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
			return new ShortlistDisplay(remainingSlots <= 0 ? Kind.FULL : Kind.EMPTY, null, generatedAt);
		}
		// A new list that no longer contains the pin cannot freshen its last price.
		return pin.stage == RecommendationSession.Pin.Stage.LISTED
			? new ShortlistDisplay(Kind.BUY, pin, generatedAt)
			: new ShortlistDisplay(Kind.PREVIOUS, pin, scoredAt);
	}

	ShortlistDisplay selected(RecommendationSession.Pin pin, @Nullable Double generatedAt)
	{
		return new ShortlistDisplay(Kind.BUY, pin, generatedAt);
	}

	/** The previous allocation has not been verified under the new capacity. */
	ShortlistDisplay checkingCapacity()
	{
		return buy == null ? PENDING : new ShortlistDisplay(Kind.PREVIOUS, buy, scoredAt);
	}

	/** A known full GE takes precedence over a pending or older list. Keep a full answer's own age. */
	ShortlistDisplay withCapacity(@Nullable Integer freeSlots)
	{
		return freeSlots != null && freeSlots == 0 && kind != Kind.FULL ? FULL : this;
	}

	/** The Decision pin may hold an earlier Quote while the current context has no price. */
	ShortlistDisplay checked(@Nullable RecommendationSession.Pin pin, boolean received,
		@Nullable PersonalQuotes.Failure failure)
	{
		if (pin == null)
		{
			return this;
		}
		return new ShortlistDisplay(received && failure == null ? Kind.BUY : Kind.PREVIOUS, pin, scoredAt, failure);
	}

	/** A Quote can expire while an open offer covers the pin. Check it at display time. */
	@Nullable
	Double show(QfaPanel panel, Predicate<ItemQuote> current)
	{
		switch (kind)
		{
			case PENDING:
				panel.showRecommendationsPending();
				break;
			case FULL:
				panel.showAllSlotsFilled();
				break;
			case EMPTY:
				panel.showNoCandidates();
				break;
			case PREVIOUS:
			case BUY:
				if (buy.quote != null)
				{
					if (kind == Kind.BUY && current.test(buy.quote))
					{
						panel.showCandidateFromQuote(buy.quote);
					}
					else
					{
						panel.showPreviousQuote(buy.quote, failure);
					}
					return buy.quote.scoredAt();
				}
				if (kind == Kind.BUY)
				{
					panel.showCandidate(buy.item);
				}
				else
				{
					panel.showDroppedCandidate(buy.item, failure);
				}
				break;
		}
		return scoredAt;
	}
}
