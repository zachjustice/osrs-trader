package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.GameSession;
import com.qualityflippingalgorithm.PersonalPortfolio;
import com.qualityflippingalgorithm.api.ActiveOffer;
import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.PluginCredential;
import com.qualityflippingalgorithm.api.RecommendationPoll;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.fill.GeSearchSuggestion;
import com.qualityflippingalgorithm.fill.OfferFiller;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.history.ChatboxPriceHistory;
import com.qualityflippingalgorithm.history.OtherPriceGraphs;
import com.qualityflippingalgorithm.offers.OfferObservation;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.qualityflippingalgorithm.ui.SidebarFixture;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.io.File;
import java.lang.reflect.Constructor;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.atomic.AtomicReference;
import javax.swing.JButton;
import javax.swing.JComboBox;
import javax.swing.JLabel;
import javax.swing.SwingUtilities;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GameTick;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.account.SessionManager;
import net.runelite.client.callback.ClientThread;
import net.runelite.client.config.ConfigClient;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.config.ProfileManager;
import net.runelite.client.eventbus.EventBus;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Accept, Skip and a Trade horizon change through the real plugin wiring: the
 * Sidebar the plugin builds (its Skip button and tier picker), the real
 * Grand Exchange callback on a fake game client, the real Plugin session, and
 * a transport that records each outgoing request body and holds its reply
 * until the test releases it. The plugin alone orders its callbacks, so a
 * cleared card without a submitted Decision fails here.
 */
public class AdviceDecisionTest
{
	private static final int NO_ITEM = -1;
	private static final Gson GSON = new Gson();

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private QfaPlugin plugin;
	private QfaPanel panel;
	private OfferTracker tracker;
	private ScheduledExecutorService sessionExecutor;
	private ScheduledExecutorService evidenceExecutor;
	private int fed;

	private final AtomicReference<GameState> gameState = new AtomicReference<>(GameState.LOGGED_IN);
	private final GrandExchangeOffer[] slots = new GrandExchangeOffer[8];
	/** Every Recommendations request body, in order, with its held reply. */
	private final List<Poll> polls = Collections.synchronizedList(new ArrayList<>());
	/** Every Decision request body, in order. */
	private final List<JsonObject> decisions = Collections.synchronizedList(new ArrayList<>());
	private final List<FlipApiClient.FlipStatsCallback> flipReplies = Collections.synchronizedList(new ArrayList<>());

	private static final class Poll
	{
		final JsonObject body;
		final FlipApiClient.RecommendationSetCallback reply;

		Poll(JsonObject body, FlipApiClient.RecommendationSetCallback reply)
		{
			this.body = body;
			this.reply = reply;
		}
	}

