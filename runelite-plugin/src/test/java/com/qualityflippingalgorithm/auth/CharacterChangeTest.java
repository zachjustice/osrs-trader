package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.GameSession;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.ActiveOffer;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.PluginCredential;
import com.qualityflippingalgorithm.api.RecommendationPoll;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.fill.GeSearchSuggestion;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.PersonalPortfolio;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.PersonalRecommendations;
import com.qualityflippingalgorithm.offers.OfferObservation;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.qualityflippingalgorithm.ui.SidebarFixture;
import com.qualityflippingalgorithm.ui.StatsWindow;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import com.google.gson.Gson;
import com.google.gson.JsonArray;
import com.google.gson.JsonObject;
import java.awt.event.KeyEvent;
import java.io.BufferedReader;
import java.io.File;
import java.lang.reflect.Constructor;
import java.io.IOException;
import java.io.InputStreamReader;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.FutureTask;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import javax.swing.JComboBox;
import javax.swing.SwingUtilities;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.ItemContainer;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.api.events.ItemContainerChanged;
import net.runelite.api.gameval.InventoryID;
import net.runelite.client.callback.ClientThread;
import net.runelite.client.account.SessionManager;
import net.runelite.client.config.ConfigClient;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.config.Keybind;
import net.runelite.client.config.ProfileManager;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.input.KeyListener;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Changing Character, Account or login under one installation, end to end
 * through the real {@link QfaPlugin} wiring: the real Plugin session
 * ({@link SessionHarness}), Offer Tracker, Sidebar and personal consumers, with
 * only the server transport replaced by one that counts what the plugin asks
 * and keeps its callbacks, so a reply can land late. Detection is not under
 * test: the transport names the detected Character directly. Nothing sleeps.
 *
 * <p>The scenarios start in the game as {@link SessionHarness#CHARACTER}
 * (account hash 1001); {@link #CHARACTER_B} (2002) is another Character of
 * the same Account.
 */
public class CharacterChangeTest
{
	private static final long CHARACTER_A_HASH = 1001;
	private static final long CHARACTER_B_HASH = 2002;
	private static final DetectedCharacter CHARACTER_B = new DetectedCharacter("character-b", "account:2002");
	private static final int NO_ITEM = -1;

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private QfaPlugin plugin;
	private QfaPanel panel;
	private OfferTracker tracker;
	private FlipApiClient api;
	private Path root;
	private ScheduledExecutorService sessionExecutor;
	private ScheduledExecutorService evidenceExecutor;
	private int fed;
	private Integer requestedHorizon;
	private int requestedSlots;
	private boolean membersWorld = true;
	private TradeHorizonTier clientHorizon = TradeHorizonTier.M30;

	private int membershipDays = 14;
	private final AtomicLong accountHash = new AtomicLong(CHARACTER_A_HASH);
	private final AtomicReference<GameState> gameState = new AtomicReference<>(GameState.LOGGED_IN);
	private final GrandExchangeOffer[] slots = new GrandExchangeOffer[8];
	/** What the plugin asked the server, by kind, in order. */
	private final List<String> asked = Collections.synchronizedList(new ArrayList<>());
	private final List<CharacterDetectionRequest> detections = new ArrayList<>();
	private final List<FlipApiClient.CharacterDetectionCallback> detectionReplies = new ArrayList<>();
	private final List<FlipApiClient.RecommendationSetCallback> pollReplies = new ArrayList<>();
	private final List<FlipApiClient.PersonalQuoteCallback> quoteReplies = new ArrayList<>();
	private final List<FlipApiClient.FlipStatsCallback> flipReplies = new ArrayList<>();
	private final LastBuyPriceCache lastBuyPrices = new LastBuyPriceCache();
	private final List<FlipApiClient.LastBuyPriceCallback> lastBuyReplies = new ArrayList<>();
	private int slotReads;
	private volatile boolean holdClientChecks;
	private final List<Runnable> clientChecks = Collections.synchronizedList(new ArrayList<>());

	@Before
	public void setUp() throws Exception
	{
		for (int slot = 0; slot < slots.length; slot++)
		{
			slots[slot] = geOffer(GrandExchangeOfferState.EMPTY, 0);
		}
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		root = temp.getRoot().toPath().resolve("authenticated");
		sessionExecutor = Executors.newSingleThreadScheduledExecutor();
		evidenceExecutor = Executors.newSingleThreadScheduledExecutor();

		Client client = (Client) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] { Client.class },
			(proxy, method, args) -> {
				switch (method.getName())
				{
					case "getGameState": return gameState.get();
					case "getAccountHash": return accountHash.get();
					case "getUsername": return "";
					case "getGrandExchangeOffers": return slots;
					case "getWorldType": return membersWorld ? java.util.EnumSet.of(net.runelite.api.WorldType.MEMBERS)
						: java.util.EnumSet.noneOf(net.runelite.api.WorldType.class);
					case "getVarpValue": return membershipDays;
					default: return defaultFor(method.getReturnType());
				}
			});
		QfaConfig config = (QfaConfig) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { QfaConfig.class }, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "serverOrigin": return h.origin();
					case "tradeHorizonTier": return clientHorizon;
					default: return defaultFor(method.getReturnType());
				}
			});
		ClientThread immediate = new ClientThread()
		{
			@Override
			public void invokeLater(Runnable runnable)
			{
				if (holdClientChecks) clientChecks.add(runnable);
				else runnable.run();
			}
		};
		tracker = new OfferTracker(client, null, GSON);
		tracker.configureAuthenticated(SessionHarness.pluginPath(root));
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			slotReads++;
			asked.add("slots");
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

		panel = new QfaPanel(() -> { }, window -> { }, tier -> { });
		plugin = new QfaPlugin();
		set("panel", panel);
		set("config", config);
		set("client", client);
		set("clientThread", immediate);
		set("offerTracker", tracker);
		set("pluginSession", h.session);
		set("sessionExecutor", sessionExecutor);
		set("evidenceExecutor", evidenceExecutor);
		api = countingApi();
		set("apiClient", api);
		set("quoteCache", new QuoteCache(config));
		set("lastBuyPriceCache", lastBuyPrices);
		set("geSearchSuggestion", new GeSearchSuggestion(client, immediate));
		call("startPersonalRecommendations");
		call("startPersonalQuotes");
		call("startPersonalPortfolio");
		call("settleMembershipSignal");
		flushEdt();
	}

	@After
	public void tearDown()
	{
		sessionExecutor.shutdownNow();
		evidenceExecutor.shutdownNow();
		h.close();
	}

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

	private void initializeSidebar(ConfigManager manager) throws Exception
	{
		set("configManager", manager);
		set("config", manager.getConfig(QfaConfig.class));
		Method initialize = QfaPlugin.class.getDeclaredMethod("initializeSidebar");
		initialize.setAccessible(true);
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				initialize.invoke(plugin);
			}
			catch (ReflectiveOperationException e)
			{
				throw new AssertionError(e);
			}
		});
		panel = (QfaPanel) get("panel");
	}

	private JComboBox<?> picker() throws Exception
	{
		Field field = QfaPanel.class.getDeclaredField("tierPicker");
		field.setAccessible(true);
		return (JComboBox<?>) field.get(panel);
	}

	// Use RuneLite's real config proxy and file format with a disposable
	// profile, without starting the client or touching its active profile.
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

	private static void flushConfigFile(ConfigManager config) throws Exception
	{
		Field profile = ConfigManager.class.getDeclaredField("configProfile");
		profile.setAccessible(true);
		Object data = profile.get(config);
		Method pending = data.getClass().getDeclaredMethod("swapChanges");
		pending.setAccessible(true);
		Method patch = data.getClass().getDeclaredMethod("patch", Map.class);
		patch.setAccessible(true);
		patch.invoke(data, pending.invoke(data));
	}

	// --- the first check, a genuine login, a world hop, a game logout ----------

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

	private CharacterDetection linkedCharacter() throws IOException
	{
		try (InputStreamReader fixture = new InputStreamReader(
			getClass().getResourceAsStream("/contract/character-detection-response.json"), StandardCharsets.UTF_8))
		{
			return new Gson().fromJson(fixture, CharacterDetection.class);
		}
	}

	private void beginDetection() throws Exception
	{
		api.clearDetectedCharacter();
		call("startCharacterDetector");
		callOnEdt("installSessionActions");
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		for (int tick = 0; tick < QfaPlugin.CHARACTER_NAME_WAIT_TICKS; tick++)
		{
			call("detectCharacterIfPending");
		}
	}

	private CharacterDetection connectWithDetection() throws Exception
	{
		beginDetection();
		CharacterDetection answer = linkedCharacter();
		detectionReplies.get(0).onSuccess(answer);
		flushEdt();
		flushEdt(); // The partition check queues the resume after the detection callback.
		SwingUtilities.invokeAndWait(() -> assertTrue(panel.isTradeVisible()));
		return answer;
	}

	private ConfigManager connectSidebar() throws Exception
	{
		ConfigManager settings = configFrom(temp.newFile("settings.properties"));
		settings.setConfiguration(QfaConfig.GROUP, "tradeHorizonTier", TradeHorizonTier.M30);
		initializeSidebar(settings);
		connectWithDetection();
		return settings;
	}

	private void answerTradeAndStats() throws Exception
	{
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flipReplies.remove(0).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();
	}

	private void refreshSidebar() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Refresh").doClick(0));
		flushEdt();
		assertEquals(1, pollReplies.size());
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

	private CharacterDetection exhaustedDetection() throws IOException
	{
		Gson gson = new Gson();
		JsonObject answer = gson.toJsonTree(linkedCharacter()).getAsJsonObject();
		JsonObject character = answer.getAsJsonObject("character");
		character.getAsJsonObject("access_decision").addProperty("state", "free_exhausted");
		character.getAsJsonObject("allowance").addProperty("uses", 100);
		character.getAsJsonObject("allowance").addProperty("window_end_ms", 4_102_444_800_000L);
		return gson.fromJson(answer, CharacterDetection.class);
	}

	private RecommendationSet exhaustedList() throws IOException
	{
		Gson gson = new Gson();
		try (InputStreamReader f = new InputStreamReader(
			getClass().getResourceAsStream("/contract/recommendation-response-exhausted.json"), StandardCharsets.UTF_8))
		{
			JsonObject sale = gson.fromJson(f, JsonObject.class);
			sale.addProperty("horizon_minutes", 30);
			sale.addProperty("user_id", "u-1");
			sale.getAsJsonObject("allowance").addProperty("uses", 100);
			sale.getAsJsonObject("allowance").addProperty("window_end_ms", 4_102_444_800_000L);
			return gson.fromJson(sale, RecommendationSet.class);
		}
	}

	private void sellGuidanceOvertakesDetection() throws Exception
	{
		connectSidebar();
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flushEdt();
		callOnEdt("refreshCharacter");
		askForAdvice();
		pollReplies.remove(0).onSuccess(exhaustedList());
		assertTrue(sidebarLabels().contains("7 gp"));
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

	private PersonalQuote waterRuneSale() throws IOException
	{
		Gson gson = new Gson();
		try (InputStreamReader f = new InputStreamReader(
			getClass().getResourceAsStream("/contract/quote-response-exhausted.json"), StandardCharsets.UTF_8))
		{
			JsonObject price = gson.fromJson(f, JsonObject.class);
			price.addProperty("sell", 8);
			price.getAsJsonObject("sell_guidance").addProperty("sell", 8);
			price.getAsJsonObject("sell_guidance").addProperty("units", 250);
			return gson.fromJson(price, PersonalQuote.class);
		}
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

	private void pressSkipHotkey() throws Exception
	{
		((ConfigManager) get("configManager")).setConfiguration(QfaConfig.GROUP, "skipHotkey",
			new Keybind(KeyEvent.VK_J, 0));
		KeyListener listener = (KeyListener) get("hotkeyListener");
		SwingUtilities.invokeAndWait(() -> listener.keyPressed(
			new KeyEvent(panel, KeyEvent.KEY_PRESSED, 0, 0, KeyEvent.VK_J, 'j')
			{
				@Override public int getExtendedKeyCode() { return VK_J; }
			}));
		flushEdt();
	}

	private boolean waterRuneSkipVisible() throws Exception
	{
		FutureTask<Boolean> check = new FutureTask<>(() ->
			SidebarFixture.skipVisibleFor(panel.getWrappedPanel(), "Water rune"));
		SwingUtilities.invokeAndWait(check);
		return check.get();
	}

	private void checkFullControls() throws Exception
	{
		assertFalse("no control for the hidden buy", waterRuneSkipVisible());
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Refresh"));
		pressSkipHotkey();
		assertEquals("the hotkey cannot skip a hidden buy", 0, count("decision"));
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

	private void changeToFreeMembership() throws Exception
	{
		membershipDays = 0;
		for (int tick = 0; tick < 5; tick++)
		{
			call("settleMembershipSignal");
			call("refreshClientGeState");
		}
		for (int tick = 0; tick < QfaPlugin.CHARACTER_NAME_WAIT_TICKS; tick++)
		{
			call("detectCharacterIfPending");
		}
		Gson gson = new Gson();
		JsonObject free = gson.toJsonTree(linkedCharacter()).getAsJsonObject();
		free.getAsJsonObject("character").addProperty("membership", CharacterDetectionRequest.F2P);
		detectionReplies.get(1).onSuccess(gson.fromJson(free, CharacterDetection.class));
		flushEdt();
		flushEdt();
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

	private void trackViewingItem(int itemId) throws Exception
	{
		Method track = QfaPlugin.class.getDeclaredMethod("trackViewingItem", int.class);
		track.setAccessible(true);
		track.invoke(plugin, itemId);
	}

	private RecommendationSet openUnlistedItem() throws Exception
	{
		connectSidebar();
		RecommendationSet populated = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		pollReplies.remove(0).onSuccess(populated);
		flushEdt();
		trackViewingItem(561);
		flushEdt();
		return populated;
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

	private PersonalQuote natureRuneQuote(int quantity) throws IOException
	{
		try (InputStreamReader fixture = new InputStreamReader(
			getClass().getResourceAsStream("/contract/quote-response.json"), StandardCharsets.UTF_8))
		{
			Gson gson = new Gson();
			JsonObject quote = gson.fromJson(fixture, JsonObject.class);
			quote.addProperty("item_id", 561);
			quote.addProperty("name", "Nature rune");
			quote.addProperty("qty", quantity);
			quote.addProperty("score_generated_at_ms", 4_102_444_800_000L);
			return gson.fromJson(quote, PersonalQuote.class);
		}
	}

	private QuoteCache openPricedNatureRune() throws Exception
	{
		Field clock = PersonalQuotes.class.getDeclaredField("clock");
		clock.setAccessible(true);
		clock.set(get("personalQuotes"), h.clock);
		openUnlistedItem();
		quoteReplies.remove(0).onSuccess(natureRuneQuote(12_000));
		flushEdt();
		return (QuoteCache) get("quoteCache");
	}

	private void coinsChanged(int coins) throws Exception
	{
		ItemContainer inventory = (ItemContainer) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { ItemContainer.class }, (proxy, method, args) ->
				"count".equals(method.getName()) ? coins : defaultFor(method.getReturnType()));
		plugin.onItemContainerChanged(new ItemContainerChanged(InventoryID.INV, inventory));
		flushEdt();
	}

	@Test
	public void aQuoteForThePreviousBalanceCannotSwitchTradeToSellOnly() throws Exception
	{
		connectSidebar();
		answerTradeAndStats();
		QuoteCache highlighter = (QuoteCache) get("quoteCache");
		highlighter.get(555);
		FlipApiClient.PersonalQuoteCallback previous = quoteReplies.remove(0);
		coinsChanged(75_000);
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
		trackViewingItem(555);
		List<String> viewing = sidebarLabels();
		assertNotEquals("opening the offer changes the heading", fresh, viewing);
		trackViewingItem(-1);
		assertEquals("closing the offer while the poll is pending", fresh, sidebarLabels());
		assertFalse("Refresh hides Skip until a new answer", waterRuneSkipVisible());

		pollReplies.remove(0).onFailure(new TransportException(TransportException.Kind.MALFORMED_RESPONSE,
			200, -1, "unreadable answer"));
		List<String> offline = sidebarLabels();
		assertTrue("a failed read preserves the last good numbers", offline.containsAll(fresh));
		assertNotEquals("a failed read adds a warning", fresh, offline);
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

	private boolean promptInstructionsVisible() throws Exception
	{
		FutureTask<Boolean> check = new FutureTask<>(() ->
			SidebarFixture.promptInstructionsVisible(panel.getWrappedPanel()));
		SwingUtilities.invokeAndWait(check);
		return check.get();
	}

	private List<String> sidebarLabels() throws Exception
	{
		FutureTask<List<String>> snapshot = new FutureTask<>(() -> SidebarFixture.labels(panel.getWrappedPanel()));
		SwingUtilities.invokeAndWait(snapshot);
		return snapshot.get();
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

	private static CharacterDetection replacementOf(CharacterDetection answer)
	{
		Gson gson = new Gson();
		return gson.fromJson(gson.toJson(answer)
			.replace(answer.character().characterId(), CHARACTER_B.characterId()), CharacterDetection.class);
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
		Path java = Paths.get(System.getProperty("java.home"), "bin", "java");
		Process holder = new ProcessBuilder(java.toString(), "-cp", System.getProperty("java.class.path"),
			AccountBindingLockHolder.class.getName(), lock.toString()).redirectErrorStream(true).start();
		ExecutorService client = Executors.newSingleThreadExecutor();
		try
		{
			BufferedReader output = new BufferedReader(new InputStreamReader(holder.getInputStream(), StandardCharsets.UTF_8));
			assertEquals("LOCKED", output.readLine());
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
			holder.getOutputStream().close();
			assertTrue(holder.waitFor(5, TimeUnit.SECONDS));
			long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5);
			while (clientChecks.isEmpty() && System.nanoTime() < deadline)
			{
				Thread.sleep(20);
			}
			assertFalse("retry returns through the client-thread callback", clientChecks.isEmpty());
			assertFalse("recording waits for that callback", tracker.isRecording());
			Runnable oldRetry = clientChecks.get(0);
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
			holder.destroyForcibly();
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

	// --- a character change ----------------------------------------------------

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
		set("viewingItemId", 554);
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

	// --- Log out and Connect ---------------------------------------------------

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

	// --- replies from before the change ----------------------------------------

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

	// --- helpers -----------------------------------------------------------------

	/**
	 * Counts the plugin's Portfolio calls. Detection is not under test here, so
	 * it has already named a Character: what gates a call is the Offer
	 * Tracker's character check.
	 */
	private FlipApiClient countingApi()
	{
		FlipApiClient api = new FlipApiClient(null, new Gson())
		{
			@Override
			public void detectCharacter(PluginCredential credential, CharacterDetectionRequest request,
				CharacterDetectionCallback callback)
			{
				detections.add(request);
				detectionReplies.add(callback);
			}

			@Override
			public void fetchRecommendations(PluginCredential credential, RecommendationPoll poll,
				RecommendationSetCallback callback)
			{
				asked.add("recommendations");
				requestedHorizon = poll.request().horizonMinutes();
				requestedSlots = poll.request().slots();
				pollReplies.add(callback);
			}

			@Override
			public void fetchQuote(PluginCredential credential, int itemId, int horizonMinutes, long gold, int slots,
				Collection<ActiveOffer> activeOffers, String membership, boolean f2p, PersonalQuoteCallback callback)
			{
				asked.add("quote");
				quoteReplies.add(callback);
			}

			@Override
			public void postDecision(PluginCredential credential, DecisionSubmission decision,
				DecisionAckCallback callback)
			{
				asked.add("decision");
			}

			@Override
			public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
			{
				asked.add("last-buy");
				lastBuyReplies.add(callback);
			}

			@Override
			public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
			{
				asked.add("flips");
				flipReplies.add(callback);
			}

			@Override
			public void fetchSlots(PluginCredential credential, SlotsCallback callback)
			{
				asked.add("slots");
			}
		};
		api.setDetectedCharacter(SessionHarness.CHARACTER);
		return api;
	}

	/** Connects the first Account while character A is in the game, as Connect made in the game would. */
	private void connectAccount(int user, String name, String device) throws Exception
	{
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH,
			new Reply(200, me("u-" + user, name, "active", device)));
		fire(GameState.LOGIN_SCREEN);
		logIn(accountHash.get());
		h.connectAndApprove(Phase.CONNECTED);
		feedViews();
		deliverEmptySlots();
		// The first Flips read the connection started is answered; what follows is counted from here.
		while (!flipReplies.isEmpty())
		{
			flipReplies.remove(0).onSuccess(new Gson().fromJson("{}", FlipStats.class));
			flushEdt();
		}
		asked.clear();
		pollReplies.clear();
		flipReplies.clear();
	}

	/** Log out and Connect: the operator's only way to change Account. */
	private void switchAccount(int user, String name, String device) throws Exception
	{
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		feedViews();
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH,
			new Reply(200, me("u-" + user, name, "active", device)));
		h.connect();
		h.approve("code-" + h.browser.opened.size());
		SessionView view = h.until(v -> v.phase() == Phase.CONNECTED || v.phase() == Phase.DEVICE_CHANGED);
		if (view.phase() == Phase.DEVICE_CHANGED)
		{
			h.session.acceptDeviceChange();
			h.until(v -> v.phase() == Phase.CONNECTED && name.equals(v.accountName()));
		}
		feedViews();
	}

	/** Hands the plugin every Sidebar snapshot the session has shown since the last call, in order. */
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

	/** A game logout and a login that detection resolves to {@code character}. */
	private void switchCharacter(DetectedCharacter character, long hash) throws Exception
	{
		gameLogout();
		api.setDetectedCharacter(character);
		logIn(hash);
		deliverEmptySlots();
	}

	private void runClientChecks()
	{
		List<Runnable> ready;
		synchronized (clientChecks)
		{
			ready = new ArrayList<>(clientChecks);
			clientChecks.clear();
		}
		for (Runnable task : ready) task.run();
	}

	private void gameLogout() throws Exception
	{
		fire(GameState.LOGIN_SCREEN);
	}

	private void logIn(long hash) throws Exception
	{
		accountHash.set(hash);
		fire(GameState.LOGGING_IN);
		fire(GameState.LOGGED_IN);
		// The reads a login completes: the coins, then the Grand Exchange on the next tick.
		readGold();
		set("currentGoldCount", 1_000_000L);
		call("settleMembershipSignal");
		call("refreshClientGeState");
		call("flushAdviceRefresh");
		flushEdt();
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

	private void deliverEmptySlots() throws Exception
	{
		for (int slot = 0; slot < 8; slot++)
		{
			offerArrives(slot, GrandExchangeOfferState.EMPTY, 0);
		}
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

	private void askForAdvice() throws Exception
	{
		callOnEdt("fetchRecommendations");
		flushEdt();
	}

	/** A shortlist on screen, and Stats with a ledger, as a played session would have. */
	private void pinARecommendationAndALedger() throws Exception
	{
		askForAdvice();
		pollReplies.get(pollReplies.size() - 1)
			.onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		call("fetchFlipStats");
		flushEdt();
		flipReplies.get(flipReplies.size() - 1).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();
		assertEquals(555, pinnedItemId());
		assertEquals(150, portfolioProfit());
	}

	private long generation() throws Exception
	{
		Method method = get("session").getClass().getDeclaredMethod("generation");
		method.setAccessible(true);
		return (Long) method.invoke(get("session"));
	}

	private int pinnedItemId() throws Exception
	{
		Method method = get("session").getClass().getDeclaredMethod("pinnedItemId");
		method.setAccessible(true);
		return (Integer) method.invoke(get("session"));
	}

	private int count(String kind)
	{
		synchronized (asked)
		{
			return (int) asked.stream().filter(kind::equals).count();
		}
	}

	private long portfolioProfit() throws Exception
	{
		return ((PersonalPortfolio) get("personalPortfolio")).ledger().slice(0).profit;
	}

	/** Every file under {@code root}, by relative path, with its content: the store as it stands on disk. */
	private static Map<String, String> storeContents(Path root) throws IOException
	{
		Map<String, String> files = new TreeMap<>();
		if (!Files.exists(root))
		{
			return files;
		}
		try (Stream<Path> walk = Files.walk(root))
		{
			for (Path path : walk.filter(Files::isRegularFile).collect(Collectors.toList()))
			{
				files.put(root.relativize(path).toString(), Files.readString(path));
			}
		}
		return files;
	}

	private static void flushEdt() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> { });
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
		return (GrandExchangeOffer) Proxy.newProxyInstance(CharacterChangeTest.class.getClassLoader(),
			new Class<?>[] { GrandExchangeOffer.class }, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "getState": return state;
					case "getItemId": return itemId;
					case "getQuantitySold": return state == GrandExchangeOfferState.BOUGHT ? 10 : 0;
					case "getTotalQuantity": return state == GrandExchangeOfferState.EMPTY ? 0 : 10;
					case "getPrice": return 100L;
					case "getSpent": return state == GrandExchangeOfferState.BOUGHT ? 1000L : 0L;
					default: return null;
				}
			});
	}

	private static String recommendationsJson()
	{
		return "{\"user_id\":\"u-1\",\"recommendation_id\":42,\"score_generated_at_ms\":1787273002000,"
			+ "\"requested_at_ms\":1787273010123,\"horizon_minutes\":30,\"items\":["
			+ "{\"item_id\":555,\"name\":\"Water rune\",\"buy\":4,\"sell\":7,\"qty\":12000,\"net_unit\":2.5,"
			+ "\"e_profit\":29500.5,\"score\":1250.75,\"slot_hours\":2.2,\"expected_bought\":11200,\"expected_sold\":10300,\"insta_buy\":6,\"insta_sell\":4,\"last_buy_price\":4,"
			+ "\"last_sell_price\":7,\"full_qty\":20000,\"remaining_buy_limit\":12000}],"
			+ "\"remaining_gold\":904000,\"remaining_slots\":1,\"open_offers\":4}";
	}

	/** Two lots (sold at 1000 ms for 50 and at 3000 ms for 100): 150 profit in all. */
	private static String flipsJson()
	{
		return "{\"items\":[{\"item_id\":1,\"item_name\":\"A\",\"qty\":2,\"profit\":150,\"buy_cost\":900,\"tax\":0,"
			+ "\"lot_count\":2,\"lots\":["
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":1000,\"buy_uuid\":\"b\",\"sell_uuid\":\"s\","
			+ "\"buy_cost\":400,\"tax\":1,\"sell_revenue_net\":450,\"profit\":50,\"standing_ms\":null},"
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":3000,\"buy_uuid\":\"b2\",\"sell_uuid\":\"s2\","
			+ "\"buy_cost\":500,\"tax\":1,\"sell_revenue_net\":600,\"profit\":100,\"standing_ms\":null}]}],"
			+ "\"totals\":{\"qty\":2,\"profit\":150,\"buy_cost\":900,\"tax\":2,\"lot_count\":2}}";
	}

	private void callOnEdt(String name) throws Exception
	{
		FutureTask<Void> task = new FutureTask<>(() -> {
			call(name);
			return null;
		});
		SwingUtilities.invokeAndWait(task);
		task.get();
	}

	private void call(String name) throws Exception
	{
		Method method = QfaPlugin.class.getDeclaredMethod(name);
		method.setAccessible(true);
		method.invoke(plugin);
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

	/** The game's first inventory read: the coins are known. */
	@SuppressWarnings("unchecked")
	private void readGold() throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField("gameSession");
		field.setAccessible(true);
		((AtomicReference<GameSession>) field.get(plugin)).updateAndGet(GameSession::goldRead);
	}

	@SuppressWarnings("unchecked")
	private GameSession gameSession() throws Exception
	{
		return ((AtomicReference<GameSession>) get("gameSession")).get();
	}

	private void set(String name, Object value) throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField(name);
		field.setAccessible(true);
		field.set(plugin, value);
	}
}
