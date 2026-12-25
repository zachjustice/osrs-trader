package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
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
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.fill.GeSearchSuggestion;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.PersonalPortfolio;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.offers.OfferObservation;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.qualityflippingalgorithm.ui.SidebarFixture;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import java.awt.event.KeyEvent;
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
import java.util.ArrayList;
import java.util.Collection;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import java.util.concurrent.LinkedBlockingDeque;
import java.util.concurrent.Executors;
import java.util.concurrent.FutureTask;
import java.util.concurrent.ScheduledExecutorService;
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
import org.junit.rules.TemporaryFolder;

/**
 * Changing Character, Account or login under one installation, end to end
 * through the real {@link QfaPlugin} wiring: the real Plugin session
 * ({@link SessionHarness}), Offer Tracker, Sidebar and personal consumers, with
 * only the server transport replaced by one that counts what the plugin asks
 * and keeps its callbacks, so a reply can land late. Detection is not under
 * test: the transport names the detected Character directly.
 *
 * <p>The scenarios start in the game as {@link SessionHarness#CHARACTER}
 * (account hash 1001); {@link #CHARACTER_B} (2002) is another Character of
 * the same Account.
 */
public abstract class CharacterHarness
{
	static final long CHARACTER_A_HASH = 1001;
	static final long CHARACTER_B_HASH = 2002;
	static final DetectedCharacter CHARACTER_B = new DetectedCharacter("character-b", "account:2002");
	static final int NO_ITEM = -1;

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	SessionHarness h;
	QfaPlugin plugin;
	QfaPanel panel;
	OfferTracker tracker;
	FlipApiClient api;
	Path root;
	private ScheduledExecutorService sessionExecutor;
	private ScheduledExecutorService evidenceExecutor;
	private int fed;
	Integer requestedHorizon;
	int requestedSlots;
	boolean membersWorld = true;
	TradeHorizonTier clientHorizon = TradeHorizonTier.M30;

	int membershipDays = 14;
	private final AtomicLong accountHash = new AtomicLong(CHARACTER_A_HASH);
	private final AtomicReference<GameState> gameState = new AtomicReference<>(GameState.LOGGED_IN);
	final GrandExchangeOffer[] slots = new GrandExchangeOffer[8];
	/** What the plugin asked the server, by kind, in order. */
	final List<String> asked = Collections.synchronizedList(new ArrayList<>());
	final List<CharacterDetectionRequest> detections = new ArrayList<>();
	final List<FlipApiClient.CharacterDetectionCallback> detectionReplies = new ArrayList<>();
	final List<FlipApiClient.RecommendationSetCallback> pollReplies = new ArrayList<>();
	final List<FlipApiClient.PersonalQuoteCallback> quoteReplies = new ArrayList<>();
	final List<FlipApiClient.FlipStatsCallback> flipReplies = new ArrayList<>();
	final LastBuyPriceCache lastBuyPrices = new LastBuyPriceCache();
	final List<FlipApiClient.LastBuyPriceCallback> lastBuyReplies = new ArrayList<>();
	int slotReads;
	volatile boolean holdClientChecks;
	final LinkedBlockingDeque<Runnable> clientChecks = new LinkedBlockingDeque<>();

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

	void initializeSidebar(ConfigManager manager) throws Exception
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

	JComboBox<?> picker() throws Exception
	{
		Field field = QfaPanel.class.getDeclaredField("tierPicker");
		field.setAccessible(true);
		return (JComboBox<?>) field.get(panel);
	}

	// Use RuneLite's real config proxy and file format with a disposable
	// profile, without starting the client or touching its active profile.
	ConfigManager configFrom(File file) throws Exception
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

	static void flushConfigFile(ConfigManager config) throws Exception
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

	CharacterDetection linkedCharacter() throws IOException
	{
		try (InputStreamReader fixture = new InputStreamReader(
			getClass().getResourceAsStream("/contract/character-detection-response.json"), StandardCharsets.UTF_8))
		{
			return new Gson().fromJson(fixture, CharacterDetection.class);
		}
	}

	void beginDetection() throws Exception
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

	CharacterDetection connectWithDetection() throws Exception
	{
		beginDetection();
		CharacterDetection answer = linkedCharacter();
		detectionReplies.get(0).onSuccess(answer);
		flushEdt();
		flushEdt(); // The partition check queues the resume after the detection callback.
		SwingUtilities.invokeAndWait(() -> assertTrue(panel.isTradeVisible()));
		return answer;
	}

