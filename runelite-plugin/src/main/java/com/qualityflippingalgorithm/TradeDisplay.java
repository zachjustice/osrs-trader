package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.CharacterAccess;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.SellGuidance;
import com.qualityflippingalgorithm.api.ShortlistItem;
import java.util.List;
import java.util.function.Predicate;
import javax.annotation.Nullable;

import static com.qualityflippingalgorithm.QfaPlugin.NO_ITEM;
import static com.qualityflippingalgorithm.QfaPlugin.isStale;

/**
 * One Trade frame. An open Offer owns the price and Wiki link, while Skip
 * still identifies the live Decision pin. A retained snapshot has no action.
 */
final class TradeDisplay
{
	enum Card
	{
		DISCONNECTED, UNSUPPORTED, CONFIRM, INACTIVE, IDENTIFYING,
		EXHAUSTED, GUIDANCE, SALE, SALE_PENDING, ALLOCATED_SALE,
		LOADING, UNAVAILABLE, VIEW_ITEM, VIEW_PREVIOUS_ITEM, VIEW_QUOTE, VIEW_PREVIOUS,
		PENDING, FULL, EMPTY, SEARCH, ALTERNATIVES, BUY, PREVIOUS, QUOTE, PREVIOUS_QUOTE
	}

	final Card card;
	final int wikiItem;
	@Nullable final ShortlistItem skip;
	@Nullable final Double scoredAt;
	@Nullable final SellGuidance sale;

	private TradeDisplay(Card card, int wikiItem, @Nullable ShortlistItem skip, @Nullable Double scoredAt,
		@Nullable SellGuidance sale)
	{
		this.card = card;
		this.wikiItem = wikiItem;
		this.skip = skip;
		this.scoredAt = scoredAt;
		this.sale = sale;
	}

	private static TradeDisplay message(Card card)
	{
		return new TradeDisplay(card, NO_ITEM, null, null, null);
	}

	@Nullable
	static Card blocked(boolean disconnected, boolean unsupported, @Nullable CharacterDetection detection,
		@Nullable CharacterAccess access, boolean identifying)
	{
		if (disconnected)
		{
			return Card.DISCONNECTED;
		}
		if (unsupported)
		{
			return Card.UNSUPPORTED;
		}
		String outcome = detection == null ? null : detection.outcome();
		if (CharacterDetection.CONFIRMATION_NEEDED.equals(outcome))
		{
			return Card.CONFIRM;
		}
		if (access != null ? access.inactive() : CharacterDetection.INACTIVE.equals(outcome))
		{
			return Card.INACTIVE;
		}
		return identifying ? Card.IDENTIFYING : null;
	}

	/** Refresh retains the list for display and lookup deduplication, but releases its buy allocations. */
	static boolean referenceOnly(GeContext screen, @Nullable RecommendationSession.Pin pin)
	{
		return !screen.isSale() && pin == null;
	}

	static TradeDisplay choose(@Nullable Card blocked, AdviceMode advice, GeContext screen,
		ShortlistDisplay list, @Nullable RecommendationSession.Pin pin, boolean previewing,
		List<ShortlistItem> items, @Nullable Double listTime, @Nullable ItemQuote quote,
		@Nullable PersonalQuotes.Failure failure, Predicate<ItemQuote> current, long now)
	{
		if (blocked != null)
		{
			return message(blocked);
		}
		int id = screen.itemId;
		if (advice.kind() == AdviceMode.Kind.SELL_ONLY)
		{
			List<SellGuidance> sales = advice.guidance();
			if (screen.isSale())
			{
				for (SellGuidance row : sales)
				{
					if (row.itemId() == id && row.units() > 0)
					{
						return new TradeDisplay(Card.ALLOCATED_SALE, NO_ITEM, null, advice.oldestSaleScore(), row);
					}
				}
				return message(Card.EXHAUSTED);
			}
			return sales.isEmpty() ? message(Card.EXHAUSTED)
				: new TradeDisplay(Card.GUIDANCE, NO_ITEM, null, advice.oldestSaleScore(), null);
		}
		RecommendationSession.Pin buy = list.buy;
		ShortlistItem skip = pin != null && buy != null && pin.itemId == buy.itemId ? pin.item : null;
		if (id != NO_ITEM)
		{
			boolean matched = items.stream().anyMatch(item -> item.getItemId() == id);
			boolean quoted = !matched && quote != null && quote.getItemId() == id;
			Double score = matched ? listTime : quoted ? quote.scoredAt() : null;
			boolean valid = matched || quoted && current.test(quote);
			if (screen.isSale())
			{
				return new TradeDisplay(valid && !isStale(score, now) ? Card.SALE : Card.SALE_PENDING,
					id, null, matched || valid ? score : null, null);
			}
			Card card;
			if (matched && referenceOnly(screen, pin))
			{
				card = Card.VIEW_PREVIOUS_ITEM;
			}
			else if (!matched && !quoted)
			{
				card = failure == null ? Card.LOADING : Card.UNAVAILABLE;
			}
			else if (screen.kind == GeContext.Kind.BUY && (!valid || isStale(score, now)))
			{
				card = Card.LOADING;
			}
			else
			{
				card = matched ? Card.VIEW_ITEM : valid ? Card.VIEW_QUOTE : Card.VIEW_PREVIOUS;
			}
			return new TradeDisplay(card, id, skip, score, null);
		}
		if (buy == null)
		{
			return new TradeDisplay(list.card(), NO_ITEM, null, list.scoredAt, null);
		}
		if (skip != null && !items.isEmpty())
		{
			boolean listed = buy.stage == RecommendationSession.Pin.Stage.LISTED;
			if (screen.kind == GeContext.Kind.SEARCH && listed)
			{
				return new TradeDisplay(Card.SEARCH, buy.itemId, skip, listTime, null);
			}
			if (screen.kind != GeContext.Kind.SEARCH && !previewing && (items.size() > 1 || !listed))
			{
				return new TradeDisplay(Card.ALTERNATIVES, buy.itemId, skip, listTime, null);
			}
		}
		boolean verified = skip != null && list.card() == Card.BUY;
		if (buy.quote != null)
		{
			return new TradeDisplay(verified && current.test(buy.quote) ? Card.QUOTE : Card.PREVIOUS_QUOTE,
				buy.itemId, skip, buy.quote.scoredAt(), null);
		}
		return new TradeDisplay(verified ? Card.BUY : Card.PREVIOUS, buy.itemId, skip, list.scoredAt, null);
	}
}
