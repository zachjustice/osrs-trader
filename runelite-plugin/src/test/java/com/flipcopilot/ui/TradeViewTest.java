package com.flipcopilot.ui;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;

import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.ShortlistItem;
import com.google.gson.Gson;
import org.junit.Test;

public class TradeViewTest
{
	private final Gson gson = new Gson();

	@Test
	public void quotePreservesLargeOfferPrices()
	{
		ItemQuote quote = gson.fromJson(
			"{\"item_id\":554,\"last_buy_price\":3000000000,\"last_sell_price\":4000000000}",
			ItemQuote.class);

		TradeView view = TradeView.of(quote, true);
		assertEquals(Long.valueOf(3_000_000_000L), view.lastBuyPrice);
		assertEquals(Long.valueOf(4_000_000_000L), view.lastSellPrice);
	}

	@Test
	public void shortlistPreservesLargeOfferPrices()
	{
		ShortlistItem item = gson.fromJson(
			"{\"item_id\":554,\"last_buy_price\":3000000000,\"last_sell_price\":4000000000}",
			ShortlistItem.class);

		TradeView view = TradeView.of(item, true);
		assertEquals(Long.valueOf(3_000_000_000L), view.lastBuyPrice);
		assertEquals(Long.valueOf(4_000_000_000L), view.lastSellPrice);
	}

	// Bought and not yet fully sold, or partly sold: the operator still
	// holds units, so break-even is worked out from the last buy.
	@Test
	public void breakEvenBasisIsTheLastBuyWhileTheOperatorHoldsTheItem()
	{
		assertEquals(Long.valueOf(100L), TradeView.of(shortlisted(100L), true).breakEvenBasis);
		assertEquals(Long.valueOf(100L), TradeView.of(quoted(100L), true).breakEvenBasis);
	}

	// Fully sold: break-even is hidden, but "Last buy" still shows.
	@Test
	public void breakEvenBasisIsHiddenOnceTheBoughtQuantityIsFullySold()
	{
		TradeView fromShortlist = TradeView.of(shortlisted(100L), false);
		assertNull(fromShortlist.breakEvenBasis);
		assertEquals(Long.valueOf(100L), fromShortlist.lastBuyPrice);

		TradeView fromQuote = TradeView.of(quoted(100L), false);
		assertNull(fromQuote.breakEvenBasis);
		assertEquals(Long.valueOf(100L), fromQuote.lastBuyPrice);
	}

	@Test
	public void breakEvenBasisIsUnknownWithoutALastBuy()
	{
		assertNull(TradeView.of(shortlisted(null), true).breakEvenBasis);
		assertNull(TradeView.of(quoted(null), true).breakEvenBasis);
	}

	private ShortlistItem shortlisted(Long lastBuy)
	{
		return gson.fromJson("{\"item_id\":554,\"last_buy_price\":" + lastBuy + "}", ShortlistItem.class);
	}

	private ItemQuote quoted(Long lastBuy)
	{
		return gson.fromJson("{\"item_id\":554,\"last_buy_price\":" + lastBuy + "}", ItemQuote.class);
	}
}
