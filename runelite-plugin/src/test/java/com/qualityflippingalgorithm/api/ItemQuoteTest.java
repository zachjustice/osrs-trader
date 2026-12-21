package com.qualityflippingalgorithm.api;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import java.io.InputStreamReader;
import java.io.Reader;
import java.nio.charset.StandardCharsets;
import org.junit.Test;

/** The Account's Quote reaches the Sidebar and the highlighters as the {@link ItemQuote} they already read. */
public class ItemQuoteTest
{
	@Test
	public void aPlannedQuoteCarriesEveryMemberTheConsumersRead() throws Exception
	{
		ItemQuote quote = ItemQuote.of(fixture("quote-response.json"));

		assertEquals(555, quote.getItemId());
		assertEquals("Water rune", quote.getName());
		assertEquals(Integer.valueOf(4), quote.getBuy());
		assertEquals(Integer.valueOf(7), quote.getSell());
		assertEquals(Integer.valueOf(12_000), quote.getQty());
		assertEquals(2.5, quote.getNetUnit(), 0);
		assertEquals(29500.5, quote.getEProfit(), 0);
		assertEquals(1250.75, quote.getScore(), 0);
		assertEquals(Integer.valueOf(20_000), quote.getFullQty());
		assertEquals(Integer.valueOf(6), quote.getInstaBuy());
		assertEquals(Integer.valueOf(4), quote.getInstaSell());
		assertEquals(Long.valueOf(4), quote.getLastBuyPrice());
		assertEquals(Long.valueOf(7), quote.getLastSellPrice());
		assertEquals(12_000, quote.getRemainingBuyLimit());
		assertNull(quote.getRejected());
		assertTrue(quote.hasQuote());
	}

	@Test
	public void aQuoteWithoutAPlanStaysWithoutOne() throws Exception
	{
		ItemQuote quote = ItemQuote.of(fixture("quote-response-no-plan.json"));

		assertFalse(quote.hasQuote());
		assertNull(quote.getBuy());
		assertNull(quote.getNetUnit());
	}

	@Test
	public void aProposalCappedToZeroKeepsItsPricesAndFullQuantity() throws Exception
	{
		ItemQuote quote = ItemQuote.of(fixture("quote-response-capped-zero.json"));

		assertTrue(quote.hasQuote());
		assertEquals(Integer.valueOf(4), quote.getBuy());
		assertEquals(Integer.valueOf(7), quote.getSell());
		assertEquals(Integer.valueOf(0), quote.getQty());
		assertEquals(0.0, quote.getEProfit(), 0);
		assertEquals(Integer.valueOf(20_000), quote.getFullQty());
	}

	@Test
	public void aFullProposalBuysItsWholeQuantity() throws Exception
	{
		ItemQuote quote = ItemQuote.of(fixture("quote-response-full.json"));

		assertTrue(quote.hasQuote());
		assertEquals(Integer.valueOf(8_000), quote.getQty());
		assertEquals(quote.getFullQty(), quote.getQty());
	}

	@Test
	public void exhaustedQuoteKeepsSellAndRecordedPricesWithoutFreshBuyPrice() throws Exception
	{
		ItemQuote quote = ItemQuote.of(fixture("quote-response-exhausted.json"));
		assertFalse(quote.hasQuote());
		assertNull(quote.getInstaBuy());
		assertEquals(Integer.valueOf(7), quote.getSell());
		assertEquals(Long.valueOf(4), quote.getLastBuyPrice());
		assertEquals(Long.valueOf(7), quote.getLastSellPrice());
	}

	private static PersonalQuote fixture(String name) throws Exception
	{
		try (Reader in = new InputStreamReader(
			ItemQuoteTest.class.getResourceAsStream("/contract/" + name), StandardCharsets.UTF_8))
		{
			return new Gson().fromJson(in, PersonalQuote.class);
		}
	}
}
