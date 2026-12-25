package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.GameSession;
import com.qualityflippingalgorithm.GeContext;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.PersonalRecommendations;
import com.qualityflippingalgorithm.ui.SidebarFixture;
import com.qualityflippingalgorithm.ui.StatsWindow;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import com.google.gson.Gson;
import com.google.gson.JsonArray;
import com.google.gson.JsonObject;
import java.io.File;
import java.lang.reflect.Constructor;
import java.io.IOException;
import java.lang.reflect.Method;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collection;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import javax.swing.JComboBox;
import javax.swing.SwingUtilities;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.client.config.ConfigManager;
import org.junit.After;
import org.junit.Test;

public class CharacterChangeTest extends CharacterHarness
{
	@Test
	public void pageChartsRespectAnExistingOptOutUntilExplicitlyEnabled() throws Exception
	{
		ConfigManager manager = configFrom(new File(temp.getRoot(), "chart.properties"));
		manager.setConfiguration(QfaConfig.GROUP, "priceHistoryMode", "OFF");
		QfaConfig config = manager.getConfig(QfaConfig.class);
		manager.setDefaultConfiguration(config, false);
		assertFalse(config.enablePageCharts());
		manager.setConfiguration(QfaConfig.GROUP, "enablePageCharts", true);
		assertTrue(config.enablePageCharts());
	}

	@Test
	public void sidebarStartsAtEightHoursAndRestoresTheLocalChoice() throws Exception
	{
		File settings = temp.getRoot().toPath().resolve("settings.properties").toFile();
		ConfigManager fresh = configFrom(settings);
		initializeSidebar(fresh);
		assertEquals(TradeHorizonTier.M480, picker().getSelectedItem());
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		assertEquals(Integer.valueOf(480), requestedHorizon);

		JComboBox<?> picker = picker();
		SwingUtilities.invokeAndWait(() -> picker.setSelectedItem(TradeHorizonTier.M240));
		assertEquals(Integer.valueOf(240), requestedHorizon);
		flushConfigFile(fresh);

		plugin = new QfaPlugin();
		set("offerTracker", tracker);
		initializeSidebar(configFrom(settings));
		assertEquals(TradeHorizonTier.M240, picker().getSelectedItem());
	}

	@Test
	public void restoredConnectionWaitsForItsCharacterCheckBeforeSending() throws Exception
	{
		holdClientChecks = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		assertFalse(tracker.characterVerified());
		assertTrue(clientChecks.size() > 0);
		call("fetchFlipStats");
		askForAdvice();
		assertEquals(List.of(), asked);
		holdClientChecks = false;
		runClientChecks();
		flushEdt();
		assertTrue(tracker.characterVerified());
		assertTrue(count("recommendations") > 0);
	}

