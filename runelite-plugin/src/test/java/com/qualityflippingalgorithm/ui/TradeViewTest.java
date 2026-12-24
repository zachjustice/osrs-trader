package com.qualityflippingalgorithm.ui;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;

import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.google.gson.Gson;
import org.junit.Test;

public class TradeViewTest
{
	private final Gson gson = new Gson();

	@Test
	public void quoteCostUsesTheFundedQuantityAndKeepsZeroDistinctFromMissing()
	{
		ItemQuote large = gson.fromJson("{\"buy\":1125001,\"qty\":4800,\"full_qty\":6000}", ItemQuote.class);
		assertEquals(Long.valueOf(5_400_004_800L), TradeView.of(large, null).totalCost());

		ItemQuote empty = gson.fromJson("{\"buy\":1125001,\"qty\":0,\"full_qty\":6000}", ItemQuote.class);
		assertEquals(Long.valueOf(0), TradeView.of(empty, null).totalCost());
		assertNull(TradeView.of(gson.fromJson("{\"buy\":1125001}", ItemQuote.class), null).totalCost());
		assertNull(TradeView.of(gson.fromJson("{\"qty\":4800}", ItemQuote.class), null).totalCost());
	}

	@Test
	public void roiNeedsAPositiveBuyPriceAndAnEstimateForOneUnit()
	{
		ItemQuote loss = gson.fromJson("{\"buy\":80,\"qty\":300,\"net_unit\":-2.5}", ItemQuote.class);
		assertEquals(-0.03125, TradeView.of(loss, null).roi(), 0.0);
		assertNull(TradeView.of(gson.fromJson("{\"buy\":0,\"net_unit\":2.5}", ItemQuote.class), null).roi());
		assertNull(TradeView.of(gson.fromJson("{\"net_unit\":2.5}", ItemQuote.class), null).roi());
		assertNull(TradeView.of(gson.fromJson("{\"buy\":80}", ItemQuote.class), null).roi());
	}

	@Test
	public void quotePreservesLargeOfferPrices()
	{
		ItemQuote quote = gson.fromJson(
			"{\"item_id\":554,\"last_buy_price\":3000000000,\"last_sell_price\":4000000000}",
			ItemQuote.class);

		TradeView view = TradeView.of(quote, null);
		assertEquals(Long.valueOf(3_000_000_000L), view.lastBuyPrice);
		assertEquals(Long.valueOf(4_000_000_000L), view.lastSellPrice);
	}

	@Test
	public void shortlistPreservesLargeOfferPrices()
	{
		ShortlistItem item = gson.fromJson(
			"{\"item_id\":554,\"last_buy_price\":3000000000,\"last_sell_price\":4000000000}",
			ShortlistItem.class);

		TradeView view = TradeView.of(item, null);
		assertEquals(Long.valueOf(3_000_000_000L), view.lastBuyPrice);
		assertEquals(Long.valueOf(4_000_000_000L), view.lastSellPrice);
	}

	// Bought and not yet fully sold, or partly sold: break-even is worked out
	// from the held buy. That is the client's price, so a new buy the server
	// has not heard of yet still sets it.
	@Test
	public void breakEvenBasisIsTheHeldBuyPrice()
	{
		assertEquals(Long.valueOf(120L), TradeView.of(shortlisted(100L), 120L).breakEvenBasis);
		assertEquals(Long.valueOf(120L), TradeView.of(quoted(100L), 120L).breakEvenBasis);
	}

	// Fully sold, or never bought: there is no cost basis to break even on, so
	// break-even is worked out from the buy price on the card, the one the
	// operator is about to place. "Last buy" still shows the server's price.
	@Test
	public void breakEvenBasisIsTheCardsBuyPriceWhenNothingIsHeld()
	{
		TradeView fromShortlist = TradeView.of(planned(95L, 100L), null);
		assertEquals(Long.valueOf(95L), fromShortlist.breakEvenBasis);
		assertEquals(Long.valueOf(100L), fromShortlist.lastBuyPrice);

		TradeView fromQuote = TradeView.of(plannedQuote(95L, 100L), null);
		assertEquals(Long.valueOf(95L), fromQuote.breakEvenBasis);
		assertEquals(Long.valueOf(100L), fromQuote.lastBuyPrice);
	}

	// Held beats the card's price: a sell is broken even against what was paid.
	@Test
	public void breakEvenBasisPrefersTheHeldBuyOverTheCardsBuyPrice()
	{
		assertEquals(Long.valueOf(120L), TradeView.of(planned(95L, 100L), 120L).breakEvenBasis);
	}

	// No held buy and no plan (only an on-demand quote can lack one): nothing
	// to break even on.
	@Test
	public void breakEvenBasisIsAbsentWithoutAHeldBuyOrAPlan()
	{
		assertNull(TradeView.of(quoted(100L), null).breakEvenBasis);
	}

	private ShortlistItem shortlisted(Long lastBuy)
	{
		return gson.fromJson("{\"item_id\":554,\"last_buy_price\":" + lastBuy + "}", ShortlistItem.class);
	}

	private ItemQuote quoted(Long lastBuy)
	{
		return gson.fromJson("{\"item_id\":554,\"last_buy_price\":" + lastBuy + "}", ItemQuote.class);
	}

	private ShortlistItem planned(long buy, long lastBuy)
	{
		return gson.fromJson("{\"item_id\":554,\"buy\":" + buy + ",\"last_buy_price\":" + lastBuy + "}",
			ShortlistItem.class);
	}

	private ItemQuote plannedQuote(long buy, long lastBuy)
	{
		return gson.fromJson("{\"item_id\":554,\"buy\":" + buy + ",\"last_buy_price\":" + lastBuy + "}",
			ItemQuote.class);
	}
}
