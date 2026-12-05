package com.flipcopilot.auth;

import static com.flipcopilot.auth.SessionHarness.DEVICE_B;
import static com.flipcopilot.auth.SessionHarness.me;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.FlipCopilotConfig;
import com.flipcopilot.FlipCopilotPlugin;
import com.flipcopilot.api.DecisionSubmission;
import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.FlipStats;
import com.flipcopilot.api.ActiveOffer;
import com.flipcopilot.api.PluginCredential;
import com.flipcopilot.api.RecommendationPoll;
import com.flipcopilot.api.RecommendationSet;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.SessionHarness.Reply;
import com.flipcopilot.auth.SessionView.Phase;
import com.flipcopilot.fill.GeSearchSuggestion;
import com.flipcopilot.highlight.LastBuyPriceCache;
import com.flipcopilot.highlight.QuoteCache;
import com.flipcopilot.PersonalPortfolio;
import com.flipcopilot.PersonalRecommendations;
import com.flipcopilot.offers.OfferObservation;
import com.flipcopilot.offers.OfferTracker;
import com.flipcopilot.ui.FlipCopilotPanel;
import com.flipcopilot.ui.TradeHorizonTier;
import com.google.gson.Gson;
import java.io.BufferedReader;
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
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import javax.swing.SwingUtilities;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.callback.ClientThread;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Changing Character, Account or login under one installation, end to end
 * through the real {@link FlipCopilotPlugin} wiring: the real Plugin session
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
	private FlipCopilotPlugin plugin;
	private FlipCopilotPanel panel;
	private OfferTracker tracker;
	private FlipApiClient api;
	private Path root;
	private ScheduledExecutorService sessionExecutor;
	private ScheduledExecutorService evidenceExecutor;
	private int fed;

	private final AtomicLong accountHash = new AtomicLong(CHARACTER_A_HASH);
	private final AtomicReference<GameState> gameState = new AtomicReference<>(GameState.LOGGED_IN);
	private final GrandExchangeOffer[] slots = new GrandExchangeOffer[8];
	/** What the plugin asked the server, by kind, in order. */
	private final List<String> asked = Collections.synchronizedList(new ArrayList<>());
	private final List<FlipApiClient.RecommendationSetCallback> pollReplies = new ArrayList<>();
	private final List<FlipApiClient.FlipStatsCallback> flipReplies = new ArrayList<>();
	/** The tier each Recommendation poll named, across connections. */
	private final List<Integer> polledHorizons = Collections.synchronizedList(new ArrayList<>());
	/** What GET /api/preferences answers as the saved default; 0 fails the connection instead. */
	private volatile int savedDefaultMinutes = TradeHorizonTier.M30.minutes();
	private int defaultAsks;
	/** While set, GET /api/preferences waits in {@link #heldDefaults} for the test to answer it. */
	private volatile boolean holdDefaults;
	private final List<FlipApiClient.DefaultHorizonCallback> heldDefaults = new ArrayList<>();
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
					case "getWorldType": return java.util.EnumSet.of(net.runelite.api.WorldType.MEMBERS);
					case "getVarpValue": return 14;
					default: return defaultFor(method.getReturnType());
				}
			});
		FlipCopilotConfig config = (FlipCopilotConfig) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { FlipCopilotConfig.class }, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "serverOrigin": return h.origin();
					case "tradeHorizonTier": return TradeHorizonTier.M30;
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
		tracker = new OfferTracker(client, null);
		tracker.configureAuthenticated(root);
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

		panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		plugin = new FlipCopilotPlugin();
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
		set("quoteCache", new QuoteCache());
		set("lastBuyPriceCache", new LastBuyPriceCache());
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
		// The first poll follows the saved default tier's reply, one EDT hop later.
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
		long queuedGeneration = (Long) get("characterCheckGeneration");
		Method onSessionView = FlipCopilotPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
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
			((Long) get("characterCheckGeneration")).longValue());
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
		set("goldKnown", true);
		set("currentGoldCount", 1_000_000L);
		call("refreshClientGeState");
		flushEdt();
		assertTrue(tracker.isRecording());
		assertEquals("the hop reconciles this window again", readsBefore + 1, slotReads);
		assertTrue("the earlier advice remains retired", generation() > generation);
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
		Class<?> pending = Class.forName("com.flipcopilot.RecommendationSession$PendingDecision");
		java.lang.reflect.Constructor<?> make = pending.getDeclaredConstructor(int.class, int.class, int.class,
			int.class, double.class, Long.class);
		make.setAccessible(true);
		Method decide = FlipCopilotPlugin.class.getDeclaredMethod("reportDecision", pending, String.class);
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
		Method record = FlipCopilotPlugin.class.getDeclaredMethod("recordIfInGame", long.class);
		record.setAccessible(true);
		record.invoke(plugin, (Long) get("characterCheckGeneration"));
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

	// --- the Account's saved default tier --------------------------------------

	@Test
	public void anUnpickedPickerStartsOnTheAccountsSavedDefault() throws Exception
	{
		savedDefaultMinutes = TradeHorizonTier.M480.minutes();
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		askForAdvice();
		askForAdvice();

		assertEquals(TradeHorizonTier.M480, get("tradeHorizonTier"));
		assertFalse("no poll goes out under the fallback tier", polledHorizons.contains(TradeHorizonTier.M30.minutes()));
		assertEquals(480, lastPolledHorizon());
		assertEquals("the default is asked for once per Account", 1, defaultAsks);
	}

	@Test
	public void aPickedTierIsKeptOverTheSavedDefault() throws Exception
	{
		pick(TradeHorizonTier.M60);
		savedDefaultMinutes = TradeHorizonTier.M480.minutes();
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		askForAdvice();

		assertEquals(TradeHorizonTier.M60, get("tradeHorizonTier"));
		assertEquals(60, lastPolledHorizon());
		assertEquals(0, defaultAsks);
	}

	@Test
	public void aTierPickedWhileTheDefaultIsAskedForPollsOnceUnderThePick() throws Exception
	{
		holdDefaults = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		assertEquals("the default is being asked for", 1, heldDefaults.size());
		polledHorizons.clear();

		pick(TradeHorizonTier.M240);
		heldDefaults.remove(0).onSuccess(TradeHorizonTier.M480.minutes());
		flushEdt();

		assertEquals(TradeHorizonTier.M240, get("tradeHorizonTier"));
		assertEquals(Collections.singletonList(240), polledHorizons);
	}

	@Test
	public void aDefaultThatLandsAfterARenewalStillLetsTheHeldPollOut() throws Exception
	{
		holdDefaults = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		assertEquals(1, heldDefaults.size());
		polledHorizons.clear();
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feedViews();
		assertTrue("the renewed session's poll waits on the ask in flight", polledHorizons.isEmpty());

		holdDefaults = false;
		savedDefaultMinutes = TradeHorizonTier.M480.minutes();
		heldDefaults.remove(0).onSuccess(TradeHorizonTier.M480.minutes());
		flushEdt();
		// The ask again answers at once; its reply lands on the next hop.
		flushEdt();

		assertEquals("the renewed session asks again", 2, defaultAsks);
		assertEquals(TradeHorizonTier.M480, get("tradeHorizonTier"));
		assertEquals(Collections.singletonList(480), polledHorizons);
	}

	@Test
	public void anotherAccountStartsOnItsOwnSavedDefault() throws Exception
	{
		reconnectWithSavedDefault(2, "Op Beta", DEVICE_B, TradeHorizonTier.M60.minutes());

		assertEquals(TradeHorizonTier.M60, get("tradeHorizonTier"));
		assertEquals(60, lastPolledHorizon());
		assertEquals(2, defaultAsks);
	}

	@Test
	public void aSavedDefaultTheSidebarDoesNotListFallsBackToThePluginsTier() throws Exception
	{
		reconnectWithSavedDefault(2, "Op Beta", DEVICE_B, 15);

		assertEquals("not the previous Account's default", TradeHorizonTier.M30, get("tradeHorizonTier"));
		assertEquals(30, lastPolledHorizon());
		assertEquals(2, defaultAsks);
	}

	@Test
	public void reconnectingTheSameAccountReadsItsDefaultAgain() throws Exception
	{
		reconnectWithSavedDefault(1, "Op Alpha", SessionHarness.DEVICE_A, TradeHorizonTier.M240.minutes());

		assertEquals("the default changed on the website meanwhile", TradeHorizonTier.M240, get("tradeHorizonTier"));
		assertEquals(240, lastPolledHorizon());
		assertEquals(2, defaultAsks);
	}

	@Test
	public void anUnreachableDefaultPollsUnderThePluginsTierAndIsAskedForAgain() throws Exception
	{
		savedDefaultMinutes = 0;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		assertTrue("the held poll still goes out", polledHorizons.contains(TradeHorizonTier.M30.minutes()));
		int asksAfterConnect = defaultAsks;

		savedDefaultMinutes = TradeHorizonTier.M240.minutes();
		askForAdvice();
		flushEdt();

		assertEquals(asksAfterConnect + 1, defaultAsks);
		assertEquals(TradeHorizonTier.M240, get("tradeHorizonTier"));
		assertEquals(240, lastPolledHorizon());
	}

	@Test
	public void aRateLimitedDefaultIsAskedForAgain() throws Exception
	{
		holdDefaults = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		heldDefaults.remove(0).onFailure(
			new TransportException(TransportException.Kind.RATE_LIMITED, 429, 5, "Unexpected response: 429"));
		flushEdt();
		assertTrue("the held poll still goes out", polledHorizons.contains(TradeHorizonTier.M30.minutes()));

		holdDefaults = false;
		savedDefaultMinutes = TradeHorizonTier.M240.minutes();
		askForAdvice();
		flushEdt();

		assertEquals(2, defaultAsks);
		assertEquals(TradeHorizonTier.M240, get("tradeHorizonTier"));
		assertEquals(240, lastPolledHorizon());
	}

	@Test
	public void aRefusedDefaultSettlesOnThePluginsTier() throws Exception
	{
		holdDefaults = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		heldDefaults.remove(0).onFailure(
			new TransportException(TransportException.Kind.SCOPE, 403, -1, "insufficient_scope", "Unexpected response: 403"));
		flushEdt();
		askForAdvice();

		assertEquals("a refusal is not asked again", 1, defaultAsks);
		assertEquals(TradeHorizonTier.M30, get("tradeHorizonTier"));
		assertEquals(30, lastPolledHorizon());
	}

	@Test
	public void aDefaultCancelledByAGameLogoutPollsNothingUnderTheFallbackTier() throws Exception
	{
		holdDefaults = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		FlipApiClient.DefaultHorizonCallback cancelled = heldDefaults.remove(0);
		gameLogout();
		logIn(CHARACTER_A_HASH);
		polledHorizons.clear();

		// The cancellation lands only after the next login.
		holdDefaults = false;
		savedDefaultMinutes = TradeHorizonTier.M480.minutes();
		cancelled.onFailure(new IOException("Canceled"));
		flushEdt();
		flushEdt();

		assertEquals("the new game context asks again", 2, defaultAsks);
		assertEquals(TradeHorizonTier.M480, get("tradeHorizonTier"));
		assertFalse("no poll goes out under the fallback tier", polledHorizons.contains(TradeHorizonTier.M30.minutes()));
		assertEquals(480, lastPolledHorizon());
	}

	@Test
	public void aDefaultThatLandsAfterAnAccountSwitchIsIgnored() throws Exception
	{
		holdDefaults = true;
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		FlipApiClient.DefaultHorizonCallback alphas = heldDefaults.remove(0);
		switchAccount(2, "Op Beta", DEVICE_B);
		flushEdt();
		assertEquals("Beta's default is asked for", 1, heldDefaults.size());

		alphas.onSuccess(TradeHorizonTier.M480.minutes());
		flushEdt();
		heldDefaults.remove(0).onSuccess(TradeHorizonTier.M60.minutes());
		flushEdt();

		assertEquals(TradeHorizonTier.M60, get("tradeHorizonTier"));
		assertFalse("nothing polls under Alpha's default", polledHorizons.contains(480));
		assertEquals(60, lastPolledHorizon());
	}

	@Test
	public void theDefaultIsNotAskedForUntilPersonalRequestsAreAllowed() throws Exception
	{
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		gameLogout();
		savedDefaultMinutes = TradeHorizonTier.M240.minutes();
		switchAccount(2, "Op Beta", DEVICE_B);
		flushEdt();
		askForAdvice();
		assertEquals("nothing is asked from the login screen", 1, defaultAsks);

		logIn(CHARACTER_A_HASH);
		askForAdvice();

		assertEquals(2, defaultAsks);
		assertEquals(TradeHorizonTier.M240, get("tradeHorizonTier"));
		assertEquals(240, lastPolledHorizon());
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
			public void fetchRecommendations(PluginCredential credential, RecommendationPoll poll,
				RecommendationSetCallback callback)
			{
				asked.add("recommendations");
				polledHorizons.add(poll.request().horizonMinutes());
				pollReplies.add(callback);
			}

			@Override
			public void fetchQuote(PluginCredential credential, int itemId, int horizonMinutes, long gold, int slots,
				Collection<ActiveOffer> activeOffers, PersonalQuoteCallback callback)
			{
				asked.add("quote");
			}

			@Override
			public void fetchDefaultHorizon(PluginCredential credential, DefaultHorizonCallback callback)
			{
				asked.add("preferences");
				defaultAsks++;
				if (holdDefaults)
				{
					heldDefaults.add(callback);
					return;
				}
				if (savedDefaultMinutes == 0)
				{
					callback.onFailure(new IOException("connection reset"));
					return;
				}
				callback.onSuccess(savedDefaultMinutes);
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
		Method onSessionView = FlipCopilotPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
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
		set("goldKnown", true);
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

	/**
	 * The Sidebar picker's choice, as selectTradeHorizonTier makes it, less the
	 * saved config value: RuneLite's ConfigManager cannot be built outside the
	 * client.
	 */
	private void pick(TradeHorizonTier tier) throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				set("tierPicked", true);
				Method show = FlipCopilotPlugin.class.getDeclaredMethod("showTier", TradeHorizonTier.class);
				show.setAccessible(true);
				show.invoke(plugin, tier);
				call("fetchRecommendations");
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		});
		flushEdt();
	}

	/**
	 * Connects Alpha, whose saved default is 480, then logs out and Connects
	 * {@code user}, whose saved default is {@code minutes}, and asks for advice.
	 */
	private void reconnectWithSavedDefault(int user, String name, String device, int minutes) throws Exception
	{
		savedDefaultMinutes = TradeHorizonTier.M480.minutes();
		connectAccount(1, "Op Alpha", SessionHarness.DEVICE_A);
		savedDefaultMinutes = minutes;
		switchAccount(user, name, device);
		flushEdt();
		askForAdvice();
	}

	/** The tier the latest Recommendation poll named. */
	private int lastPolledHorizon()
	{
		return polledHorizons.get(polledHorizons.size() - 1);
	}

	/** On the EDT, as every call site in the plugin makes it. */
	private void askForAdvice() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				call("fetchRecommendations");
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		});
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
					case "getQuantitySold": return 0;
					case "getTotalQuantity": return state == GrandExchangeOfferState.EMPTY ? 0 : 10;
					case "getPrice": return 100L;
					case "getSpent": return 0L;
					default: return null;
				}
			});
	}

	private static String recommendationsJson()
	{
		return "{\"user_id\":\"u-1\",\"recommendation_id\":42,\"score_generated_at_ms\":1787273002000,"
			+ "\"requested_at_ms\":1787273010123,\"horizon_minutes\":30,\"preferences_version\":3,\"items\":["
			+ "{\"item_id\":555,\"name\":\"Water rune\",\"buy\":4,\"sell\":7,\"qty\":12000,\"net_unit\":2.5,"
			+ "\"e_profit\":29500.5,\"score\":1250.75,\"insta_buy\":6,\"insta_sell\":4,\"last_buy_price\":4,"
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

	private void call(String name) throws Exception
	{
		Method method = FlipCopilotPlugin.class.getDeclaredMethod(name);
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

	private void set(String name, Object value) throws Exception
	{
		Field field = FlipCopilotPlugin.class.getDeclaredField(name);
		field.setAccessible(true);
		field.set(plugin, value);
	}
}
