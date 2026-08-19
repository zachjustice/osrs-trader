package com.flipcopilot.ui;

import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.ShortlistItem;
import javax.annotation.Nullable;

/**
 * One item's numbers, in the shape the trade card draws them.
 *
 * The Sidebar shows the same twelve figures whether they came from the live
 * shortlist ({@link ShortlistItem}) or from an on-demand quote for an item
 * the operator has an offer screen open on ({@link ItemQuote}). The two API
 * types carry those figures identically except for nullability, so this
 * flattens both into one value and the card renders exactly one thing.
 *
 * Pure and Swing-free on purpose: {@link #of(ItemQuote)} is where a quote's
 * boxed nulls get resolved, so that step is testable without a panel.
 */
class TradeView
{
	final int itemId;
	final String name;
	final int buy;
	final int sell;
	final int qty;
	final double netUnit;
	final double eProfit;
	final double score;
	@Nullable
	final Integer instaBuy;
	@Nullable
	final Integer instaSell;
	@Nullable
	final Integer lastBuyPrice;
	@Nullable
	final Integer lastSellPrice;
	/** The first filter check this item fails, or null if it passes every one. */
	@Nullable
	final String rejected;

	private TradeView(int itemId, String name, int buy, int sell, int qty,
		double netUnit, double eProfit, double score,
		@Nullable Integer instaBuy, @Nullable Integer instaSell,
		@Nullable Integer lastBuyPrice, @Nullable Integer lastSellPrice, @Nullable String rejected)
	{
		this.itemId = itemId;
		this.name = name;
		this.buy = buy;
		this.sell = sell;
		this.qty = qty;
		this.netUnit = netUnit;
		this.eProfit = eProfit;
		this.score = score;
		this.instaBuy = instaBuy;
		this.instaSell = instaSell;
		this.lastBuyPrice = lastBuyPrice;
		this.lastSellPrice = lastSellPrice;
		this.rejected = rejected;
	}

	static TradeView of(ShortlistItem item)
	{
		return new TradeView(item.getItemId(), item.getName(), item.getBuy(), item.getSell(), item.getQty(),
			item.getNetUnit(), item.getEProfit(), item.getScore(),
			item.getInstaBuy(), item.getInstaSell(), item.getLastBuyPrice(), item.getLastSellPrice(), null);
	}

	/**
	 * @throws IllegalArgumentException if the quote has no price at all --
	 *         callers must check {@link ItemQuote#hasQuote()} first and show
	 *         the message card instead, since a card with no buy price has
	 *         nothing to draw.
	 */
	static TradeView of(ItemQuote quote)
	{
		if (!quote.hasQuote())
		{
			throw new IllegalArgumentException("quote for item " + quote.getItemId() + " has no price");
		}
		return new TradeView(quote.getItemId(), quote.getName(), quote.getBuy(), quote.getSell(), quote.getQty(),
			// A quote that has a price always has these three too -- they are
			// nulled as a set, see ItemQuote's javadoc.
			orZero(quote.getNetUnit()), orZero(quote.getEProfit()), orZero(quote.getScore()),
			quote.getInstaBuy(), quote.getInstaSell(), quote.getLastBuyPrice(), quote.getLastSellPrice(),
			quote.getRejected());
	}

	private static double orZero(@Nullable Double value)
	{
		return value != null ? value : 0d;
	}
}