	ConfigManager connectSidebar() throws Exception
	{
		ConfigManager settings = configFrom(temp.newFile("settings.properties"));
		settings.setConfiguration(QfaConfig.GROUP, "tradeHorizonTier", TradeHorizonTier.M30);
		initializeSidebar(settings);
		connectWithDetection();
		return settings;
	}

	void answerTradeAndStats() throws Exception
	{
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flipReplies.remove(0).onSuccess(new Gson().fromJson(flipsJson(), FlipStats.class));
		flushEdt();
	}

	void refreshSidebar() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Refresh").doClick(0));
		flushEdt();
		assertEquals(1, pollReplies.size());
	}

	CharacterDetection exhaustedDetection() throws IOException
	{
		Gson gson = new Gson();
		JsonObject answer = gson.toJsonTree(linkedCharacter()).getAsJsonObject();
		JsonObject character = answer.getAsJsonObject("character");
		character.getAsJsonObject("access_decision").addProperty("state", "free_exhausted");
		character.getAsJsonObject("allowance").addProperty("uses", 100);
		character.getAsJsonObject("allowance").addProperty("window_end_ms", 4_102_444_800_000L);
		return gson.fromJson(answer, CharacterDetection.class);
	}

	RecommendationSet exhaustedList() throws IOException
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

	void sellGuidanceOvertakesDetection() throws Exception
	{
		connectSidebar();
		pollReplies.remove(0).onSuccess(new Gson().fromJson(recommendationsJson(), RecommendationSet.class));
		flushEdt();
		callOnEdt("refreshCharacter");
		askForAdvice();
		pollReplies.remove(0).onSuccess(exhaustedList());
		assertTrue(sidebarLabels().contains("7 gp"));
	}

	PersonalQuote waterRuneSale() throws IOException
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

	void pressSkipHotkey() throws Exception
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

	boolean waterRuneSkipVisible() throws Exception
	{
		FutureTask<Boolean> check = new FutureTask<>(() ->
			SidebarFixture.skipVisibleFor(panel.getWrappedPanel(), "Water rune"));
		SwingUtilities.invokeAndWait(check);
		return check.get();
	}

	void checkFullControls() throws Exception
	{
		assertFalse("no control for the hidden buy", waterRuneSkipVisible());
		SwingUtilities.invokeAndWait(() -> SidebarFixture.button(panel.getWrappedPanel(), "Refresh"));
		pressSkipHotkey();
		assertEquals("the hotkey cannot skip a hidden buy", 0, count("decision"));
	}

	void changeToFreeMembership() throws Exception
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

	RecommendationSet openUnlistedItem() throws Exception
	{
		connectSidebar();
		RecommendationSet populated = new Gson().fromJson(recommendationsJson(), RecommendationSet.class);
		pollReplies.remove(0).onSuccess(populated);
		flushEdt();
		OfferSetup.view(plugin, 561);
		flushEdt();
		return populated;
	}

	PersonalQuote natureRuneQuote(int quantity) throws IOException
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

	void useQuoteClock() throws Exception
	{
		Field clock = PersonalQuotes.class.getDeclaredField("clock");
		clock.setAccessible(true);
		clock.set(get("personalQuotes"), h.clock);
	}

	QuoteCache openPricedNatureRune() throws Exception
	{
		useQuoteClock();
		openUnlistedItem();
		quoteReplies.remove(0).onSuccess(natureRuneQuote(12_000));
		flushEdt();
		return (QuoteCache) get("quoteCache");
	}

	void coinsChanged(int coins) throws Exception
	{
		publishCoins(coins);
		flushEdt();
	}

	void publishCoins(int coins)
	{
		ItemContainer inventory = (ItemContainer) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { ItemContainer.class }, (proxy, method, args) ->
				"count".equals(method.getName()) ? coins : defaultFor(method.getReturnType()));
		plugin.onItemContainerChanged(new ItemContainerChanged(InventoryID.INV, inventory));
	}

	boolean promptInstructionsVisible() throws Exception
	{
		FutureTask<Boolean> check = new FutureTask<>(() ->
			SidebarFixture.promptInstructionsVisible(panel.getWrappedPanel()));
		SwingUtilities.invokeAndWait(check);
		return check.get();
	}

	List<String> sidebarLabels() throws Exception
	{
		FutureTask<List<String>> snapshot = new FutureTask<>(() -> SidebarFixture.labels(panel.getWrappedPanel()));
		SwingUtilities.invokeAndWait(snapshot);
		return snapshot.get();
	}

	static CharacterDetection replacementOf(CharacterDetection answer)
	{
		Gson gson = new Gson();
		return gson.fromJson(gson.toJson(answer)
			.replace(answer.character().characterId(), CHARACTER_B.characterId()), CharacterDetection.class);
	}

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
	void connectAccount(int user, String name, String device) throws Exception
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
	void switchAccount(int user, String name, String device) throws Exception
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
	void feedViews() throws Exception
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
	void switchCharacter(DetectedCharacter character, long hash) throws Exception
	{
		gameLogout();
		api.setDetectedCharacter(character);
		logIn(hash);
		deliverEmptySlots();
	}

	void runClientChecks()
	{
		List<Runnable> ready = new ArrayList<>();
		clientChecks.drainTo(ready);
		for (Runnable task : ready) task.run();
	}

	void gameLogout() throws Exception
	{
		fire(GameState.LOGIN_SCREEN);
	}

	void logIn(long hash) throws Exception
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

	void fire(GameState state) throws Exception
	{
		gameState.set(state);
		GameStateChanged event = new GameStateChanged();
		event.setGameState(state);
		plugin.onGameStateChanged(event);
		tracker.onGameStateChanged(event);
		flushEdt();
	}

	void deliverEmptySlots() throws Exception
	{
		for (int slot = 0; slot < 8; slot++)
		{
			offerArrives(slot, GrandExchangeOfferState.EMPTY, 0);
		}
	}

	void offerArrives(int slot, GrandExchangeOfferState state, int item) throws Exception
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

	void askForAdvice() throws Exception
	{
		callOnEdt("fetchRecommendations");
		flushEdt();
	}

	/** A shortlist on screen, and Stats with a ledger, as a played session would have. */
	void pinARecommendationAndALedger() throws Exception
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

	long generation() throws Exception
	{
		Method method = get("session").getClass().getDeclaredMethod("generation");
		method.setAccessible(true);
		return (Long) method.invoke(get("session"));
	}

	int pinnedItemId() throws Exception
	{
		Method method = get("session").getClass().getDeclaredMethod("pinnedItemId");
		method.setAccessible(true);
		return (Integer) method.invoke(get("session"));
	}

	int count(String kind)
	{
		synchronized (asked)
		{
			return (int) asked.stream().filter(kind::equals).count();
		}
	}

	long portfolioProfit() throws Exception
	{
		return ((PersonalPortfolio) get("personalPortfolio")).ledger().slice(0).profit;
	}

	/** Every file under {@code root}, by relative path, with its content: the store as it stands on disk. */
	static Map<String, String> storeContents(Path root) throws IOException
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

	static void flushEdt() throws Exception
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

	static GrandExchangeOffer geOffer(GrandExchangeOfferState state, int itemId)
	{
		return (GrandExchangeOffer) Proxy.newProxyInstance(CharacterHarness.class.getClassLoader(),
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

	static String recommendationsJson()
	{
		return "{\"user_id\":\"u-1\",\"recommendation_id\":42,\"score_generated_at_ms\":1787273002000,"
			+ "\"requested_at_ms\":1787273010123,\"horizon_minutes\":30,\"items\":["
			+ "{\"item_id\":555,\"name\":\"Water rune\",\"buy\":4,\"sell\":7,\"qty\":12000,\"net_unit\":2.5,"
			+ "\"e_profit\":29500.5,\"score\":1250.75,\"slot_hours\":2.2,\"expected_bought\":11200,\"expected_sold\":10300,\"insta_buy\":6,\"insta_sell\":4,\"last_buy_price\":4,"
			+ "\"last_sell_price\":7,\"full_qty\":20000,\"remaining_buy_limit\":12000}],"
			+ "\"remaining_gold\":904000,\"remaining_slots\":1,\"open_offers\":4}";
	}

	/** Two lots (sold at 1000 ms for 50 and at 3000 ms for 100): 150 profit in all. */
	static String flipsJson()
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

	void callOnEdt(String name) throws Exception
	{
		FutureTask<Void> task = new FutureTask<>(() -> {
			call(name);
			return null;
		});
		SwingUtilities.invokeAndWait(task);
		task.get();
	}

	void call(String name) throws Exception
	{
		Method method = QfaPlugin.class.getDeclaredMethod(name);
		method.setAccessible(true);
		method.invoke(plugin);
	}

	Object get(String name) throws Exception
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
	void readGold() throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField("gameSession");
		field.setAccessible(true);
		((AtomicReference<GameSession>) field.get(plugin)).updateAndGet(GameSession::goldRead);
	}

	@SuppressWarnings("unchecked")
	GameSession gameSession() throws Exception
	{
		return ((AtomicReference<GameSession>) get("gameSession")).get();
	}

	void set(String name, Object value) throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField(name);
		field.setAccessible(true);
		field.set(plugin, value);
	}
}
