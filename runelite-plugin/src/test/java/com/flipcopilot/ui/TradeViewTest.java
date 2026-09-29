package com.flipcopilot.ui;

import static org.junit.Assert.assertEquals;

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

		TradeView view = TradeView.of(quote);
		assertEquals(Long.valueOf(3_000_000_000L), view.lastBuyPrice);
		assertEquals(Long.valueOf(4_000_000_000L), view.lastSellPrice);
	}

	@Test
	public void shortlistPreservesLargeOfferPrices()
	{
		ShortlistItem item = gson.fromJson(
			"{\"item_id\":554,\"last_buy_price\":3000000000,\"last_sell_price\":4000000000}",
			ShortlistItem.class);

		TradeView view = TradeView.of(item);
		assertEquals(Long.valueOf(3_000_000_000L), view.lastBuyPrice);
		assertEquals(Long.valueOf(4_000_000_000L), view.lastSellPrice);
	}
}