	@Test
	public void repeatedConnectedViewKeepsTheQueuedCharacterCheck() throws Exception
	{
		holdClientChecks = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		assertFalse(tracker.characterVerified());
		long queuedGeneration = gameSession().check();
		Method onSessionView = QfaPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
		onSessionView.setAccessible(true);
		SessionView repeated = h.views.get(h.views.size() - 1);
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				onSessionView.invoke(plugin, repeated);
			}
			catch (ReflectiveOperationException e)
			{
				throw new AssertionError(e);
			}
		});
		assertEquals("the pending check still belongs to this identity", queuedGeneration,
			gameSession().check());
		holdClientChecks = false;
		runClientChecks();
		flushEdt();
		assertTrue(tracker.characterVerified());
	}

	@Test
	public void noDetectionOrAnUnreadablePartitionKeepsThePersonalGateClosed() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		gameLogout();
		api.clearDetectedCharacter();
		logIn(CHARACTER_A_HASH);
		asked.clear();
		call("fetchFlipStats");
		askForAdvice();
		assertFalse("nothing records before detection names the Character", tracker.characterVerified());
		assertEquals(List.of(), asked);

		Path marker;
		try (Stream<Path> files = Files.walk(root))
		{
			marker = files.filter(path -> path.getFileName().toString().equals("character-binding.json"))
				.findFirst().orElseThrow(AssertionError::new);
		}
		Files.writeString(marker, "broken metadata");
		gameLogout();
		api.setDetectedCharacter(SessionHarness.CHARACTER);
		logIn(CHARACTER_A_HASH);
		asked.clear();
		call("fetchFlipStats");
		askForAdvice();
		assertFalse(tracker.characterVerified());
		assertEquals(List.of(), asked);
	}

	@Test
	public void olderClientCheckCannotOpenNewAccountsGate() throws Exception
	{
		holdClientChecks = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		List<Runnable> old = new ArrayList<>(clientChecks);
		clientChecks.clear();
		switchAccount(2, "Op Beta", DEVICE_B);
		assertTrue(clientChecks.size() > 0);
		for (Runnable task : old) task.run();
		flushEdt();
		assertFalse(tracker.characterVerified());
		asked.clear();
		call("fetchFlipStats");
		assertEquals(List.of(), asked);
		holdClientChecks = false;
		runClientChecks();
		flushEdt();
		assertTrue(tracker.characterVerified());
	}

	@Test
	public void anUnansweredFirstCheckCanBeRetriedFromTheConnectionCard() throws Exception
	{
		initializeSidebar(configFrom(temp.newFile("settings.properties")));
		beginDetection();
		detectionReplies.get(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		flushEdt();
		SwingUtilities.invokeAndWait(() -> {
			assertFalse(panel.isTradeVisible());
			SidebarFixture.button(panel.getWrappedPanel(), "Check character").doClick(0);
		});
		assertTrue("no personal request before confirmation", pollReplies.isEmpty());
		assertEquals(2, detectionReplies.size());
		detectionReplies.get(1).onSuccess(linkedCharacter());
		flushEdt();
		flushEdt();
		SwingUtilities.invokeAndWait(() -> assertTrue(panel.isTradeVisible()));
		assertEquals(1, pollReplies.size());
	}

	@Test
	public void checkCharacterCannotBypassTheFirstRateLimit() throws Exception
	{
		initializeSidebar(configFrom(temp.newFile("settings.properties")));
		beginDetection();
		detectionReplies.get(0).onFailure(new TransportException(TransportException.Kind.RATE_LIMITED,
			429, 300, "slow down"));
		flushEdt();
		SwingUtilities.invokeAndWait(() ->
			SidebarFixture.button(panel.getWrappedPanel(), "Check character").doClick(0));
		assertEquals("the scheduled check owns the next attempt", 1, detectionReplies.size());
	}

	@Test
	public void aFailedCharacterRecheckKeepsCurrentFiguresUntilItsOwnRecovery() throws Exception
	{
		connectSidebar();
		RecommendationSet buy = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		pollReplies.remove(0).onSuccess(buy);
		List<String> fresh = sidebarLabels();
		assertTrue(fresh.contains("48,000 gp"));

		callOnEdt("refreshCharacter");
		detectionReplies.get(1).onFailure(new IOException("offline"));
		List<String> failed = sidebarLabels();
		assertTrue("keep all same-Character figures", failed.containsAll(fresh));
		assertNotEquals("the warning must be visible", fresh, failed);
		askForAdvice();
		pollReplies.remove(0).onSuccess(buy);
		assertEquals("prices cannot clear a Character check failure", failed, sidebarLabels());

		SwingUtilities.invokeAndWait(() -> {
			SidebarFixture.button(panel.getWrappedPanel(), "Zezima").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "Check character").doClick(0);
		});
		detectionReplies.get(2).onSuccess(linkedCharacter());
		flushEdt();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Trade").doClick(0));
		assertEquals("successful recheck clears only its warning", fresh, sidebarLabels());
	}

	@Test
	public void aDelayedDetectionCannotEraseNewerSellGuidance() throws Exception
	{
		sellGuidanceOvertakesDetection();

		detectionReplies.get(1).onSuccess(linkedCharacter());
		flushEdt();
		flushEdt();
		pollReplies.remove(0).onFailure(new IOException("offline"));
		assertTrue("the most recent sale remains visible", sidebarLabels().contains("7 gp"));
		pressSkipHotkey();
		assertEquals("the old buy cannot be skipped", 0, count("decision"));
	}

	@Test
	public void openingTheSellPricePromptReplacesAnExpiredQuoteForTheSameItem() throws Exception
	{
		openPricedNatureRune();
		OfferSetup.sell(plugin, 561, GeContext.Prompt.NONE);
		flushEdt();
		assertTrue("reuse the current Quote", quoteReplies.isEmpty());

		h.clock.now += PersonalQuotes.TTL_MS;
		callOnEdt("renderCurrentCandidate");
		assertTrue("a redraw cannot request a Quote", quoteReplies.isEmpty());
		OfferSetup.sell(plugin, 561, GeContext.Prompt.PRICE);
		flushEdt();
		assertEquals(1, quoteReplies.size());
		Method price = plugin.getClass().getDeclaredMethod("promptValue", GeContext.class);
		price.setAccessible(true);
		assertEquals("hold Fill until repriced", 0, price.invoke(plugin, get("geContext")));

		quoteReplies.remove(0).onSuccess(natureRuneQuote(7000));
		flushEdt();
		assertEquals("Fill uses the sell price", 7, price.invoke(plugin, get("geContext")));
	}

	@Test
	public void aCharacterRecheckCannotSupersedeAPendingSalePrice() throws Exception
	{
		connectSidebar();
		pollReplies.remove(0).onSuccess(exhaustedList());
		assertTrue(sidebarLabels().contains("12,000"));
		((QuoteCache) get("quoteCache")).get(555);
		callOnEdt("refreshCharacter");
		detectionReplies.get(1).onSuccess(exhaustedDetection());
		flushEdt();
		flushEdt();

		quoteReplies.remove(0).onSuccess(waterRuneSale());
		assertTrue("a recheck supplies no prices", sidebarLabels().containsAll(List.of("250", "8 gp")));
		pollReplies.remove(0).onFailure(new IOException("offline"));
		List<String> offline = sidebarLabels();
		assertTrue("keep the latest price and the other sale", offline.containsAll(List.of("8 gp", "Nature rune")));
		assertFalse("the old quantity cannot return", offline.contains("12,000"));
	}

	@Test
	public void aDelayedExhaustionCannotRetireANewerBuy() throws Exception
	{
		connectSidebar();
		pollReplies.remove(0).onSuccess(exhaustedList());
		flushEdt();
		callOnEdt("refreshCharacter");
		askForAdvice();
		Gson gson = new Gson();
		JsonObject paid = gson.fromJson(recommendationsJson(), JsonObject.class);
		paid.addProperty("character_id", linkedCharacter().character().characterId());
		JsonObject decision = new JsonObject();
		decision.addProperty("state", "paid");
		paid.add("access_decision", decision);
		pollReplies.remove(0).onSuccess(gson.fromJson(paid, RecommendationSet.class));
		assertTrue(sidebarLabels().contains("48,000 gp"));
		detectionReplies.get(1).onSuccess(exhaustedDetection());
		flushEdt();
		assertTrue("paid access remains current", sidebarLabels().contains("48,000 gp"));
		pressSkipHotkey();
		assertEquals("the current buy can still be skipped", 1, count("decision"));
	}

	@Test
	public void aLateReplacementStillRetiresThePreviousCharactersNewerPrices() throws Exception
	{
		sellGuidanceOvertakesDetection();
		detectionReplies.get(1).onSuccess(replacementOf(linkedCharacter()));
		flushEdt();
		flushEdt();
		assertEquals(CHARACTER_B.characterId(), api.detectedCharacter().characterId());
		assertFalse("a different Character cannot keep the old sales", sidebarLabels().contains("7 gp"));
	}

	@Test
	public void aClientReadOfThePreviousHorizonCannotStartAPriceAfterTheReset() throws Exception
	{
		connectSidebar();
		QuoteCache cache = (QuoteCache) get("quoteCache");
		JComboBox<?> horizon = picker();
		SwingUtilities.invokeAndWait(() -> horizon.setSelectedItem(TradeHorizonTier.M60));
		// The client captured the 30 minute setting immediately before the EDT changed it.
		asked.clear();
		cache.get(555);
		assertEquals("the old tier must not consume a Quote", 0, count("quote"));
		clientHorizon = TradeHorizonTier.M60;
		cache.get(555);
		assertEquals("the new tier can ask", 1, count("quote"));
	}

	@Test
	public void losingMemberSlotsCannotRestoreAnActionableBuyWhileWaiting() throws Exception
	{
		membersWorld = false;
		connectSidebar();
		for (int slot = 0; slot < 3; slot++)
		{
			offerArrives(slot, GrandExchangeOfferState.BUYING, 561 + slot);
		}
		call("refreshClientGeState");
		askForAdvice();
		Gson gson = new Gson();
		JsonObject answer = gson.fromJson(recommendationsJson(), JsonObject.class);
		answer.addProperty("remaining_slots", 4);
		answer.addProperty("open_offers", 3);
		pollReplies.remove(pollReplies.size() - 1).onSuccess(gson.fromJson(answer, RecommendationSet.class));
		assertTrue(sidebarLabels().contains("Water rune"));
		assertEquals("members keep all eight Slots on free worlds", 5, requestedSlots);

		changeToFreeMembership();
		assertEquals("all three usable Slots are occupied", 0, requestedSlots);
		assertFalse("the previous buy is no longer actionable", sidebarLabels().contains("Water rune"));
		pollReplies.get(pollReplies.size() - 1).onFailure(new IOException("offline"));
		assertFalse("a failed poll cannot reinstate that buy", sidebarLabels().contains("Water rune"));
		checkFullControls();
	}

	@Test
	public void aCompleteReadAfterAnUnknownSlotCanAlreadyBeFull() throws Exception
	{
		connectSidebar();
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		assertTrue(sidebarLabels().contains("48,000 gp"));

		for (int i = 0; i < 7; i++)
		{
			slots[i] = geOffer(GrandExchangeOfferState.SELLING, 561 + i);
		}
		slots[7] = null;
		call("refreshClientGeState");
		assertTrue("an incomplete read cannot establish capacity", sidebarLabels().contains("48,000 gp"));
		slots[7] = geOffer(GrandExchangeOfferState.SELLING, 568);
		call("refreshClientGeState");
		assertFalse("do not wait for the next poll", sidebarLabels().contains("48,000 gp"));
		checkFullControls();
	}

	@Test
	public void fillingTheLastSlotHidesTheOldBuyUntilSpaceReturns() throws Exception
	{
		connectSidebar();
		RecommendationSet buy = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		pollReplies.remove(0).onSuccess(buy);
		flushEdt();
		for (int slot = 0; slot < 7; slot++)
		{
			offerArrives(slot, GrandExchangeOfferState.BUYING, 561 + slot);
		}
		assertTrue("one Slot is still free", sidebarLabels().contains("48,000 gp"));
		assertTrue(promptInstructionsVisible());

		offerArrives(7, GrandExchangeOfferState.SELLING, 568);
		call("flushAdviceRefresh");
		flushEdt();
		assertEquals(0, requestedSlots);
		assertFalse("capacity is already known", sidebarLabels().contains("48,000 gp"));
		pollReplies.remove(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		assertFalse("a failed poll cannot reveal the old allocation", sidebarLabels().contains("Water rune"));
		checkFullControls();

		offerArrives(7, GrandExchangeOfferState.EMPTY, 0);
		call("flushAdviceRefresh");
		flushEdt();
		assertEquals(1, requestedSlots);
		assertFalse("wait for a current price", promptInstructionsVisible());
		pollReplies.remove(0).onSuccess(buy);
		assertTrue("advice returns after collection", sidebarLabels().contains("48,000 gp"));
		assertTrue(promptInstructionsVisible());
	}

	@Test
	public void spareSlotsKeepPreviousPricesUntilTheNewMembershipIsPriced() throws Exception
	{
		membersWorld = false;
		connectSidebar();
		RecommendationSet buy = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		pollReplies.remove(0).onSuccess(buy);
		flushEdt();
		assertTrue(promptInstructionsVisible());

		changeToFreeMembership();
		assertEquals(3, requestedSlots);
		assertTrue("keep the last known cost", sidebarLabels().contains("48,000 gp"));
		assertFalse("wait for the new capacity", promptInstructionsVisible());
		pollReplies.remove(0).onSuccess(buy);
		flushEdt();
		assertTrue("the updated buy can be used", promptInstructionsVisible());
	}

	@Test
	public void anExhaustedDetectionRetiresBuysBeforeTheReplacementPoll() throws Exception
	{
		connectSidebar();
		Gson gson = new Gson();
		pollReplies.remove(0).onSuccess(gson.fromJson(recommendationsJson(), RecommendationSet.class));
		assertTrue(sidebarLabels().contains("48,000 gp"));

		callOnEdt("refreshCharacter");
		detectionReplies.get(1).onSuccess(exhaustedDetection());
		flushEdt();
		flushEdt();
		assertFalse("an exhausted Character cannot start a new buy", sidebarLabels().contains("48,000 gp"));
		pressSkipHotkey();
		assertEquals("no buy Decision remains", 0, count("decision"));

		pollReplies.remove(0).onFailure(new IOException("offline"));
		flushEdt();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Upgrade"));
	}

	@Test
	public void changingHorizonDropsPricesButKeepsTheKnownAllowance() throws Exception
	{
		connectSidebar();
		pollReplies.remove(0).onSuccess(exhaustedList());
		assertTrue(sidebarLabels().contains("7 gp"));
		JComboBox<?> horizon = picker();
		SwingUtilities.invokeAndWait(() -> horizon.setSelectedItem(TradeHorizonTier.M60));
		assertFalse("the previous horizon supplied this price", sidebarLabels().contains("7 gp"));
		pollReplies.remove(0).onFailure(new IOException("offline"));
		flushEdt();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Upgrade"));
	}

	@Test
	public void onlyAnEmptyAnswerWithCapacityExplainsThatNoBuysQualify() throws Exception
	{
		connectSidebar();
		List<String> pending = sidebarLabels();
		Gson gson = new Gson();
		JsonObject empty = gson.fromJson(recommendationsJson(), JsonObject.class);
		empty.add("items", new JsonArray());
		// Neither response has an age warning that could mask identical headings.
		empty.addProperty("score_generated_at_ms", 4_102_444_800_000L);
		empty.addProperty("requested_at_ms", 4_102_444_801_000L);
		empty.addProperty("remaining_slots", 0);
		pollReplies.remove(0).onSuccess(gson.fromJson(empty, RecommendationSet.class));
		List<String> full = sidebarLabels();
		assertNotEquals(pending, full);

		refreshSidebar();
		empty.addProperty("remaining_slots", 1);
		pollReplies.remove(0).onSuccess(gson.fromJson(empty, RecommendationSet.class));
		List<String> available = sidebarLabels();
		assertTrue("with capacity the short status gains an explanation", available.size() > full.size());
	}

	@Test
	public void skipHotkeyNeedsACurrentBuyEvenWhenRefreshLeftTheLastFiguresVisible() throws Exception
	{
		connectSidebar();
		RecommendationSet buy = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		pollReplies.remove(0).onSuccess(buy);
		refreshSidebar();
		pollReplies.remove(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		List<String> retained = sidebarLabels();
		assertTrue(retained.contains("48,000 gp"));

		pressSkipHotkey();
		assertEquals("no target to discard", retained, sidebarLabels());
		assertTrue("no poll without a target", pollReplies.isEmpty());
		assertEquals(0, count("decision"));

		refreshSidebar();
		pollReplies.remove(0).onSuccess(buy);
		flushEdt();
		pressSkipHotkey();
		assertEquals("the same key skips a current buy", 1, count("decision"));
		assertEquals("advance to the next buy", 1, pollReplies.size());
	}

	@Test
	public void refreshRetainsTheLastBuyAcrossAnOfferAndFailureWithoutRestoringItsDecision() throws Exception
	{
		connectSidebar();
		RecommendationSet populated = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		pollReplies.remove(0).onSuccess(populated);
		List<String> fresh = sidebarLabels();
		assertTrue(fresh.contains("Water rune") && fresh.contains("48,000 gp"));

		refreshSidebar();
		List<String> reference = sidebarLabels();
		assertTrue(reference.containsAll(List.of("Water rune", "48,000 gp")));
		assertFalse("a released pin is only for reference", promptInstructionsVisible());
		OfferSetup.view(plugin, 555);
		List<String> viewing = sidebarLabels();
		assertNotEquals("opening the offer changes the heading", fresh, viewing);
		OfferSetup.view(plugin, -1);
		assertEquals("closing the offer while the poll is pending", reference, sidebarLabels());
		assertFalse("Refresh hides Skip until a new answer", waterRuneSkipVisible());

		pollReplies.remove(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		List<String> offline = sidebarLabels();
		assertTrue("a failed read preserves the last good numbers", offline.containsAll(reference));
		assertNotEquals("a failed read adds a warning", reference, offline);
		refreshSidebar();
		pollReplies.remove(0).onSuccess(populated);
		assertEquals("recovery retires the warning", fresh, sidebarLabels());
		assertTrue("the recovered buy can be skipped", waterRuneSkipVisible());
	}

	@Test
	public void refreshingCannotCarryABuyIntoAnotherHorizon() throws Exception
	{
		connectSidebar();
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		assertTrue(sidebarLabels().contains("Water rune"));
		refreshSidebar();
		FlipApiClient.RecommendationSetCallback previous = pollReplies.remove(0);
		JComboBox<?> horizon = picker();
		SwingUtilities.invokeAndWait(() -> horizon.setSelectedItem(TradeHorizonTier.M60));
		previous.onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		assertFalse(sidebarLabels().contains("Water rune"));
	}

	@Test
	public void aPendingPortfolioCannotReportAnEmptyRangeBeforeItsFirstReply() throws Exception
	{
		initializeSidebar(configFrom(temp.newFile("settings.properties")));
		connectWithDetection();
		SwingUtilities.invokeAndWait(() -> {
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
		});
		flushEdt();
		SwingUtilities.invokeAndWait(() -> assertFalse("the count is still unknown",
			SidebarFixture.showsValue(panel.getWrappedPanel(), "0")));
		flipReplies.get(0).onSuccess(new Gson().fromJson("{}", FlipStats.class));
		flushEdt();
		SwingUtilities.invokeAndWait(() -> assertTrue("the matched count is now known to be zero",
			SidebarFixture.showsValue(panel.getWrappedPanel(), "0")));
	}

	@Test
	public void aRefusedFirstFlipsReadEndsThePendingDisplayAcrossRangeChanges() throws Exception
	{
		connectSidebar();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0));
		List<String> pending = sidebarLabels();
		lastBuyPrices.get(555);
		lastBuyReplies.remove(0).onFailure(new IOException("offline"));
		flushEdt();
		assertTrue("a last-buy failure leaves the log pending", sidebarLabels().containsAll(pending));

		flipReplies.remove(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		flushEdt();
		List<String> unavailable = sidebarLabels();
		assertFalse("a warning alone would leave the pending message", unavailable.containsAll(pending));
		assertFalse("a refused log has no matched count", unavailable.contains("0"));

		lastBuyPrices.set(555, 4);
		flushEdt();
		assertEquals("a local buy cannot clear the failed log warning", unavailable, sidebarLabels());
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0));
		assertEquals("a local redraw keeps the failed state", unavailable, sidebarLabels());
		assertTrue("a range change must not retry the read", flipReplies.isEmpty());
	}

	@Test
	public void aMembershipRecheckRestoresTheLedgerWithItsWarning() throws Exception
	{
		membersWorld = false;
		connectSidebar();
		flipReplies.remove(0).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		SwingUtilities.invokeAndWait(() -> {
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
		});
		List<String> fresh = sidebarLabels();
		call("fetchFlipStats");
		flipReplies.remove(0).onFailure(new TransportException(TransportException.Kind.RATE_LIMITED,
			429, 300, "slow down"));
		flushEdt();
		List<String> offline = sidebarLabels();
		assertTrue(fresh.contains("+150 gp"));
		assertTrue(offline.containsAll(fresh));
		assertNotEquals(fresh, offline);

		// A missing slot can delay new requests but does not invalidate the ledger.
		slots[2] = null;
		changeToFreeMembership();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0));
		assertEquals("restore the same ledger and warning on return", offline, sidebarLabels());
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "1h").doClick(0));
		List<String> shorter = sidebarLabels();
		assertTrue("the new range has no sales", shorter.contains("0"));
		assertTrue("the warning survives a local re-slice", shorter.containsAll(
			offline.stream().filter(label -> !fresh.contains(label)).collect(Collectors.toList())));

		slots[2] = geOffer(GrandExchangeOfferState.EMPTY, 0);
		call("refreshClientGeState");
		call("fetchFlipStats");
		assertTrue("restoring the Slot cannot bypass Retry-After", flipReplies.isEmpty());
	}

	@Test
	public void anIncompleteExchangeReadDoesNotBlankTheSameCharactersLoadedStats() throws Exception
	{
		connectSidebar();
		flipReplies.remove(0).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();
		slots[7] = null;
		call("refreshClientGeState");
		SwingUtilities.invokeAndWait(() -> {
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
		});
		assertTrue("the ledger belongs to this Character", sidebarLabels().contains("+150 gp"));
		call("fetchFlipStats");
		assertTrue("network reads still need the complete game context", flipReplies.isEmpty());
	}

	@Test
	public void statsRangeChangesOnlySliceTheLedgerAndPreserveTheTrade() throws Exception
	{
		ConfigManager settings = connectSidebar();
		// Answer the reads that detection already started. A second in-flight
		// refresh would coalesce a request caused by a range selection.
		answerTradeAndStats();
		assertTrue("no requests should still be in flight", flipReplies.isEmpty() && pollReplies.isEmpty());
		asked.clear();

		SwingUtilities.invokeAndWait(() -> {
			assertTrue(SidebarFixture.shows(panel.getWrappedPanel(), "Water rune"));
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
		});
		flushEdt();
		SwingUtilities.invokeAndWait(() -> {
			assertTrue(SidebarFixture.showsValue(panel.getWrappedPanel(), "+150 gp"));
			SidebarFixture.button(panel.getWrappedPanel(), "1h").doClick(0);
		});
		flushEdt();
		SwingUtilities.invokeAndWait(() -> {
			assertTrue(SidebarFixture.showsValue(panel.getWrappedPanel(), "0"));
			SidebarFixture.button(panel.getWrappedPanel(), "Trade").doClick(0);
			assertTrue(SidebarFixture.shows(panel.getWrappedPanel(), "Water rune"));
		});
		flushEdt();
		assertEquals(StatsWindow.H1, settings.getConfig(QfaConfig.class).statsWindow());
		assertTrue("navigation and local ranges must not request more data or send a Decision: " + asked, asked.isEmpty());
	}

	@Test
	public void automaticRenewalAfterAPauseReopensTradeOnlyAfterFreshDetection() throws Exception
	{
		connectSidebar();
		h.session.reportForbidden(h.session.authorization());
		h.until(Phase.PAUSED);
		feedViews();
		SwingUtilities.invokeAndWait(() -> assertFalse(panel.isTradeVisible()));

		h.clock.now += SessionHarness.LIFETIME_SECONDS * 1000 - 60_000;
		h.scheduler.fireLast();
		h.until(v -> v.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feedViews();
		QuoteCache highlighter = (QuoteCache) get("quoteCache");
		highlighter.get(561);
		assertTrue("the old detection cannot authorize personal reads", quoteReplies.isEmpty());
		assertEquals("the same device still needs a new detection after a pause", 2, detections.size());
		detectionReplies.get(1).onSuccess(linkedCharacter());
		flushEdt();
		flushEdt();
		SwingUtilities.invokeAndWait(() -> assertTrue(panel.isTradeVisible()));
		highlighter.get(561);
		assertEquals("the new detection enables personal reads", 1, quoteReplies.size());
	}

	@Test
	public void aReplacementCharacterCannotInheritThePreviousBuyPriceDuringOneLogin() throws Exception
	{
		CharacterDetection answer = connectWithDetection();
		deliverEmptySlots();
		offerArrives(0, GrandExchangeOfferState.BOUGHT, 555);
		offerArrives(0, GrandExchangeOfferState.EMPTY, 0);
		assertEquals(Long.valueOf(100), tracker.heldBuyPrice(555));

		holdClientChecks = true;
		callOnEdt("refreshCharacter");
		detectionReplies.get(1).onSuccess(replacementOf(answer));
		flushEdt();
		asked.clear();
		askForAdvice();
		assertEquals("wait for the new partition", 0, count("recommendations"));

		holdClientChecks = false;
		runClientChecks();
		flushEdt();
		assertTrue("the new partition can request advice", count("recommendations") > 0);
		assertNull("the Sidebar must not use the previous basis for break-even", tracker.heldBuyPrice(555));
	}

	@Test
	public void aMembershipRecheckCannotKeepThePreviousCharactersRecording() throws Exception
	{
		CharacterDetection first = connectWithDetection();
		deliverEmptySlots();
		offerArrives(0, GrandExchangeOfferState.BOUGHT, 555);
		offerArrives(0, GrandExchangeOfferState.EMPTY, 0);
		assertEquals(Long.valueOf(100), tracker.heldBuyPrice(555));

		holdClientChecks = true;
		callOnEdt("refreshCharacter");
		CharacterDetection next = replacementOf(first);
		detectionReplies.get(1).onSuccess(next);
		flushEdt();
		membershipDays = -1;
		call("settleMembershipSignal");
		flushEdt();
		holdClientChecks = false;
		runClientChecks();
		asked.clear();

		membershipDays = 14;
		call("settleMembershipSignal");
		call("refreshClientGeState");
		for (int tick = 0; tick < QfaPlugin.CHARACTER_NAME_WAIT_TICKS; tick++)
		{
			call("detectCharacterIfPending");
		}
		detectionReplies.get(2).onSuccess(next);
		flushEdt();
		flushEdt();
		assertEquals(CHARACTER_B.characterId(), api.detectedCharacter().characterId());
		assertTrue("the replacement can request advice", count("recommendations") > 0);
		assertNull("the earlier recording cannot verify this Character", tracker.heldBuyPrice(555));
	}

	@Test
	public void aReplacementStopsRecordingBeforeTheNextClientCheck() throws Exception
	{
		CharacterDetection first = connectWithDetection();
		deliverEmptySlots();
		holdClientChecks = true;
		callOnEdt("refreshCharacter");
		detectionReplies.get(1).onSuccess(replacementOf(first));
		flushEdt();
		assertEquals(CHARACTER_B.characterId(), api.detectedCharacter().characterId());
		Map<String, String> before = storeContents(root);
		offerArrives(0, GrandExchangeOfferState.BUYING, 556);
		assertEquals("no new evidence belongs to the old Character", before, storeContents(root));
	}

	@Test
	public void pausedAccessCannotRestoreOldAdviceOrStatsAfterRecheck() throws Exception
	{
		connectSidebar();
		answerTradeAndStats();
		assertTrue(sidebarLabels().contains("48,000 gp"));
		SwingUtilities.invokeAndWait(() -> {
			SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0);
			SidebarFixture.button(panel.getWrappedPanel(), "All").doClick(0);
		});
		assertTrue(sidebarLabels().contains("+150 gp"));

		h.session.reportForbidden(h.session.authorization());
		h.until(Phase.PAUSED);
		feedViews();
		assertFalse("a pause hides the current results", sidebarLabels().contains("+150 gp"));

		// Verify the same Character again, holding both replacement reads.
		h.session.recheck();
		h.until(Phase.CONNECTED);
		feedViews();
		detectionReplies.get(1).onSuccess(linkedCharacter());
		flushEdt();
		flushEdt();
		SwingUtilities.invokeAndWait(() -> assertTrue(panel.isTradeVisible()));
		assertFalse("the old buy is gone", sidebarLabels().contains("48,000 gp"));
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Stats").doClick(0));
		assertFalse("the old profit is gone", sidebarLabels().contains("+150 gp"));
	}

	@Test
	public void renewalDecisionWaitsWhileTheTrackerHasStoppedRecording() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		h.storage.held = true;
		h.session.reportUnauthorized(h.session.authorization());
		h.settle();
		feedViews();
		((PersonalRecommendations) get("personal")).decide(new DecisionSubmission(
			"00000000-0000-0000-0000-000000000001", 42, 555, DecisionSubmission.SKIP, 4, 7, 100, 2.5));
		tracker.characterLogout();
		h.storage.held = false;
		h.until(v -> v.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feedViews();
		assertEquals("the renewed bearer cannot send before the Sidebar catches up", 0, count("decision"));
	}

	@Test
	public void aRecordingKeepsTheCharacterIdAndOnlyADigestOfTheGameIdentity() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		offerArrives(0, GrandExchangeOfferState.BUYING, 554);

		assertTrue(tracker.isRecording());
		Map<String, String> files = storeContents(root);
		String marker = files.entrySet().stream().filter(e -> e.getKey().endsWith("character-binding.json"))
			.map(Map.Entry::getValue).findFirst().orElseThrow(AssertionError::new);
		assertTrue("the binding is a digest of the recording key",
			marker.matches("(?s).*\"character_binding\":\"[0-9a-f]{64}\".*"));
		assertTrue(marker.contains("\"character_id\":\"" + SessionHarness.CHARACTER.characterId() + "\""));
		for (String content : files.values())
		{
			assertFalse("no raw account hash is stored", content.contains(String.valueOf(CHARACTER_A_HASH)));
			assertFalse("no raw recording key is stored", content.contains(SessionHarness.CHARACTER.recordingKey()));
		}
		assertTrue(files.keySet().stream().anyMatch(name ->
			name.endsWith(SessionHarness.CHARACTER.characterId() + "/offer-observations.outbox.jsonl")));
	}

	@Test
	public void aGenuineLoginRecordsAndAsksForAdvice() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		offerArrives(0, GrandExchangeOfferState.BUYING, 554);
		int readsBefore = slotReads;
		asked.clear();

		gameLogout();
		assertFalse("a game logout stops recording", tracker.isRecording());
		logIn(CHARACTER_A_HASH);

		assertTrue(tracker.isRecording());
		assertEquals("the next login reconciles the slots again", readsBefore + 1, slotReads);
		assertTrue("advice is asked for once the game has been read", count("recommendations") >= 1);
	}

	@Test
	public void gameLogoutImmediatelyClearsPersonalDisplayButKeepsTheConnection() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		pinARecommendationAndALedger();
		long before = generation();
		gameLogout();

		assertEquals(Phase.CONNECTED, h.session.view().phase());
		assertTrue(generation() > before);
		assertEquals(NO_ITEM, pinnedItemId());
		assertEquals(0, portfolioProfit());
		assertTrue(((Collection<?>) get("currentItems")).isEmpty());
		assertFalse(tracker.isRecording());
	}

	@Test
	public void anotherProcessHoldingTheMigrationLockDoesNotFreezeLoginAndRecordingRetries() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		gameLogout();
		Path lock;
		try (Stream<Path> files = Files.walk(root))
		{
			lock = files.filter(path -> path.getFileName().toString().equals("account-character-binding.lock"))
				.findFirst().orElseThrow(AssertionError::new);
		}
		ExecutorService client = Executors.newSingleThreadExecutor();
		try
		{
			try (HeldLock ignored = HeldLock.start(AccountBindingLockHolder.class, lock.toString()))
			{
				// B has no partition here yet, so opening it takes the lock.
				api.setDetectedCharacter(CHARACTER_B);
				Future<?> login = client.submit(() -> {
					try
					{
						logIn(CHARACTER_B_HASH);
					}
					catch (Exception e)
					{
						throw new AssertionError(e);
					}
				});
				login.get(2, TimeUnit.SECONDS);
				assertFalse("the gate stays closed during contention", tracker.characterVerified());
				assertEquals(0, count("recommendations"));
				holdClientChecks = true;
			}
			Runnable oldRetry = clientChecks.pollFirst(5, TimeUnit.SECONDS);
			assertTrue("retry returns through the client-thread callback", oldRetry != null);
			assertFalse("recording waits for that callback", tracker.isRecording());
			clientChecks.addFirst(oldRetry);
			holdClientChecks = false;
			runClientChecks();
			assertTrue("recording resumes without another login", tracker.isRecording());
			deliverEmptySlots();
			offerArrives(0, GrandExchangeOfferState.BUYING, 554);
			assertTrue(storeContents(root).keySet().stream()
				.anyMatch(path -> path.endsWith(CHARACTER_B.characterId() + "/offer-observations.outbox.jsonl")));
			gameLogout();
			oldRetry.run();
			assertFalse("a callback from the old login cannot restart recording", tracker.isRecording());
		}
		finally
		{
			client.shutdownNow();
		}
	}

	@Test
	public void aWorldHopRetiresAdviceUntilTheNextCompleteRead() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		pinARecommendationAndALedger();
		long generation = generation();
		int readsBefore = slotReads;

		fire(GameState.HOPPING);
		assertTrue(generation() > generation);
		assertEquals(NO_ITEM, pinnedItemId());
		assertEquals(0, portfolioProfit());
		asked.clear();
		fire(GameState.LOADING);
		fire(GameState.LOGGED_IN);
		call("settleMembershipSignal");
		for (int slot = 0; slot < 8; slot++)
		{
			offerArrives(slot, GrandExchangeOfferState.EMPTY, 0);
		}
		assertEquals("GE data without fresh coins cannot request advice", 0, count("recommendations"));
		readGold();
		set("currentGoldCount", 1_000_000L);
		call("refreshClientGeState");
		flushEdt();
		assertTrue(tracker.isRecording());
		assertEquals("the hop reconciles this window again", readsBefore + 1, slotReads);
		assertTrue("the earlier advice remains retired", generation() > generation);
	}

	@Test
	public void noPersonalRequestGoesOutBetweenAHopAndTheNextCharacterCheck() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		long checkBeforeHop = gameSession().check();
		holdClientChecks = true;

		fire(GameState.HOPPING);
		askForAdvice();
		call("fetchFlipStats");
		assertEquals("nothing goes out mid-hop", List.of(), asked);

		fire(GameState.LOADING);
		fire(GameState.LOGGED_IN);
		readGold();
		set("currentGoldCount", 1_000_000L);
		call("settleMembershipSignal");
		deliverEmptySlots();
		call("flushAdviceRefresh");
		flushEdt();
		assertEquals(GameSession.State.VALIDATED, gameSession().state());
		askForAdvice();
		call("fetchFlipStats");
		assertEquals("a validated world waits for its Character check", List.of(), asked);

		Method record = QfaPlugin.class.getDeclaredMethod("recordIfInGame", long.class);
		record.setAccessible(true);
		record.invoke(plugin, checkBeforeHop);
		flushEdt();
		askForAdvice();
		assertEquals("a check from before the hop cannot open the gate", List.of(), asked);

		holdClientChecks = false;
		runClientChecks();
		flushEdt();
		assertEquals(GameSession.State.CHARACTER_CHECKED, gameSession().state());
		assertTrue("the passed check asks for advice", count("recommendations") >= 1);
	}

	@Test
	public void membershipLossDropsAReplyBeforeTheGeRefreshAndRecoveryPollsAgain() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		askForAdvice();
		FlipApiClient.RecommendationSetCallback oldReply = pollReplies.get(pollReplies.size() - 1);
		long oldCheck = gameSession().check();
		membershipDays = -1;
		call("settleMembershipSignal");
		oldReply.onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flushEdt();
		assertEquals("the old in-flight reply cannot pin advice", NO_ITEM, pinnedItemId());

		call("refreshClientGeState");
		call("flushAdviceRefresh");
		flushEdt();
		asked.clear();
		membershipDays = 14;
		call("settleMembershipSignal");
		call("refreshClientGeState");
		call("flushAdviceRefresh");
		flushEdt();
		assertEquals("recovered game reads still need a fresh Character result", 0, count("recommendations"));

		Method record = QfaPlugin.class.getDeclaredMethod("recordIfInGame", long.class);
		record.setAccessible(true);
		api.setDetectedCharacter(SessionHarness.CHARACTER);
		record.invoke(plugin, oldCheck);
		flushEdt();
		assertEquals("the retired check still cannot open the gate", 0, count("recommendations"));
		record.invoke(plugin, gameSession().check());
		flushEdt();
		assertTrue("the successful current check starts a poll immediately", count("recommendations") > 0);
	}

	@Test
	public void membershipRecoveryReportsAgainAndDropsTheRetiredDetectionReply() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		call("startCharacterDetector");
		for (int tick = 0; tick < QfaPlugin.CHARACTER_NAME_WAIT_TICKS; tick++)
		{
			call("detectCharacterIfPending");
		}
		assertEquals(1, detections.size());

		membershipDays = -1;
		call("settleMembershipSignal");
		membershipDays = 14;
		call("settleMembershipSignal");
		call("refreshClientGeState");
		for (int tick = 0; tick < QfaPlugin.CHARACTER_NAME_WAIT_TICKS; tick++)
		{
			call("detectCharacterIfPending");
		}
		assertEquals("recovery reports even the same settled membership", 2, detections.size());
		assertEquals(CharacterDetectionRequest.MEMBER, detections.get(1).membership());

		CharacterDetection answer = linkedCharacter();
		detectionReplies.get(0).onSuccess(answer);
		flushEdt();
		assertEquals(GameSession.State.VALIDATED, gameSession().state());
		askForAdvice();
		assertEquals(0, count("recommendations"));

		detectionReplies.get(1).onSuccess(answer);
		flushEdt();
		flushEdt(); // The settled check queues the resume after the detection callback.
		assertTrue("the new detection settles its own membership check", gameSession().adviceAllowed());
		assertTrue(count("recommendations") > 0);
	}

	@Test
	public void anotherCharacterRecordsIntoItsOwnPartitionWithNothingOfTheFirstShown() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		offerArrives(0, GrandExchangeOfferState.BUYING, 554);
		pinARecommendationAndALedger();
		Map<String, String> before = storeContents(root);
		long generation = generation();
		asked.clear();

		switchCharacter(CHARACTER_B, CHARACTER_B_HASH);
		offerArrives(1, GrandExchangeOfferState.BUYING, 556);

		assertTrue(tracker.isRecording());
		assertTrue("the generation was bumped", generation() > generation);
		assertEquals("the shortlist is gone", NO_ITEM, pinnedItemId());
		assertEquals("Stats are empty", 0, portfolioProfit());
		assertEquals("no held buy price outlives the character", null, tracker.heldBuyPrice(554));
		assertTrue("advice is asked for the new Character", count("recommendations") >= 1);
		Map<String, String> after = storeContents(root);
		for (Map.Entry<String, String> file : before.entrySet())
		{
			assertEquals("the first Character's partition is not rewritten", file.getValue(), after.get(file.getKey()));
		}
		assertTrue(after.keySet().stream()
			.anyMatch(path -> path.endsWith(CHARACTER_B.characterId() + "/offer-observations.outbox.jsonl")));
	}

	@Test
	public void noPersonalRequestIsMadeBeforeDetectionNamesTheCharacter() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		gameLogout();
		api.clearDetectedCharacter();
		logIn(CHARACTER_B_HASH);
		deliverEmptySlots();
		asked.clear();
		int readsBefore = slotReads;

		askForAdvice();
		call("onPanelOpened");
		call("refresh");
		call("fetchFlipStats");
		flushEdt();
		OfferSetup.view(plugin, 554);
		call("renderCurrentCandidate");
		((QuoteCache) get("quoteCache")).get(554);
		((LastBuyPriceCache) get("lastBuyPriceCache")).get(554);
		((LastBuyPriceCache) get("lastBuyPriceCache")).set(554, 100);
		call("flushAdviceRefresh");
		Class<?> pending = Class.forName("com.qualityflippingalgorithm.RecommendationSession$PendingDecision");
		java.lang.reflect.Constructor<?> make = pending.getDeclaredConstructor(int.class, int.class, int.class,
			int.class, double.class, Long.class);
		make.setAccessible(true);
		Method decide = QfaPlugin.class.getDeclaredMethod("reportDecision", pending, String.class);
		decide.setAccessible(true);
		decide.invoke(plugin, make.newInstance(555, 4, 7, 10, 2.5, 42L), "skip");
		flushEdt();

		assertEquals("no Recommendation, Quote, Decision, last buy or Flips request", List.of(), asked);
		assertEquals("no slot read", readsBefore, slotReads);
		assertFalse(tracker.isRecording());
	}

	@Test
	public void offersSeenBeforeDetectionAreNeverRecordedAndDetectionAdoptsOnlyWhatRemains() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		Map<String, String> before = storeContents(root);
		gameLogout();
		api.clearDetectedCharacter();
		logIn(CHARACTER_B_HASH);
		deliverEmptySlots();

		offerArrives(0, GrandExchangeOfferState.BUYING, 555);
		offerArrives(0, GrandExchangeOfferState.BOUGHT, 555);
		offerArrives(0, GrandExchangeOfferState.EMPTY, 0);
		offerArrives(1, GrandExchangeOfferState.SELLING, 556);
		assertEquals("nothing was queued for upload", before, storeContents(root));

		// Detection names B: the slots as they stand now are adopted.
		api.setDetectedCharacter(CHARACTER_B);
		Method record = QfaPlugin.class.getDeclaredMethod("recordIfInGame", long.class);
		record.setAccessible(true);
		record.invoke(plugin, gameSession().check());
		flushEdt();

		assertTrue(tracker.isRecording());
		List<String> kinds = new ArrayList<>();
		for (Map.Entry<String, String> file : storeContents(root).entrySet())
		{
			if (file.getKey().endsWith(CHARACTER_B.characterId() + "/offer-observations.outbox.jsonl"))
			{
				for (String line : file.getValue().split("\n"))
				{
					if (line.contains("\"offer_uuid\""))
					{
						kinds.add(line.contains("\"kind\":\"snapshot\"") && line.contains("\"origin\":\"adopted\"")
							? "adopted-snapshot" : line);
					}
				}
			}
		}
		assertEquals("only what is still in the slots, as adopted; no posted, fill or terminal history of the earlier offers",
			List.of("adopted-snapshot"), kinds);
	}

	@Test
	public void connectingAnotherAccountInTheGameRecordsUnderItsOwnPartitionAndAsksAgain() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		offerArrives(0, GrandExchangeOfferState.BUYING, 554);
		Map<String, String> aBefore = storeContents(root);
		asked.clear();

		switchAccount(2, "Op Beta", DEVICE_B);

		assertTrue("recording resumes at the reconciliation", tracker.isRecording());
		for (Map.Entry<String, String> file : aBefore.entrySet())
		{
			assertEquals("Account A's partition is as it was", file.getValue(), storeContents(root).get(file.getKey()));
		}
		assertTrue("advice is asked for again", count("recommendations") >= 1);
		assertTrue("the Stats read is asked for again", count("flips") >= 1);
	}
}
