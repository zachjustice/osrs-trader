package com.qualityflippingalgorithm.auth;

import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.qualityflippingalgorithm.GeContext;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.ui.SidebarFixture;
import java.io.IOException;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.time.Duration;
import java.util.List;
import javax.swing.SwingUtilities;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class QuoteRequestTest extends CharacterHarness
{
	private void redrawAndSwitchTabs() throws Exception
	{
		callOnEdt("renderCurrentCandidate");
		OfferSetup.inspect(panel, root -> {
			SidebarFixture.button(root, "Stats").doClick(0);
			SidebarFixture.button(root, "Trade").doClick(0);
		});
		callOnEdt("renderCurrentCandidate");
	}

	@Test
	public void skippingWaterKeepsTheOpenFireRunePriceUntilRefresh() throws Exception
	{
		set("priceClock", java.time.Clock.fixed(java.time.Instant.ofEpochMilli(1787273010123L), java.time.ZoneOffset.UTC));
		connectSidebar();
		Gson gson = new Gson();
		JsonObject list = gson.fromJson(recommendationsJson(), JsonObject.class);
		JsonObject fire = list.getAsJsonArray("items").get(0).getAsJsonObject().deepCopy();
		fire.addProperty("name", "Fire rune");
		fire.addProperty("item_id", 554);
		fire.addProperty("buy", 5);
		list.getAsJsonArray("items").add(fire);
		pollReplies.remove(0).onSuccess(gson.fromJson(list, RecommendationSet.class));
		flushEdt();
		OfferSetup.buy(plugin, 554);
		assertTrue(waterRuneSkipVisible());

		pressSkipHotkey();
		assertEquals(1, count("decision"));
		Method price = plugin.getClass().getDeclaredMethod("promptValue", GeContext.class);
		price.setAccessible(true);
		assertEquals(5, price.invoke(plugin, get("geContext")));
		redrawAndSwitchTabs();
		assertTrue(promptInstructionsVisible());

		pollReplies.remove(0); // Hold the Skip reply while Refresh releases the remaining prices.
		refreshSidebar();
		assertEquals(0, price.invoke(plugin, get("geContext")));
		assertFalse(promptInstructionsVisible());
	}

	@Test
	public void aReleasedAllocationCannotFillTheOpenBuyWhileRefreshIsPendingOrFailed() throws Exception
	{
		set("priceClock", java.time.Clock.fixed(java.time.Instant.ofEpochMilli(1787273010123L), java.time.ZoneOffset.UTC));
		connectSidebar();
		answerTradeAndStats();
		OfferSetup.buy(plugin, 555);
		Method price = plugin.getClass().getDeclaredMethod("promptValue", GeContext.class);
		price.setAccessible(true);
		assertEquals(4, price.invoke(plugin, get("geContext")));

		refreshSidebar();
		assertEquals(0, price.invoke(plugin, get("geContext")));
		assertFalse(waterRuneSkipVisible());
		assertTrue(sidebarLabels().contains("48,000 gp"));
		assertFalse(promptInstructionsVisible());
		OfferSetup.view(plugin, -1);
		assertTrue(sidebarLabels().contains("48,000 gp"));
		OfferSetup.buy(plugin, 555);
		pollReplies.remove(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		flushEdt();
		assertEquals(0, price.invoke(plugin, get("geContext")));
		assertTrue(quoteReplies.isEmpty());

		refreshSidebar();
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flushEdt();
		assertEquals(4, price.invoke(plugin, get("geContext")));
		assertTrue(waterRuneSkipVisible());
	}

	@Test
	public void onlyAnUnlistedOfferRequestsAPriceAndTheHighlighterSharesIt() throws Exception
	{
		set("priceClock", java.time.Clock.fixed(java.time.Instant.ofEpochMilli(1787273010123L), java.time.ZoneOffset.UTC));
		connectSidebar();
		answerTradeAndStats();
		OfferSetup.buy(plugin, 555);
		flushEdt();
		assertTrue(sidebarLabels().contains("48,000 gp"));
		assertEquals(0, count("quote"));
		OfferSetup.buy(plugin, 561);
		assertEquals(1, count("quote"));
		((QuoteCache) get("quoteCache")).get(561);
		redrawAndSwitchTabs();
		assertEquals(1, count("quote"));
		assertTrue(pollReplies.isEmpty());
		quoteReplies.remove(0).onSuccess(natureRuneQuote(7000));
		flushEdt();
		assertTrue(sidebarLabels().contains("28,000 gp"));
	}

	@Test
	public void expiredOrMissingPricesCannotSpendRequestsOnRedraw() throws Exception
	{
		openPricedNatureRune();
		OfferSetup.buy(plugin, 561);
		flushEdt();
		h.clock.now += PersonalQuotes.TTL_MS;
		OfferSetup.inspect(panel, root -> SidebarFixture.button(root, "More details").doClick(0));
		redrawAndSwitchTabs();
		assertFalse(promptInstructionsVisible());
		assertTrue(quoteReplies.isEmpty() && pollReplies.isEmpty());

		coinsChanged(31_000);
		redrawAndSwitchTabs();
		assertFalse(sidebarLabels().contains("48,000 gp"));
		assertTrue(quoteReplies.isEmpty() && pollReplies.isEmpty());
	}

	private AuthorizationHarness.ManualScheduler installTimer() throws Exception
	{
		AuthorizationHarness.ManualScheduler timer = new AuthorizationHarness.ManualScheduler();
		Field scheduler = PersonalQuotes.class.getDeclaredField("scheduler");
		scheduler.setAccessible(true);
		scheduler.set(get("personalQuotes"), timer);
		return timer;
	}

	private AuthorizationHarness.ManualScheduler connectSellOnly() throws Exception
	{
		set("priceClock", java.time.Clock.fixed(java.time.Instant.ofEpochMilli(1787273010123L), java.time.ZoneOffset.UTC));
		useQuoteClock();
		AuthorizationHarness.ManualScheduler timer = installTimer();
		connectSidebar();
		pollReplies.remove(0).onSuccess(exhaustedList());
		flushEdt();
		return timer;
	}

	@Test
	public void sellOnlyOfferRecoversFromAnOutage() throws Exception
	{
		checkSaleRecovery(new IOException("offline"), 15);
	}

	@Test
	public void sellOnlyOfferWaitsForTheAccountDeadline() throws Exception
	{
		checkSaleRecovery(new TransportException(TransportException.Kind.RATE_LIMITED, 429, 27, "wait"), 27);
	}

	private void checkSaleRecovery(IOException failure, int seconds) throws Exception
	{
		AuthorizationHarness.ManualScheduler timer = connectSellOnly();
		OfferSetup.sell(plugin, 555, GeContext.Prompt.PRICE);
		Method price = plugin.getClass().getDeclaredMethod("promptValue", GeContext.class);
		price.setAccessible(true);
		assertEquals(7, price.invoke(plugin, get("geContext")));
		quoteReplies.remove(0).onFailure(failure);
		flushEdt();
		assertEquals("withhold an unverified price", 0, price.invoke(plugin, get("geContext")));
		assertTrue(quoteReplies.isEmpty());
		assertEquals(List.of(Duration.ofSeconds(seconds)), timer.delays);

		h.clock.now += seconds * 1000L;
		timer.fireLast();
		flushEdt();
		assertEquals(1, quoteReplies.size());
		quoteReplies.remove(0).onSuccess(waterRuneSale());
		flushEdt();
		assertEquals("Fill uses the new Quote", 8, price.invoke(plugin, get("geContext")));
		assertTrue(sidebarLabels().contains("8 gp"));
		assertTrue(pollReplies.isEmpty() && quoteReplies.isEmpty());
	}

	@Test
	public void anExpiredSaleOpenedDuringAnotherItemsLimitRetriesAtTheDeadline() throws Exception
	{
		AuthorizationHarness.ManualScheduler timer = connectSellOnly();
		OfferSetup.sell(plugin, 555, GeContext.Prompt.PRICE);
		quoteReplies.remove(0).onSuccess(waterRuneSale());
		flushEdt();
		OfferSetup.view(plugin, -1);
		h.clock.now += PersonalQuotes.TTL_MS;

		((QuoteCache) get("quoteCache")).get(561);
		quoteReplies.remove(0).onFailure(new TransportException(TransportException.Kind.RATE_LIMITED, 429, 27, "wait"));
		flushEdt();
		OfferSetup.sell(plugin, 555, GeContext.Prompt.PRICE);
		assertTrue(quoteReplies.isEmpty());
		h.clock.now += 27_000;
		timer.fireLast();
		flushEdt();
		assertEquals(1, quoteReplies.size());
	}

	@Test
	public void aNewSellListSupersedesTheFailedPriceCheck() throws Exception
	{
		AuthorizationHarness.ManualScheduler timer = connectSellOnly();
		OfferSetup.sell(plugin, 555, GeContext.Prompt.PRICE);
		quoteReplies.remove(0).onFailure(new TransportException(TransportException.Kind.RATE_LIMITED, 429, 27, "wait"));
		flushEdt();
		askForAdvice();
		pollReplies.remove(0).onSuccess(exhaustedList());
		flushEdt();
		h.clock.now += 27_000;
		timer.fireLast();
		flushEdt();
		assertTrue(quoteReplies.isEmpty());
	}

	@Test
	public void aSaleRetryCannotFollowTheItemIntoABuyOffer() throws Exception
	{
		AuthorizationHarness.ManualScheduler timer = connectSellOnly();
		OfferSetup.sell(plugin, 555, GeContext.Prompt.PRICE);
		quoteReplies.remove(0).onFailure(new IOException("offline"));
		flushEdt();
		OfferSetup.buy(plugin, 555);
		h.clock.now += 15_000;
		timer.fireLast();
		flushEdt();
		assertTrue(quoteReplies.isEmpty());
	}

	@Test
	public void aQueuedRetryCannotSpendARequestAfterTheBalanceChanges() throws Exception
	{
		AuthorizationHarness.ManualScheduler timer = installTimer();
		QuoteCache highlighter = openPricedNatureRune();
		h.clock.now += PersonalQuotes.TTL_MS;
		highlighter.get(561);
		quoteReplies.remove(0).onFailure(new IOException("offline"));
		flushEdt();
		h.clock.now += 15_000;
		SwingUtilities.invokeAndWait(() -> {
			timer.fireLast();
			publishCoins(30_000);
		});
		flushEdt();
		assertTrue(quoteReplies.isEmpty() && pollReplies.isEmpty());
		highlighter.get(561);
		assertEquals(1, quoteReplies.size());
	}

	@Test
	public void anOpenOfferRetriesAfterFailureAndAnAccountLimit() throws Exception
	{
		AuthorizationHarness.ManualScheduler timer = installTimer();
		QuoteCache highlighter = openPricedNatureRune();
		h.clock.now += PersonalQuotes.TTL_MS;
		highlighter.get(561);
		quoteReplies.remove(0).onFailure(new IOException("offline"));
		flushEdt();
		assertTrue(quoteReplies.isEmpty());
		assertFalse(promptInstructionsVisible());
		assertEquals(Duration.ofSeconds(15), timer.delays.get(0));
		h.clock.now += 15_000;
		timer.fireLast();
		flushEdt();
		assertEquals(1, quoteReplies.size());
		quoteReplies.remove(0).onFailure(new TransportException(TransportException.Kind.RATE_LIMITED,
			429, 27, "wait"));
		flushEdt();
		assertTrue(quoteReplies.isEmpty());
		assertEquals(Duration.ofSeconds(27), timer.delays.get(1));
		h.clock.now += 27_000;
		timer.fireLast();
		flushEdt();
		assertEquals(1, quoteReplies.size());
		quoteReplies.remove(0).onSuccess(natureRuneQuote(7000));
		flushEdt();
		assertTrue(sidebarLabels().contains("28,000 gp"));
		assertTrue(promptInstructionsVisible());
	}
}
