package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.GeContext;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.offers.EvidenceDelivery;
import com.qualityflippingalgorithm.ui.SidebarFixture;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import java.io.IOException;
import java.lang.reflect.Method;
import java.util.Collection;
import java.util.List;
import java.util.concurrent.FutureTask;
import java.util.concurrent.TimeUnit;
import javax.swing.SwingUtilities;
import net.runelite.api.GrandExchangeOfferState;
import org.junit.Test;

public class LateReplyTest extends CharacterHarness
{
	@Test
	public void aPollReplyQueuedBehindRefreshCannotRestoreSkip() throws Exception
	{
		connectSidebar();
		FlipApiClient.RecommendationSetCallback previous = pollReplies.remove(0);
		RecommendationSet buy = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		SwingUtilities.invokeAndWait(() -> {
			// Queue the old response after the click but before any work the click schedules.
			SwingUtilities.invokeLater(() -> SidebarFixture.button(panel.getWrappedPanel(), "Refresh").doClick(0));
			previous.onSuccess(buy);
		});
		assertFalse("the earlier poll cannot pin its buy", waterRuneSkipVisible());
		flushEdt();
		pollReplies.remove(0).onSuccess(buy);
		assertTrue("the new poll can pin the same buy", waterRuneSkipVisible());
	}

