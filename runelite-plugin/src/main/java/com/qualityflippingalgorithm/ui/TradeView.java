package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.ShortlistItem;
import java.util.Collection;
import java.util.List;
import javax.annotation.Nullable;

/**
 * One item's numbers, in the shape the trade card draws them.
 *
 * The Sidebar shows the same figures whether they came from the live
 * shortlist ({@link ShortlistItem}) or from an on-demand quote for an item
 * the operator has an offer screen open on ({@link ItemQuote}). The two API
 * types carry those figures identically except for nullability, so this
 * flattens both into one value and the card renders exactly one thing.
 *
 * buy/sell/qty/netUnit/eProfit/score are nullable: an item can have no fitted
 * buy/sell plan at all (e.g. too little price history, or genuinely no
 * profitable spread), in which case the card still has something to show --
 * insta prices, the operator's own last trades, and (if set) why the item
 * was rejected -- it just cannot draw the plan-dependent rows. remainingBuyLimit
 * is never null: it does not depend on a priced plan existing.
 *
 * Pure and Swing-free on purpose: {@link #of(ItemQuote)} is where a quote's
 * boxed nulls get resolved, so that step is testable without a panel.
 */
class TradeView
{
	final int itemId;
	final String name;
	@Nullable
	final Integer buy;
	@Nullable
	final Integer sell;
	@Nullable
	final Integer qty;
	@Nullable
	final Double netUnit;
	@Nullable
	final Double eProfit;
	@Nullable
	final Double score;
	@Nullable
	final Integer instaBuy;
	@Nullable
	final Integer instaSell;
	@Nullable
	final Long lastBuyPrice;
	@Nullable
	final Long lastSellPrice;
	/**
	 * The buy price break-even is worked out from. A held buy wins, because a
	 * sell is judged against what the operator paid. Without one the card's own
	 * buy price stands in, so a buying card still shows where it would break
	 * even. It comes from the client's offers, not {@link #lastBuyPrice}, which
	 * the server learns of late.
	 */
	@Nullable
	final Long breakEvenBasis;
	@Nullable
	final Integer fullQty;
	final long remainingBuyLimit;
	/** The first filter check this item fails, or null if it passes every one. */
	@Nullable
	final String rejected;
	/** The personal constraints on qty this Plugin knows how to explain; empty for a Recommendation. */
	final List<CapacityReason> capacityReasons;

	private TradeView(int itemId, String name, @Nullable Integer buy, @Nullable Integer sell, @Nullable Integer qty,
		@Nullable Double netUnit, @Nullable Double eProfit, @Nullable Double score,
		@Nullable Integer instaBuy, @Nullable Integer instaSell,
		@Nullable Long lastBuyPrice, @Nullable Long lastSellPrice, @Nullable Long breakEvenBasis,
		@Nullable Integer fullQty, long remainingBuyLimit, @Nullable String rejected, Collection<String> capacityReasons)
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
		this.breakEvenBasis = breakEvenBasis;
		this.fullQty = fullQty;
		this.remainingBuyLimit = remainingBuyLimit;
		this.rejected = rejected;
		this.capacityReasons = CapacityReason.parse(capacityReasons);
	}

	/** The funded quantity can be smaller than the proposal. The product can exceed one stack. */
	@Nullable
	Long totalCost()
	{
		return buy == null || qty == null ? null : (long) buy * qty;
	}

	@Nullable
	Double roi()
	{
		return netUnit == null || buy == null || buy <= 0 ? null : netUnit / buy;
	}

	boolean hasSummary()
	{
		return buy != null || sell != null || qty != null || eProfit != null;
	}

	@Nullable
	private static Long breakEvenBasis(@Nullable Long heldBuyPrice, @Nullable Integer cardBuyPrice)
	{
		if (heldBuyPrice != null)
		{
			return heldBuyPrice;
		}
		return cardBuyPrice == null ? null : Long.valueOf(cardBuyPrice);
	}

	/**
	 * @param heldBuyPrice the operator's last buy price while they still hold
	 *                     part of what they bought of this item, else null
	 *                     ({@link com.qualityflippingalgorithm.offers.OfferTracker#heldBuyPrice}).
	 */
	static TradeView of(ShortlistItem item, @Nullable Long heldBuyPrice)
	{
		return new TradeView(item.getItemId(), item.getName(), item.getBuy(), item.getSell(), item.getQty(),
			item.getNetUnit(), item.getEProfit(), item.getScore(),
			item.getInstaBuy(), item.getInstaSell(), item.getLastBuyPrice(), item.getLastSellPrice(),
			breakEvenBasis(heldBuyPrice, item.getBuy()),
			item.getFullQty(), item.getRemainingBuyLimit(), null, List.of());
	}

	/**
	 * Unlike a {@link ShortlistItem} (which only ever holds items that passed
	 * every filter and so always has a plan), an on-demand quote can have no
	 * priced plan at all -- callers do not need to check
	 * {@link ItemQuote#hasQuote()} first; this carries the quote through
	 * either way, with buy/sell/qty/netUnit/eProfit/score left null when
	 * there is no plan. `heldBuyPrice` is as for {@link #of(ShortlistItem, Long)}.
	 */
	static TradeView of(ItemQuote quote, @Nullable Long heldBuyPrice)
	{
		return new TradeView(quote.getItemId(), quote.getName(), quote.getBuy(), quote.getSell(), quote.getQty(),
			quote.getNetUnit(), quote.getEProfit(), quote.getScore(),
			quote.getInstaBuy(), quote.getInstaSell(), quote.getLastBuyPrice(), quote.getLastSellPrice(),
			breakEvenBasis(heldBuyPrice, quote.getBuy()),
			quote.getFullQty(), quote.getRemainingBuyLimit(), quote.getRejected(), quote.getCapacityReasons());
	}
}