	@Before
	public void setUp() throws Exception
	{
		for (int slot = 0; slot < slots.length; slot++)
		{
			slots[slot] = geOffer(GrandExchangeOfferState.EMPTY, 0);
		}
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		sessionExecutor = Executors.newSingleThreadScheduledExecutor();
		evidenceExecutor = Executors.newSingleThreadScheduledExecutor();

		Client client = (Client) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] { Client.class },
			(proxy, method, args) -> {
				switch (method.getName())
				{
					case "getGameState": return gameState.get();
					case "getAccountHash": return 1001L;
					case "getUsername": return "";
					case "getGrandExchangeOffers": return slots;
					case "getWorldType": return java.util.EnumSet.of(net.runelite.api.WorldType.MEMBERS);
					case "getVarpValue": return 14;
					default: return defaultFor(method.getReturnType());
				}
			});
		ClientThread immediate = new ClientThread()
		{
			@Override
			public void invokeLater(Runnable runnable)
			{
				runnable.run();
			}
		};
		tracker = new OfferTracker(client, null, GSON);
		tracker.configureAuthenticated(SessionHarness.pluginPath(temp.getRoot().toPath().resolve("authenticated")));
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			OfferObservation.SlotsResponse view = new OfferObservation.SlotsResponse();
			view.slots = new ArrayList<>();
			for (int slot = 0; slot < 8; slot++)
			{
				OfferObservation.SlotOccupancy occupancy = new OfferObservation.SlotOccupancy();
				occupancy.slot = slot;
				occupancy.offers = new ArrayList<>();
				view.slots.add(occupancy);
			}
			listener.onSlots(view);
			return () -> { };
		});

		plugin = new QfaPlugin();
		ConfigManager configManager = configFrom(temp.getRoot().toPath().resolve("settings.properties").toFile());
		QfaConfig config = configManager.getConfig(QfaConfig.class);
		set("configManager", configManager);
		set("config", config);
		set("client", client);
		set("clientThread", immediate);
		set("offerTracker", tracker);
		set("pluginSession", h.session);
		set("sessionExecutor", sessionExecutor);
		set("evidenceExecutor", evidenceExecutor);
		set("apiClient", recordingApi());
		set("quoteCache", new QuoteCache(config));
		set("lastBuyPriceCache", new LastBuyPriceCache());
		set("geSearchSuggestion", new GeSearchSuggestion(client, immediate));
		set("offerFiller", new OfferFiller(client));
		// The fake client has no offer setup widgets, so game ticks never request Wiki history.
		set("priceHistory", new ChatboxPriceHistory(client, config,
			new OtherPriceGraphs(null, configManager, null), null, immediate, configManager));
		// The Sidebar the plugin builds, so Skip and the picker reach its own handlers.
		set("priceClock", java.time.Clock.fixed(java.time.Instant.ofEpochMilli(1787273010123L), java.time.ZoneOffset.UTC));
		onEdt("initializeSidebar");
		panel = (QfaPanel) get("panel");
		call("startPersonalRecommendations");
		call("startPersonalQuotes");
		call("startPersonalPortfolio");
		call("settleMembershipSignal");
		flushEdt();
		connect();
	}

	@After
	public void tearDown()
	{
		sessionExecutor.shutdownNow();
		evidenceExecutor.shutdownNow();
		h.close();
	}

	@Test
	public void anObservedBuySubmitsOneDecisionForTheDisplayedCardAndTheNextRequestExcludesIt() throws Exception
	{
		showWaterRune();

		offerArrives(0, GrandExchangeOfferState.BUYING, 555);

		assertEquals(1, decisions.size());
		assertDecision(decisions.get(0), "accept", 42, 555, 4, 7, 900, 2.5);
		Poll next = nextPoll();
		assertEquals(List.of(555), excluded(next));

		answer(next, shortlist(43, 480, item(554, "Fire rune", 5, 6, 800, 0.75)));
		assertEquals(554, pinnedItemId());
		offerArrives(0, GrandExchangeOfferState.BUYING, 555);
		assertEquals("a repeated buy callback leaves the newer pin", 554, pinnedItemId());
		assertEquals("and submits nothing for it", 1, decisions.size());
	}

	@Test
	public void skipSubmitsOneDecisionForTheDisplayedCardAndTheNextRequestExcludesIt() throws Exception
	{
		showWaterRune();
		int before = polls.size();

		clickSkip();

		assertEquals(1, decisions.size());
		assertDecision(decisions.get(0), "skip", 42, 555, 4, 7, 900, 2.5);
		assertEquals("Skip asks again at once", before + 1, polls.size());
		assertEquals(List.of(555), excluded(last()));
		assertEquals(NO_ITEM, pinnedItemId());
	}

	@Test
	public void skipIdentifiesTheRecommendationWhileAnotherOfferIsOpen() throws Exception
	{
		showWaterRune();
		OfferSetup.buy(plugin, 554);
		OfferSetup.inspect(panel, root -> assertTrue(SidebarFixture.showsValue(root, "Fire rune")));
		OfferSetup.buy(plugin, 555);
		OfferSetup.inspect(panel, root -> assertTrue(SidebarFixture.showsValue(root, "Water rune")));
		viewItem(NO_ITEM);
		OfferSetup.inspect(panel, root -> {
			assertTrue(SidebarFixture.showsValue(root, "Water rune"));
			assertTrue(SidebarFixture.skipVisibleFor(root, "Water rune"));
		});
		OfferSetup.buy(plugin, 554);
		assertEquals("Wiki target", 554, call("displayedItemId"));
		OfferSetup.inspect(panel, root -> {
			assertTrue(SidebarFixture.showsValue(root, "Fire rune"));
			JButton skip = SidebarFixture.visible(root, JButton.class).stream()
				.filter(b -> b.getToolTipText() != null && b.getToolTipText().contains("Water rune"))
				.findFirst().orElseThrow();
			skip.doClick(0);
		});
		flushEdt();
		assertEquals(1, decisions.size());
		assertDecision(decisions.get(0), "skip", 42, 555, 4, 7, 900, 2.5);
		SwingUtilities.invokeAndWait(() -> assertTrue(SidebarFixture.visible(panel.getWrappedPanel(), JButton.class)
			.stream().noneMatch(b -> b.getToolTipText() != null && b.getToolTipText().contains("Water rune"))));
	}

	private void viewItem(int item) throws Exception
	{
		OfferSetup.view(plugin, item);
		flushEdt();
	}

	@Test
	public void buyingDuringRefreshRetiresOnlyTheMatchingDisplayWithoutADecision() throws Exception
	{
		showWaterRune();
		OfferSetup.inspect(panel, root -> {
			assertTrue(SidebarFixture.skipVisibleFor(root, "Water rune"));
			SidebarFixture.button(root, "Refresh").doClick(0);
			assertFalse(SidebarFixture.skipVisibleFor(root, "Water rune"));
			assertTrue(SidebarFixture.showsValue(root, "Water rune"));
			try
			{
				assertEquals(NO_ITEM, pinnedItemId());
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		});
		flushEdt();
		offerArrives(1, GrandExchangeOfferState.BUYING, 554);
		viewItem(554);
		viewItem(NO_ITEM);
		SwingUtilities.invokeAndWait(() -> assertTrue(SidebarFixture.showsValue(panel.getWrappedPanel(), "Water rune")));

		viewItem(555);
		offerArrives(0, GrandExchangeOfferState.BUYING, 555);
		Poll followup = nextPoll();
		viewItem(555);
		SwingUtilities.invokeAndWait(() -> assertFalse("a live Offer cannot reuse its old allocation",
			SidebarFixture.showsValue(panel.getWrappedPanel(), "3,600 gp")));
		Method pricing = QfaPlugin.class.getDeclaredMethod("resolveViewingPricing");
		pricing.setAccessible(true);
		assertNull("the numeric prompt must wait for the current Quote", pricing.invoke(plugin));
		followup.reply.onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		flushEdt();
		assertTrue("Refresh has already released the Decision pin", decisions.isEmpty());
		assertTrue("a display-only buy cannot change the exclusions", excluded(followup).isEmpty());
		assertNull("a failed poll cannot restore the old allocation", pricing.invoke(plugin));
		viewItem(NO_ITEM);
		SwingUtilities.invokeAndWait(() -> assertFalse(SidebarFixture.showsValue(panel.getWrappedPanel(), "Water rune")));
	}

	@Test
	public void capacityRecoveryKeepsThePinnedItemWithItsNewDecision() throws Exception
	{
		showWaterRune();
		for (int slot = 0; slot < 8; slot++)
		{
			offerArrives(slot, GrandExchangeOfferState.SELLING, 1000 + slot);
		}
		Poll full = nextPoll();
		full.reply.onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		flushEdt();
		SwingUtilities.invokeAndWait(() -> assertFalse(SidebarFixture.showsValue(panel.getWrappedPanel(), "Water rune")));

		// Two items can be funded. The new top choice is not the original buy.
		offerArrives(7, GrandExchangeOfferState.EMPTY, 0);
		offerArrives(6, GrandExchangeOfferState.EMPTY, 0);
		JsonObject result = json(shortlist(83, 480, item(554, "Fire rune", 2, 5, 600, 1.5),
			item(555, "Water rune", 5, 8, 700, 2.25)));
		result.addProperty("remaining_slots", 2);
		result.addProperty("open_offers", 6);
		answer(nextPoll(), result.toString());
		SwingUtilities.invokeAndWait(() -> {
			assertTrue(SidebarFixture.showsValue(panel.getWrappedPanel(), "Water rune"));
			assertTrue(SidebarFixture.showsValue(panel.getWrappedPanel(), "3,500 gp"));
		});
		clickSkip();
		assertEquals(1, decisions.size());
		assertDecision(decisions.get(0), "skip", 83, 555, 5, 8, 700, 2.25);
	}

	@Test
	public void aRefreshedItemLowerInTheShortlistSubmitsItsUpdatedNumbers() throws Exception
	{
		showWaterRune();
		askForAdvice();
		answer(last(), shortlist(44, 480, item(554, "Fire rune", 5, 6, 800, 0.75),
			item(555, "Water rune", 5, 8, 700, 2.25)));
		assertEquals("the card stays on its item", 555, pinnedItemId());
		assertEquals("5 gp", shown("buyAt"));

		offerArrives(0, GrandExchangeOfferState.BUYING, 555);

		assertEquals(1, decisions.size());
		assertDecision(decisions.get(0), "accept", 44, 555, 5, 8, 700, 2.25);
		assertEquals(List.of(555), excluded(nextPoll()));
	}

	@Test
	public void aNewHorizonDropsTheExclusionAndHeldRepliesCannotRestoreTheOldPinOrLedger() throws Exception
	{
		showWaterRune();
		call("fetchFlipStats");
		flushEdt();
		flipReplies.get(flipReplies.size() - 1).onSuccess(GSON.fromJson(flipsJson(), FlipStats.class));
		flushEdt();
		assertEquals(150, portfolioProfit());
		askForAdvice();
		Poll beforeSkip = last();
		clickSkip();
		Poll afterSkip = last();
		assertEquals(List.of(555), excluded(afterSkip));

		JComboBox<?> picker = (JComboBox<?>) getFrom(panel, "tierPicker");
		SwingUtilities.invokeAndWait(() -> picker.setSelectedItem(TradeHorizonTier.M240));
		flushEdt();

		Poll retiered = last();
		assertEquals(240, retiered.body.get("horizon_minutes").getAsInt());
		assertEquals("a new horizon reopens skipped items", List.of(), excluded(retiered));

		answer(beforeSkip, shortlist(45, 480, item(555, "Water rune", 4, 7, 900, 2.5)));
		answer(afterSkip, shortlist(46, 480, item(554, "Fire rune", 5, 6, 800, 0.75)));
		assertEquals("old-horizon replies restore no pin", NO_ITEM, pinnedItemId());
		assertTrue(((Collection<?>) get("currentItems")).isEmpty());
		assertEquals("nor clear the ledger", 150, portfolioProfit());

		answer(retiered, shortlist(47, 240, item(556, "Air rune", 3, 5, 600, 1.5)));
		assertEquals(556, pinnedItemId());
		assertEquals(150, portfolioProfit());
		assertEquals("only Skip submitted a Decision", 1, decisions.size());
		assertDecision(decisions.get(0), "skip", 42, 555, 4, 7, 900, 2.5);
	}

	// --- helpers -----------------------------------------------------------------

	/** Records each request body as the client would serialize it and keeps the reply back. */
	private FlipApiClient recordingApi()
	{
		FlipApiClient api = new FlipApiClient(null, GSON)
		{
			@Override
			public void detectCharacter(PluginCredential credential, CharacterDetectionRequest request,
				CharacterDetectionCallback callback)
			{
			}

			@Override
			public void fetchRecommendations(PluginCredential credential, RecommendationPoll poll,
				RecommendationSetCallback callback)
			{
				polls.add(new Poll(json(GSON.toJson(poll.request())), callback));
			}

			@Override
			public void fetchQuote(PluginCredential credential, int itemId, int horizonMinutes, long gold, int slots,
				Collection<ActiveOffer> activeOffers, String membership, boolean f2p, PersonalQuoteCallback callback)
			{
			}

			@Override
			public void postDecision(PluginCredential credential, DecisionSubmission decision,
				DecisionAckCallback callback)
			{
				decisions.add(json(GSON.toJson(decision)));
			}

			@Override
			public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
			{
			}

			@Override
			public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
			{
				flipReplies.add(callback);
			}

			@Override
			public void fetchSlots(PluginCredential credential, SlotsCallback callback)
			{
			}
		};
		api.setDetectedCharacter(SessionHarness.CHARACTER);
		return api;
	}

	/** Connects an Account in the game and completes the login's reads, as a played session would. */
	private void connect() throws Exception
	{
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH,
			new Reply(200, me("u-1", "Op Alpha", "active", SessionHarness.DEVICE_A)));
		fire(GameState.LOGIN_SCREEN);
		fire(GameState.LOGGING_IN);
		fire(GameState.LOGGED_IN);
		readGold();
		set("currentGoldCount", 1_000_000L);
		call("settleMembershipSignal");
		call("refreshClientGeState");
		call("flushAdviceRefresh");
		flushEdt();
		h.connectAndApprove(Phase.CONNECTED);
		feedViews();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.connect(panel));
		for (int slot = 0; slot < 8; slot++)
		{
			offerArrives(slot, GrandExchangeOfferState.EMPTY, 0);
		}
		while (!flipReplies.isEmpty())
		{
			flipReplies.remove(0).onSuccess(GSON.fromJson("{}", FlipStats.class));
			flushEdt();
		}
	}

	/** Water rune on the card from Recommendation 42, with the numbers its Decision must echo. */
	private void showWaterRune() throws Exception
	{
		askForAdvice();
		answer(last(), shortlist(42, 480, item(555, "Water rune", 4, 7, 900, 2.5),
			item(554, "Fire rune", 5, 6, 800, 0.75)));
		assertEquals(555, pinnedItemId());
		SwingUtilities.invokeAndWait(() -> assertTrue(SidebarFixture.showsValue(panel.getWrappedPanel(), "Water rune")));
		openOption("Water rune");
		assertEquals("4 gp", shown("buyAt"));
		assertEquals("7 gp", shown("sellAt"));
		assertEquals("900", shown("quantity"));
		assertTrue(decisions.isEmpty());
	}

	private void openOption(String name) throws Exception
	{
		SwingUtilities.invokeAndWait(() -> SidebarFixture.visible(panel.getWrappedPanel(), JButton.class).stream()
			.filter(button -> name.equals(button.getAccessibleContext().getAccessibleName())).findFirst().orElseThrow().doClick(0));
		flushEdt();
	}

	@Test
	public void switchingOptionsAndReturningAreLocalAndRefreshPreservesChoice() throws Exception
	{
		showWaterRune();
		int before = polls.size();
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Back").doClick(0));
		openOption("Fire rune");
		assertEquals("5 gp", shown("buyAt"));
		assertEquals(before, polls.size());
		assertTrue(decisions.isEmpty());
		askForAdvice();
		answer(last(), shortlist(46, 480, item(554, "Fire rune", 6, 8, 650, 1),
			item(555, "Water rune", 5, 8, 700, 2.25)));
		assertEquals("6 gp", shown("buyAt"));
		clickSkip();
		assertDecision(decisions.get(0), "skip", 46, 554, 6, 8, 650, 1);
	}

	private void feedViews() throws Exception
	{
		Method onSessionView = QfaPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
		onSessionView.setAccessible(true);
		while (fed < h.views.size())
		{
			SessionView view = h.views.get(fed++);
			SwingUtilities.invokeAndWait(() -> {
				try
				{
					onSessionView.invoke(plugin, view);
				}
				catch (ReflectiveOperationException e)
				{
					throw new AssertionError(e);
				}
			});
			flushEdt();
		}
	}

	private void fire(GameState state) throws Exception
	{
		gameState.set(state);
		GameStateChanged event = new GameStateChanged();
		event.setGameState(state);
		plugin.onGameStateChanged(event);
		tracker.onGameStateChanged(event);
		flushEdt();
	}

	private void offerArrives(int slot, GrandExchangeOfferState state, int item) throws Exception
	{
		GrandExchangeOffer offer = geOffer(state, item);
		slots[slot] = offer;
		GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
		event.setSlot(slot);
		event.setOffer(offer);
		plugin.onGrandExchangeOfferChanged(event);
		tracker.onGrandExchangeOfferChanged(event);
		flushEdt();
	}

	private void clickSkip() throws Exception
	{
		JButton skip = (JButton) getFrom(panel, "skipButton");
		SwingUtilities.invokeAndWait(skip::doClick);
		flushEdt();
	}

	private void askForAdvice() throws Exception
	{
		onEdt("fetchRecommendations");
		flushEdt();
	}

	/** The request the next game tick sends after an Offer change. */
	private Poll nextPoll() throws Exception
	{
		int before = polls.size();
		plugin.onGameTick(new GameTick());
		flushEdt();
		assertEquals(before + 1, polls.size());
		return last();
	}

	private Poll last()
	{
		assertFalse("no Recommendations request was sent", polls.isEmpty());
		return polls.get(polls.size() - 1);
	}

	private static void answer(Poll poll, String set) throws Exception
	{
		poll.reply.onSuccess(GSON.fromJson(set, RecommendationSet.class));
		flushEdt();
	}

	private static List<Integer> excluded(Poll poll)
	{
		List<Integer> ids = new ArrayList<>();
		if (poll.body.has("skip"))
		{
			poll.body.getAsJsonArray("skip").forEach(id -> ids.add(id.getAsInt()));
		}
		return ids;
	}

	private static void assertDecision(JsonObject seen, String action, long recommendationId, int itemId, int buy,
		int sell, int qty, double netUnit)
	{
		assertFalse(seen.get("decision_id").getAsString().isBlank());
		JsonObject rest = json(seen.toString());
		rest.remove("decision_id");
		JsonObject expected = new JsonObject();
		expected.addProperty("recommendation_id", recommendationId);
		expected.addProperty("item_id", itemId);
		expected.addProperty("action", action);
		expected.addProperty("buy", buy);
		expected.addProperty("sell", sell);
		expected.addProperty("qty", qty);
		expected.addProperty("net_unit", netUnit);
		assertEquals(json(expected.toString()), rest);
	}

	private String shown(String row) throws Exception
	{
		return ((JLabel) getFrom(getFrom(panel, row), "value")).getText();
	}

	private int pinnedItemId() throws Exception
	{
		Method method = get("session").getClass().getDeclaredMethod("pinnedItemId");
		method.setAccessible(true);
		return (Integer) method.invoke(get("session"));
	}

	private long portfolioProfit() throws Exception
	{
		return ((PersonalPortfolio) get("personalPortfolio")).ledger().slice(0).profit;
	}

	private static String shortlist(long recommendationId, int horizonMinutes, String... items)
	{
		return "{\"user_id\":\"u-1\",\"recommendation_id\":" + recommendationId
			+ ",\"score_generated_at_ms\":1787273002000,\"requested_at_ms\":1787273010123,\"horizon_minutes\":"
			+ horizonMinutes + ",\"items\":[" + String.join(",", items) + "],"
			+ "\"remaining_gold\":904000,\"remaining_slots\":1,\"open_offers\":4}";
	}

	private static String item(int itemId, String name, int buy, int sell, int qty, double netUnit)
	{
		return "{\"item_id\":" + itemId + ",\"name\":\"" + name + "\",\"buy\":" + buy + ",\"sell\":" + sell
			+ ",\"qty\":" + qty + ",\"net_unit\":" + netUnit + "}";
	}

	/** One lot of 150 profit. */
	private static String flipsJson()
	{
		return "{\"items\":[{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"profit\":150,\"buy_cost\":400,\"tax\":1,"
			+ "\"lot_count\":1,\"lots\":["
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":1000,\"buy_uuid\":\"b\",\"sell_uuid\":\"s\","
			+ "\"buy_cost\":400,\"tax\":1,\"sell_revenue_net\":551,\"profit\":150,\"standing_ms\":null}]}],"
			+ "\"totals\":{\"qty\":1,\"profit\":150,\"buy_cost\":400,\"tax\":1,\"lot_count\":1}}";
	}

	private static JsonObject json(String body)
	{
		return new JsonParser().parse(body).getAsJsonObject();
	}

	// RuneLite's real config proxy over a disposable profile, as the picker writes through it.
	private ConfigManager configFrom(File file) throws Exception
	{
		Constructor<ConfigManager> manager = ConfigManager.class.getDeclaredConstructor(String.class,
			ScheduledExecutorService.class, EventBus.class, Client.class, Gson.class, ConfigClient.class,
			ProfileManager.class, SessionManager.class);
		manager.setAccessible(true);
		ConfigManager config = manager.newInstance(null, sessionExecutor, new EventBus(), null,
			new Gson(), null, null, null);
		Field profile = ConfigManager.class.getDeclaredField("configProfile");
		profile.setAccessible(true);
		Constructor<?> data = profile.getType().getDeclaredConstructor(File.class);
		data.setAccessible(true);
		profile.set(config, data.newInstance(file));
		return config;
	}

	@SuppressWarnings("unchecked")
	private void readGold() throws Exception
	{
		((AtomicReference<GameSession>) get("gameSession")).updateAndGet(GameSession::goldRead);
	}

	private static void flushEdt() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> { });
	}

	private void onEdt(String name) throws Exception
	{
		Method method = QfaPlugin.class.getDeclaredMethod(name);
		method.setAccessible(true);
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				method.invoke(plugin);
			}
			catch (ReflectiveOperationException e)
			{
				throw new AssertionError(e);
			}
		});
	}

	private Object call(String name) throws Exception
	{
		Method method = QfaPlugin.class.getDeclaredMethod(name);
		method.setAccessible(true);
		return method.invoke(plugin);
	}

	private Object get(String name) throws Exception
	{
		return getFrom(plugin, name);
	}

	private static Object getFrom(Object target, String name) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		return field.get(target);
	}

	private void set(String name, Object value) throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField(name);
		field.setAccessible(true);
		field.set(plugin, value);
	}

	private static Object defaultFor(Class<?> type)
	{
		if (type == boolean.class)
		{
			return false;
		}
		if (type == long.class)
		{
			return 0L;
		}
		return type.isPrimitive() ? (Object) 0 : null;
	}

	private static GrandExchangeOffer geOffer(GrandExchangeOfferState state, int itemId)
	{
		return (GrandExchangeOffer) Proxy.newProxyInstance(AdviceDecisionTest.class.getClassLoader(),
			new Class<?>[] { GrandExchangeOffer.class }, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "getState": return state;
					case "getItemId": return itemId;
					case "getQuantitySold": return 0;
					case "getTotalQuantity": return state == GrandExchangeOfferState.EMPTY ? 0 : 10;
					case "getPrice": return 100L;
					case "getSpent": return 0L;
					default: return null;
				}
			});
	}
}