	@Test
	public void aQuoteThatStartsRenewalCanRecoverBeforeTheNewListArrives() throws Exception
	{
		openUnlistedItem();
		h.storage.held = true;
		quoteReplies.remove(0).onFailure(new TransportException(TransportException.Kind.AUTHENTICATION,
			401, -1, "renew"));
		h.until(Phase.RESUMING);
		feedViews();
		flushEdt();
		assertTrue("no request before renewal", quoteReplies.isEmpty());

		h.storage.held = false;
		h.until(v -> v.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feedViews();
		flushEdt();
		assertEquals("reconnection unblocks the open offer", 1, quoteReplies.size());
		pollReplies.remove(0).onFailure(new IOException("offline"));
		flushEdt();
		assertEquals("a failed list cannot duplicate the Quote", 1, quoteReplies.size());
	}

	@Test
	public void acceptedHistoryQueuedBeforeRenewalRetiresTheOpenQuote() throws Exception
	{
		QuoteCache highlighter = openPricedNatureRune();
		SessionAuthorization issued = h.session.authorization();
		var constructor = EvidenceDelivery.Status.class.getDeclaredConstructor(
			EvidenceDelivery.Outcome.class, SessionAuthorization.class, int.class, int.class, boolean.class);
		constructor.setAccessible(true);
		EvidenceDelivery.Status status = constructor.newInstance(EvidenceDelivery.Outcome.DELIVERED, issued, 0, 0, true);
		Method receive = plugin.getClass().getDeclaredMethod("onEvidenceStatus", EvidenceDelivery.Status.class);
		receive.setAccessible(true);
		FutureTask<Object> accepted = new FutureTask<>(() -> receive.invoke(plugin, status));
		FutureTask<Void> renew = new FutureTask<>(() -> {
			SwingUtilities.invokeLater(accepted);
			h.session.reportUnauthorized(issued);
			h.until(v -> v.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
			assertNotNull("renewal keeps the price until history changes", highlighter.get(561));
			return null;
		});
		SwingUtilities.invokeLater(renew);
		renew.get(10, TimeUnit.SECONDS);
		accepted.get(10, TimeUnit.SECONDS);
		assertNull("the allocation predates accepted history", highlighter.get(561));
		assertEquals(1, quoteReplies.size());
	}

	@Test
	public void aQuoteFromBeforeRenewalCannotLeaveTheSameOpenOfferWaiting() throws Exception
	{
		RecommendationSet populated = openUnlistedItem();
		List<String> waiting = sidebarLabels();
		FlipApiClient.PersonalQuoteCallback previous = quoteReplies.remove(0);

		h.session.reportUnauthorized(h.session.authorization());
		h.until(v -> v.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feedViews();
		pollReplies.remove(0).onSuccess(populated);
		flushEdt();
		assertTrue("one request for the open item at a time", quoteReplies.isEmpty());
		previous.onFailure(new IOException("obsolete request"));
		assertEquals("an expired request cannot mark this session offline", waiting, sidebarLabels());
		assertEquals("the open offer needs a current request", 1, quoteReplies.size());
		quoteReplies.remove(0).onSuccess(natureRuneQuote(12_000));
		assertTrue("the current Quote reaches the open Offer", sidebarLabels().contains("Nature rune"));
	}

	@Test
	public void aQuoteForThePreviousBalanceCannotSwitchTradeToSellOnly() throws Exception
	{
		connectSidebar();
		answerTradeAndStats();
		QuoteCache highlighter = (QuoteCache) get("quoteCache");
		highlighter.get(555);
		FlipApiClient.PersonalQuoteCallback previous = quoteReplies.remove(0);
		assertEquals(1_000_000L, get("currentGoldCount"));
		coinsChanged(75_000);
		coinsChanged(1_000_000); // Same balance, different request generation.
		assertEquals(1_000_000L, get("currentGoldCount"));
		previous.onSuccess(waterRuneSale());
		flushEdt();
		assertFalse("the previous balance cannot publish a sale", sidebarLabels().contains("8 gp"));
		assertTrue("the old response cannot queue a refresh", pollReplies.isEmpty() && quoteReplies.isEmpty());

		highlighter.get(555);
		assertEquals("a current lookup can ask again", 1, quoteReplies.size());
		quoteReplies.remove(0).onSuccess(waterRuneSale());
		flushEdt();
		assertTrue("the same answer applies at the current balance",
			sidebarLabels().containsAll(List.of("250", "8 gp")));
		assertEquals("entering sell-only requests the complete list", 1, pollReplies.size());
	}

	@Test
	public void aQueuedSaleCannotChangeAccessAfterReturningToTheSameBalance() throws Exception
	{
		connectSidebar();
		answerTradeAndStats();
		QuoteCache highlighter = (QuoteCache) get("quoteCache");
		highlighter.get(555);
		FlipApiClient.PersonalQuoteCallback reply = quoteReplies.remove(0);
		PersonalQuote sale = waterRuneSale();
		SwingUtilities.invokeAndWait(() -> {
			reply.onSuccess(sale);
			publishCoins(75_000);
			publishCoins(1_000_000);
		});
		flushEdt();
		assertFalse(sidebarLabels().contains("8 gp"));
		assertTrue(quoteReplies.isEmpty() && pollReplies.isEmpty());
		assertNull(highlighter.get(555));
		assertEquals(1, quoteReplies.size());
	}

	@Test
	public void aPublishedOfferAndAQueuedReplacementCannotReturnWithTheOldBalance() throws Exception
	{
		QuoteCache highlighter = openPricedNatureRune();
		OfferSetup.buy(plugin, 561);
		flushEdt();
		Method price = plugin.getClass().getDeclaredMethod("promptValue", GeContext.class);
		price.setAccessible(true);
		assertEquals(4, price.invoke(plugin, get("geContext")));
		h.clock.now += 59_999;
		assertNotNull("a fresh Quote still serves", highlighter.get(561));
		h.clock.now++;
		assertNull("at one minute only Trade may retain a reference price", highlighter.get(561));
		FlipApiClient.PersonalQuoteCallback pending = quoteReplies.remove(0);
		PersonalQuote replacement = natureRuneQuote(7000);
		SwingUtilities.invokeAndWait(() -> {
			pending.onSuccess(replacement);
			publishCoins(30_000);
			publishCoins(1_000_000);
		});
		flushEdt();
		List<String> after = sidebarLabels();
		assertFalse(after.contains("48,000 gp"));
		assertFalse(after.contains("28,000 gp"));
		assertEquals("the buy prompt must stay empty", 0, price.invoke(plugin, get("geContext")));
		assertFalse(promptInstructionsVisible());
		assertTrue(quoteReplies.isEmpty() && pollReplies.isEmpty());
		assertNull(highlighter.get(561));
		quoteReplies.remove(0).onSuccess(natureRuneQuote(8000));
		flushEdt();
		assertTrue(sidebarLabels().contains("32,000 gp"));
		assertEquals(4, price.invoke(plugin, get("geContext")));
		assertTrue(promptInstructionsVisible());
	}

	@Test
	public void aGoldChangeRetiresAnOpenQuoteWithoutRequestingAnother() throws Exception
	{
		QuoteCache highlighter = openPricedNatureRune();
		List<String> funded = sidebarLabels();
		assertTrue(funded.contains("48,000 gp"));
		coinsChanged(1_000_000);
		assertEquals("a non-coin inventory change keeps the same price", funded, sidebarLabels());

		coinsChanged(30_000);
		assertTrue("coin changes wait for the normal refresh", quoteReplies.isEmpty() && pollReplies.isEmpty());
		highlighter.get(561);
		flushEdt();
		assertEquals(1, quoteReplies.size());
		assertFalse("the old allocation no longer fits", sidebarLabels().contains("48,000 gp"));
		assertFalse("there is no valid prompt price", promptInstructionsVisible());
		quoteReplies.remove(0).onSuccess(natureRuneQuote(7_000));
		flushEdt();
		assertTrue(sidebarLabels().contains("28,000 gp"));
		assertTrue("only the new price restores the hint", promptInstructionsVisible());
	}

	@Test
	public void aChangedOfferRetiresTheOpenQuoteBeforeEitherReply() throws Exception
	{
		QuoteCache highlighter = openPricedNatureRune();
		assertTrue(promptInstructionsVisible());
		offerArrives(2, GrandExchangeOfferState.SOLD, 555);
		assertTrue("the new GE read does not ask for a Quote", quoteReplies.isEmpty());
		call("flushAdviceRefresh");
		flushEdt();
		assertEquals("one poll at the usual tick", 1, pollReplies.size());
		highlighter.get(561);
		flushEdt();
		assertFalse("the old GE snapshot cannot still price the open item", promptInstructionsVisible());
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flushEdt();
		assertEquals("the list and highlighter share the Quote", 1, quoteReplies.size());
		assertFalse("a replacement list for Water cannot price Nature", sidebarLabels().contains("48,000 gp"));
	}

	@Test
	public void aGoldChangeMakesAPinnedQuoteReferenceOnly() throws Exception
	{
		connectSidebar();
		Gson gson = new Gson();
		JsonObject first = gson.fromJson(recommendationsJson(), JsonObject.class);
		JsonObject buy = first.getAsJsonArray("items").get(0).getAsJsonObject();
		buy.addProperty("item_id", 561);
		buy.addProperty("name", "Nature rune");
		pollReplies.remove(0).onSuccess(gson.fromJson(first, RecommendationSet.class));
		askForAdvice();
		pollReplies.remove(0).onSuccess(gson.fromJson(recommendationsJson(), RecommendationSet.class));
		flushEdt();
		quoteReplies.remove(0).onSuccess(natureRuneQuote(10_000));
		flushEdt();
		assertTrue(sidebarLabels().contains("40,000 gp"));
		assertTrue(promptInstructionsVisible());

		coinsChanged(30_000);
		assertTrue("retain the pin for reference", sidebarLabels().contains("40,000 gp"));
		assertFalse("the pin was priced for the old balance", promptInstructionsVisible());
		assertTrue("do not spend another Quote", quoteReplies.isEmpty());
	}

	@Test
	public void anotherItemsRateLimitCannotKeepAVisibleQuoteCurrent() throws Exception
	{
		QuoteCache highlighter = openPricedNatureRune();
		highlighter.get(557);
		quoteReplies.remove(0).onFailure(new TransportException(TransportException.Kind.RATE_LIMITED,
			429, 180, "slow down"));
		flushEdt();
		assertTrue("the Nature rune price is still fresh", promptInstructionsVisible());

		h.clock.now += PersonalQuotes.TTL_MS;
		highlighter.get(561);
		flushEdt();
		assertTrue("the Account limit still applies", quoteReplies.isEmpty());
		assertTrue(sidebarLabels().contains("48,000 gp"));
		assertFalse("checking must wait, but the price is already old", promptInstructionsVisible());
	}

	@Test
	public void highlighterRepricingMarksThePreviousQuoteEvenWhileOnStats() throws Exception
	{
		QuoteCache highlighter = openPricedNatureRune();
		assertTrue(sidebarLabels().contains("48,000 gp"));
		assertTrue(promptInstructionsVisible());

		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0));
		h.clock.now += PersonalQuotes.TTL_MS;
		highlighter.get(561);
		flushEdt();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Trade").doClick(0));
		assertEquals("returning to Trade shares the pending request", 1, quoteReplies.size());
		assertTrue("retain the known cost", sidebarLabels().contains("48,000 gp"));
		assertFalse("the previous price is awaiting verification", promptInstructionsVisible());

		quoteReplies.remove(0).onSuccess(natureRuneQuote(7_000));
		flushEdt();
		assertTrue(sidebarLabels().contains("28,000 gp"));
		assertTrue("the new Quote restores the hint", promptInstructionsVisible());
		h.clock.now += PersonalQuotes.TTL_MS;
		highlighter.get(561);
		highlighter.get(561);
		flushEdt();
		assertFalse("visible Trade updates without a page switch", promptInstructionsVisible());
		assertEquals("one refresh for repeated game ticks", 1, quoteReplies.size());
	}

	@Test
	public void aRefusedFlipsRefreshMarksTheLastGoodFiguresUntilRecovery() throws Exception
	{
		connectSidebar();
		FlipStats stats = new Gson().fromJson(flipsJson(), FlipStats.class);
		flipReplies.remove(0).onSuccess(stats);
		SwingUtilities.invokeAndWait(() -> {
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
		});
		List<String> fresh = sidebarLabels();
		assertTrue(fresh.contains("+150 gp"));

		call("fetchFlipStats");
		flipReplies.remove(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		flushEdt();
		List<String> offline = sidebarLabels();
		assertTrue("the last good figures stay visible", offline.containsAll(fresh));
		assertNotEquals("the failed refresh adds a warning", fresh, offline);

		call("fetchFlipStats");
		FlipStats empty = new Gson().fromJson("{}", FlipStats.class);
		FutureTask<List<String>> duringRecovery = new FutureTask<>(() -> SidebarFixture.labels(panel.getWrappedPanel()));
		SwingUtilities.invokeAndWait(() -> {
			flipReplies.remove(0).onSuccess(empty);
			// Inspect the first UI turn after both callbacks, before a deferred redraw.
			SwingUtilities.invokeLater(duringRecovery);
		});
		List<String> transition = duringRecovery.get(10, TimeUnit.SECONDS);
		List<String> recovered = sidebarLabels();
		assertTrue("a successful empty log replaces the figures", recovered.contains("0"));
		assertFalse("the new log retires the warning", recovered.stream()
			.anyMatch(label -> offline.contains(label) && !fresh.contains(label)));
		assertTrue("old figures cannot lose their warning before the new ledger is visible",
			transition.equals(offline) || transition.equals(recovered));
	}

	@Test
	public void aQueuedStatsRedrawCannotShowTheRetiredCharactersLedger() throws Exception
	{
		initializeSidebar(configFrom(temp.newFile("settings.properties")));
		CharacterDetection original = connectWithDetection();
		flipReplies.remove(0).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();
		SwingUtilities.invokeAndWait(() -> {
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
		});
		flushEdt();
		holdClientChecks = true;
		callOnEdt("refreshCharacter");
		FutureTask<Void> afterRedraw = new FutureTask<>(() -> {
			assertTrue("replacement brings Trade back", panel.isTradeVisible());
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			assertFalse("the old ledger must never reappear",
				SidebarFixture.showsValue(panel.getWrappedPanel(), "+150 gp"));
			return null;
		});
		SwingUtilities.invokeAndWait(() -> {
			assertTrue(SidebarFixture.showsValue(panel.getWrappedPanel(), "+150 gp"));
			// The replacement is ahead of the redraw in the EDT queue. Inspect
			// that redraw before any follow-up from the new Character can run.
			detectionReplies.get(1).onSuccess(replacementOf(original));
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
			SwingUtilities.invokeLater(afterRedraw);
		});
		afterRedraw.get(10, TimeUnit.SECONDS);
	}

	@Test
	public void repliesAskedForThePreviousCharacterAreDroppedWhenTheyLand() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		askForAdvice();
		assertEquals(1, pollReplies.size());
		call("fetchFlipStats");
		flushEdt();
		assertEquals(1, flipReplies.size());
		flipReplies.get(0).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();
		assertEquals(150, portfolioProfit());
		call("fetchFlipStats");
		flushEdt();
		assertEquals("a second read is waiting on its answer", 2, flipReplies.size());

		switchCharacter(CHARACTER_B, CHARACTER_B_HASH);
		assertEquals("Stats are cleared", 0, portfolioProfit());
		pollReplies.get(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flipReplies.get(1).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();

		assertEquals("the late Recommendation shows nowhere", NO_ITEM, pinnedItemId());
		assertTrue(((Collection<?>) get("currentItems")).isEmpty());
		assertEquals("the late Flips never become the ledger", 0, portfolioProfit());
	}

	@Test
	public void aLateResponseCannotRestoreAdviceAfterGameLogout() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		askForAdvice();
		call("fetchFlipStats");
		flushEdt();
		FlipApiClient.RecommendationSetCallback oldAdvice = pollReplies.get(pollReplies.size() - 1);
		FlipApiClient.FlipStatsCallback oldStats = flipReplies.get(flipReplies.size() - 1);

		gameLogout();
		oldAdvice.onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		oldStats.onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();

		assertEquals(NO_ITEM, pinnedItemId());
		assertEquals(0, portfolioProfit());
		assertEquals(Phase.CONNECTED, h.session.view().phase());
	}
}
