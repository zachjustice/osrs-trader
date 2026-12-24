package com.qualityflippingalgorithm.auth;

import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.GameSession;
import com.qualityflippingalgorithm.api.ActiveOffer;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.PluginCredential;
import com.qualityflippingalgorithm.api.RecommendationPoll;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.fill.GeSearchSuggestion;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.offers.OfferObservation;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.awt.Component;
import java.awt.Container;
import java.io.IOException;
import java.io.InputStream;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Collection;
import java.util.EnumSet;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import java.util.concurrent.Executors;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.SwingUtilities;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.Player;
import net.runelite.api.WorldType;
import net.runelite.api.events.FocusChanged;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.callback.ClientThread;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * The plugin's first Character detection, end to end through the real
 * {@link QfaPlugin} wiring and Sidebar: the real Plugin session and
 * {@code FlipApiClient} against {@link SessionHarness}'s scripted server, with
 * the game client a stand-in whose login, world, account hash and name the
 * test sets. Only the advice and Portfolio calls are silenced.
 */
public class CharacterDetectionLoginTest
{
	private static final String DETECT = "/api/character-detections";
	private static final long HASH = 7364519283746501928L;
	/** The pending connection character-detection-response-confirmation.json names. */
	private static final String CONNECTION_HANDLE = "BwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyAhIiMkJSY";

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private QfaPlugin plugin;
	private QfaPanel panel;
	private OfferTracker tracker;
	private ScheduledExecutorService sessionExecutor;
	private ScheduledExecutorService evidenceExecutor;
	private int fed;

	private final AtomicLong accountHash = new AtomicLong(HASH);
	private final AtomicReference<GameState> gameState = new AtomicReference<>(GameState.LOGIN_SCREEN);
	private final AtomicReference<EnumSet<WorldType>> worldTypes = new AtomicReference<>(EnumSet.of(WorldType.MEMBERS));
	private final AtomicReference<String> name = new AtomicReference<>("Zezima");
	private final AtomicInteger polls = new AtomicInteger();
	private final AtomicInteger membershipDays = new AtomicInteger(14);

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		h.server.byDefault(DETECT, new Reply(200, fixture("character-detection-response.json")));
		sessionExecutor = Executors.newSingleThreadScheduledExecutor();
		evidenceExecutor = Executors.newSingleThreadScheduledExecutor();

		Player player = (Player) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] { Player.class },
			(proxy, method, args) -> "getName".equals(method.getName()) ? name.get() : defaultFor(method.getReturnType()));
		GrandExchangeOffer empty = (GrandExchangeOffer) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { GrandExchangeOffer.class }, (proxy, method, args) ->
				"getState".equals(method.getName()) ? GrandExchangeOfferState.EMPTY : defaultFor(method.getReturnType()));
		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		java.util.Arrays.fill(offers, empty);
		Client client = (Client) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] { Client.class },
			(proxy, method, args) -> {
				switch (method.getName())
				{
					case "getGameState": return gameState.get();
					case "getAccountHash": return accountHash.get();
					case "getUsername": return "";
					case "getWorldType": return worldTypes.get();
					case "getLocalPlayer": return player;
					case "getVarpValue": return membershipDays.get();
					case "getGrandExchangeOffers": return offers;
					default: return defaultFor(method.getReturnType());
				}
			});
		QfaConfig config = (QfaConfig) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { QfaConfig.class }, (proxy, method, args) -> {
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
				runnable.run();
			}
		};
		tracker = new OfferTracker(client, null, GSON);
		tracker.configureAuthenticated(SessionHarness.pluginPath(temp.getRoot().toPath().resolve("authenticated")));
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			OfferObservation.SlotsResponse response = new OfferObservation.SlotsResponse();
			response.slots = new ArrayList<>();
			for (int slot = 0; slot < 8; slot++)
			{
				OfferObservation.SlotOccupancy occupancy = new OfferObservation.SlotOccupancy();
				occupancy.slot = slot;
				occupancy.offers = new ArrayList<>();
				response.slots.add(occupancy);
			}
			listener.onSlots(response);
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
		set("apiClient", quietApi());
		set("quoteCache", new QuoteCache(config));
		set("lastBuyPriceCache", new LastBuyPriceCache());
		set("geSearchSuggestion", new GeSearchSuggestion(client, immediate));
		set("browserLauncher", h.browser);
		call("startPersonalRecommendations");
		call("startPersonalQuotes");
		call("startPersonalPortfolio");
		call("startCharacterDetector");
		call("installSessionActions");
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
	public void aStandardLoginReportsTheCharacterAndTheCardNamesAccountDeviceAndCharacter() throws Exception
	{
		connect();
		assertEquals("Identifying Character", sidebarTitle());
		logIn();
		readGold();
		set("currentGoldCount", 1_000_000L);
		tick();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima") && polls.get() > 0);

		JsonObject body = new JsonParser().parse(h.server.requests(DETECT).get(0).body).getAsJsonObject();
		assertEquals(String.valueOf(HASH), body.get("account_hash").getAsString());
		assertEquals("standard", body.get("profile_type").getAsString());
		assertEquals("Zezima", body.get("display_name").getAsString());
		assertEquals("member", body.get("membership").getAsString());
		List<String> card = card();
		assertTrue(card.toString(), card.containsAll(List.of("Op Alpha", SessionHarness.DEVICE_A.substring(0, 8),
			"Character", "Zezima")));

		tick();
		hop();
		tick();
		settleFor(Duration.ofMillis(200));
		assertEquals("the world hop resolves this window again", 2,
			h.server.requests(DETECT).size());
	}

	@Test
	public void membershipSignalChangeRepeatsDetectionInOneGameSession() throws Exception
	{
		connect();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);
		membershipDays.set(0);
		worldTypes.set(EnumSet.noneOf(WorldType.class));
		for (int i = 0; i < 5; i++)
		{
			tick();
		}
		h.untilRequested(DETECT, 2);
		JsonObject second = new JsonParser().parse(h.server.requests(DETECT).get(1).body).getAsJsonObject();
		assertEquals("f2p", second.get("membership").getAsString());
	}

	@Test
	public void memberHopWaitsThroughTransientZeroBeforeDetectionAndAdvice() throws Exception
	{
		connect();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);
		assertEquals(8, getFrom(plugin, "clientFreeSlots"));

		hop();
		membershipDays.set(0);
		for (int i = 0; i < 3; i++)
		{
			tick();
			assertEquals("detection must keep the paid Character", 1, h.server.requests(DETECT).size());
			assertEquals("advice must wait for membership", null, getFrom(plugin, "clientFreeSlots"));
		}
		membershipDays.set(14);
		tick();
		assertEquals(8, getFrom(plugin, "clientFreeSlots"));
		settleFor(Duration.ofMillis(100));
		h.untilRequested(DETECT, 2);
		JsonObject afterHop = new JsonParser().parse(h.server.requests(DETECT).get(1).body).getAsJsonObject();
		assertEquals("the hop did not report transient F2P", "member", afterHop.get("membership").getAsString());
	}

	@Test
	public void memberOnFreeWorldKeepsEightUsableSlots() throws Exception
	{
		worldTypes.set(EnumSet.noneOf(WorldType.class));
		connect();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);

		assertEquals("member", new JsonParser().parse(h.server.requests(DETECT).get(0).body)
			.getAsJsonObject().get("membership").getAsString());
		assertEquals("a member keeps their GE capacity on a free world", 8,
			getFrom(plugin, "clientFreeSlots"));
	}

	@Test
	public void aRegionLoadKeepsLiveContext() throws Exception
	{
		connect();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);
		assertEquals(8, getFrom(plugin, "clientFreeSlots"));
		long revision = ((AtomicLong) getFrom(plugin, "personalContextRevision")).get();

		fire(GameState.LOADING);
		fire(GameState.LOGGED_IN);
		tick();
		assertEquals(8, getFrom(plugin, "clientFreeSlots"));
		assertEquals("a region load must not restart advice", revision,
			((AtomicLong) getFrom(plugin, "personalContextRevision")).get());
	}

	@Test
	public void aConnectionLossReidentifiesWithoutStartingANewStatsSession() throws Exception
	{
		connect();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima"));
		long sessionStart = (long) getFrom(plugin, "sessionStartMs");

		fire(GameState.CONNECTION_LOST);
		assertTrue(card().toString(), card().contains("Identifying"));
		assertFalse(tracker.isRecording());
		fire(GameState.LOGGED_IN);
		tick();
		h.untilRequested(DETECT, 2);
		awaitCard(() -> card().contains("Zezima"));
		assertEquals(sessionStart, getFrom(plugin, "sessionStartMs"));
	}

	@Test
	public void startupMidGameKeepsCheckingWorldEligibilityAfterDetection() throws Exception
	{
		startMidGame();
		connect();
		tick();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima"));

		worldTypes.set(EnumSet.of(WorldType.DEADMAN, WorldType.MEMBERS));
		tick();
		assertTrue(card().toString(), card().contains("Unsupported mode"));
		assertFalse(tracker.isRecording());
		worldTypes.set(EnumSet.of(WorldType.MEMBERS));
		tick();
		h.untilRequested(DETECT, 2);
	}

	@Test
	public void unsupportedModeCallbacksAreDiscardedOnReturn() throws Exception
	{
		connect();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima"));

		worldTypes.set(EnumSet.of(WorldType.DEADMAN, WorldType.MEMBERS));
		tick();
		assertFalse(tracker.isRecording());
		GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
		event.setSlot(0);
		event.setOffer((GrandExchangeOffer) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { GrandExchangeOffer.class }, (proxy, method, args) ->
				"getState".equals(method.getName()) ? GrandExchangeOfferState.BUYING : defaultFor(method.getReturnType())));
		tracker.onGrandExchangeOfferChanged(event);
		assertTrue(((GrandExchangeOffer[]) getFrom(tracker, "liveSlots"))[0] != null);

		worldTypes.set(EnumSet.of(WorldType.MEMBERS));
		tick();
		assertNull("the unsupported callback cannot enter the next reconciliation",
			((GrandExchangeOffer[]) getFrom(tracker, "liveSlots"))[0]);
		h.untilRequested(DETECT, 2);
	}

	@Test
	public void startupMidGameKeepsCheckingAccountHashAfterDetection() throws Exception
	{
		startMidGame();
		connect();
		tick();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima"));

		accountHash.set(HASH + 1);
		tick();
		assertFalse(tracker.isRecording());
		tick();
		h.untilRequested(DETECT, 2);
		JsonObject second = new JsonParser().parse(h.server.requests(DETECT).get(1).body).getAsJsonObject();
		assertEquals(HASH + 1, second.get("account_hash").getAsLong());
	}

	@Test
	public void startupMidGameReidentifiesAfterWorldHop() throws Exception
	{
		startMidGame();
		connect();
		tick();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima"));

		fire(GameState.HOPPING);
		assertFalse("the old world's recording ends before reidentification", tracker.isRecording());
		fire(GameState.LOADING);
		fire(GameState.LOGGED_IN);
		tick();
		h.untilRequested(DETECT, 2);
		awaitCard(() -> card().contains("Zezima"));
	}

	@Test
	public void detectionWaitsForTheMembershipSignal() throws Exception
	{
		membershipDays.set(-1);
		connect();
		logIn();
		tick();
		settleFor(Duration.ofMillis(100));
		assertEquals(0, h.server.requests(DETECT).size());

		membershipDays.set(14);
		tick();
		h.untilRequested(DETECT, 1);
	}

	@Test
	public void aLoginBeforeConnectIsReportedOnceTheAccountConnects() throws Exception
	{
		logIn();
		tick();
		settleFor(Duration.ofMillis(100));
		assertEquals(0, h.server.requests(DETECT).size());

		connect();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima"));
	}

	@Test
	public void aFreeWorldLoginWaitsForTheNameThenReportsWithoutOne() throws Exception
	{
		worldTypes.set(EnumSet.noneOf(WorldType.class));
		name.set(null);
		connect();
		logIn();
		for (int i = 1; i < QfaPlugin.CHARACTER_NAME_WAIT_TICKS; i++)
		{
			tick();
		}
		settleFor(Duration.ofMillis(100));
		assertEquals("the name may still load", 0, h.server.requests(DETECT).size());

		tick();
		h.untilRequested(DETECT, 1);
		JsonObject body = new JsonParser().parse(h.server.requests(DETECT).get(0).body).getAsJsonObject();
		assertTrue(body.get("display_name").isJsonNull());
		assertEquals("a free world does not overwrite the game signal", "member", body.get("membership").getAsString());
	}

	@Test
	public void anAccountHashWithoutAValidatedLoginReportsNothing() throws Exception
	{
		connect();
		// The client keeps a hash on the login screen; that is not a Game session.
		for (int i = 0; i < 2 * QfaPlugin.CHARACTER_NAME_WAIT_TICKS; i++)
		{
			tick();
		}
		// Nor is arriving in the game from a hop.
		fire(GameState.HOPPING);
		fire(GameState.LOGGED_IN);
		tick();
		settleFor(Duration.ofMillis(200));
		assertEquals(0, h.server.requests(DETECT).size());
		assertTrue(card().toString(), card().contains("Identifying"));
	}

	@Test
	public void anUnsupportedProfileOrAMissingHashReportsNothing() throws Exception
	{
		connect();
		for (EnumSet<WorldType> unsupported : List.of(EnumSet.of(WorldType.SEASONAL),
			EnumSet.of(WorldType.DEADMAN, WorldType.MEMBERS), EnumSet.of(WorldType.BETA_WORLD),
			EnumSet.of(WorldType.TOURNAMENT_WORLD, WorldType.MEMBERS), EnumSet.of(WorldType.NOSAVE_MODE)))
		{
			worldTypes.set(unsupported);
			logIn();
			tick();
			assertTrue(card().toString(), card().contains("Unsupported mode"));
			fire(GameState.LOGIN_SCREEN);
		}
		worldTypes.set(EnumSet.of(WorldType.MEMBERS));
		accountHash.set(-1);
		logIn();
		tick();
		settleFor(Duration.ofMillis(200));
		assertEquals(0, h.server.requests(DETECT).size());
		assertTrue(card().toString(), card().contains("Identifying"));
	}

	@Test
	public void enteringUnsupportedModeRetiresOnlyThisWindowsGameContext() throws Exception
	{
		connect();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);
		worldTypes.set(EnumSet.of(WorldType.DEADMAN, WorldType.MEMBERS));
		tick();
		assertEquals(Phase.CONNECTED, h.session.view().phase());
		assertTrue(card().toString(), card().contains("Unsupported mode"));
		assertEquals("Unsupported game mode", sidebarTitle());
		assertFalse(tracker.isRecording());
		assertEquals(1, h.server.requests(DETECT).size());

		worldTypes.set(EnumSet.of(WorldType.MEMBERS));
		tick();
		h.untilRequested(DETECT, 2);
		assertEquals("the ordinary Character is resolved again", HASH,
			new JsonParser().parse(h.server.requests(DETECT).get(1).body)
				.getAsJsonObject().get("account_hash").getAsLong());
	}

	@Test
	public void aDetectionHeldByTheServerCannotRestoreTheLoggedOutCharacter() throws Exception
	{
		Reply slow = new Reply(200, fixture("character-detection-response.json"));
		slow.hold = new CountDownLatch(1);
		h.server.script(DETECT, slow);
		try
		{
			connect();
			logIn();
			tick();
			h.untilRequested(DETECT, 1);
			fire(GameState.LOGIN_SCREEN);
			assertEquals(Phase.CONNECTED, h.session.view().phase());
			assertTrue(card().toString(), card().contains("Identifying"));
		}
		finally
		{
			slow.hold.countDown();
		}
		settleFor(Duration.ofMillis(100));
		assertTrue(card().toString(), card().contains("Identifying"));
		assertFalse(tracker.isRecording());
	}

	@Test
	public void aLaterCharacterIsToldConfirmationIsNeededAndAGameLogoutClearsIt() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		connect();
		logIn();
		tick();
		awaitCard(() -> card().contains("Not linked"));
		assertTrue(card().toString(), card().stream().anyMatch(text -> text.contains("Confirm this character on the website")));
		assertEquals("Confirm Character", sidebarTitle());

		fire(GameState.LOGIN_SCREEN);
		awaitCard(() -> card().contains("Identifying"));
		assertTrue("the Account and device stay", card().contains("Op Alpha"));
	}

	@Test
	public void inactiveAndCooldownCharactersExplainWhyAdviceIsUnavailable() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")));
		connect();
		logIn();
		tick();
		awaitCard(() -> card().contains("Unnamed character"));
		assertEquals("Upgrade to use this character", sidebarTitle());
		assertTrue(card().toString(), card().stream().anyMatch(text -> text.contains("Your one character slot is in use.")));

		fire(GameState.LOGIN_SCREEN);
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-cooldown.json")));
		logIn();
		tick();
		awaitCard(() -> card().contains("Alt Operator"));
		assertEquals("Slot in cooldown", sidebarTitle());
		assertTrue(card().toString(), card().stream().anyMatch(text -> text.contains("This slot can be reassigned on")));
	}

	/**
	 * The reported sequence (#363): the main Character, then a second one the
	 * Account has not linked, confirmed and made Primary on the website. Each
	 * website change reaches the card when RuneLite regains focus, with no
	 * new login or restart, and Primary alone never reads as access.
	 */
	@Test
	public void websiteChangesForASecondCharacterShowOnReturnWithoutARestart() throws Exception
	{
		connect();
		logIn();
		tick();
		awaitCard(() -> card().contains("Zezima"));

		fire(GameState.LOGIN_SCREEN);
		accountHash.set(HASH + 1);
		name.set("Alt");
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		logIn();
		readGold();
		set("currentGoldCount", 1_000_000L);
		tick();
		awaitCard(() -> card().contains("Not linked") && buttons().contains("Check character"));
		assertEquals("Confirm Character", sidebarTitle());
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		focus(true);
		h.untilRequested(DETECT, 3);
		settleFor(Duration.ofMillis(100));
		assertEquals("a page that still needs the website asks once per return", 3, h.server.requests(DETECT).size());
		assertTrue(card().toString(), card().contains("Not linked"));

		// Confirmed on the website: linked, but the main Character holds the only slot.
		press("Confirm on website");
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")));
		focus(false);
		focus(true);
		h.untilRequested(DETECT, 4);
		awaitCard(() -> card().contains("Unnamed character"));
		assertEquals("Upgrade to use this character", sidebarTitle());

		// Made Primary on the website: still no slot, and the card says so.
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")
			.replace("\"is_primary\": false", "\"is_primary\": true")));
		press("Check character");
		h.untilRequested(DETECT, 5);
		settleFor(Duration.ofMillis(100));
		assertEquals("Upgrade to use this character", sidebarTitle());
		assertTrue(card().toString(), card().stream()
			.anyMatch(text -> text.contains("Making it your Primary character does not assign it.")));

		// Assigned the free slot on the website: advice returns on the next return.
		int previousPolls = polls.get();
		h.server.byDefault(DETECT, new Reply(200, assignedAlt()));
		focus(true);
		h.untilRequested(DETECT, 6);
		awaitCard(() -> !buttons().contains("Check character") && polls.get() > previousPolls);
		assertTrue(tracker.isRecording());

		focus(false);
		focus(true);
		settleFor(Duration.ofMillis(100));
		assertEquals("usable access asks nothing on return", 6, h.server.requests(DETECT).size());
	}

	@Test
	public void activeCharacterRetriesWebsiteRefreshOnNextReturnAfterFailure() throws Exception
	{
		connect();
		logIn();
		tick();
		awaitCard(() -> card().contains("Zezima"));
		Method open = QfaPlugin.class.getDeclaredMethod("openOnServer", PluginSession.class, String.class);
		open.setAccessible(true);
		SwingUtilities.invokeAndWait(() -> {
			try { open.invoke(plugin, h.session, "/account"); }
			catch (ReflectiveOperationException e) { throw new AssertionError(e); }
		});
		h.server.script(DETECT, new Reply(400, "{}"));
		focus(true);
		h.untilRequested(DETECT, 2);
		settleFor(Duration.ofMillis(200));
		assertTrue(card().toString(), card().contains("Zezima"));
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")));
		focus(false);
		focus(true);
		h.untilRequested(DETECT, 3);
		awaitCard(() -> card().contains("Unnamed character"));
	}

	@Test
	public void aLateRefreshForThePreviousCharacterNeverReturnsAfterASwitch() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")));
		connect();
		logIn();
		tick();
		awaitCard(() -> card().contains("Unnamed character"));

		Reply held = new Reply(200, fixture("character-detection-response-inactive.json"));
		held.hold = new CountDownLatch(1);
		h.server.script(DETECT, held);
		try
		{
			focus(true);
			h.untilRequested(DETECT, 2);
			fire(GameState.LOGIN_SCREEN);
			accountHash.set(HASH + 1);
			h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
			logIn();
			tick();
			awaitCard(() -> card().contains("Not linked"));
		}
		finally
		{
			held.hold.countDown();
		}
		settleFor(Duration.ofMillis(300));
		assertTrue(card().toString(), card().contains("Not linked"));
		assertEquals("Confirm Character", sidebarTitle());
	}

	@Test
	public void theConfirmationWebsiteActionOpensThatCharactersConfirmationOnTheConnectedOrigin() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		connect();
		logIn();
		tick();
		awaitCard(() -> card().contains("Not linked") && buttons().contains("Confirm on website"));
		int opened = h.browser.opened.size();

		press("Confirm on website");
		assertEquals("one press opens one page", opened + 1, h.browser.opened.size());
		assertEquals(h.origin() + "/characters/confirm?connection=" + CONNECTION_HANDLE,
			h.browser.opened.get(opened));

		// The page keeps naming the detected Character; a new login replaces the action.
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response.json")));
		fire(GameState.LOGIN_SCREEN);
		accountHash.set(HASH + 1);
		logIn();
		tick();
		awaitCard(() -> card().contains("Zezima"));
		assertFalse("usable access offers no website action", buttons().contains("Confirm on website"));
		assertEquals("nothing else was opened", opened + 1, h.browser.opened.size());
	}

	@Test
	public void detectionLeavesTheSavedConnectionAndLinkedDeviceAsTheyWere() throws Exception
	{
		connect();
		Map<String, String> before = files(temp.getRoot().toPath());
		SessionView connected = h.session.view();
		logIn();
		tick();
		h.untilRequested(DETECT, 1);
		awaitCard(() -> card().contains("Zezima"));

		Map<String, String> after = files(temp.getRoot().toPath());
		after.keySet().removeIf(path -> path.startsWith("authenticated"));
		before.keySet().removeIf(path -> path.startsWith("authenticated"));
		assertEquals("the credential, device hint and saved connection are untouched", before, after);
		for (Map.Entry<String, String> file : files(temp.getRoot().toPath()).entrySet())
		{
			assertFalse("no file holds the account hash", file.getValue().contains(String.valueOf(HASH)));
			// Recorded evidence keeps the Character it was recorded for; nothing
			// about the connection names a current one.
			assertTrue("no connection file holds a current Character", file.getKey().startsWith("authenticated")
				|| !file.getValue().contains("3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93"));
		}
		assertEquals(connected.accountId(), h.session.view().accountId());
		assertEquals(connected.deviceId(), h.session.view().deviceId());
	}

	@Test
	public void anotherAccountNeverSeesThePreviousAccountsCharacterOnItsCard() throws Exception
	{
		connect();
		logIn();
		tick();
		awaitCard(() -> card().contains("Zezima"));
		SessionView other = SessionViews.bound(Phase.CONNECTED, "Other",
			PluginIdentity.AccountStatus.ACTIVE, SessionHarness.DEVICE_B, null);
		Method onView = QfaPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
		onView.setAccessible(true);
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				onView.invoke(plugin, other);
			}
			catch (ReflectiveOperationException e)
			{
				throw new AssertionError(e);
			}
		});
		assertTrue(card().toString(), card().contains("Other"));
		assertFalse(card().toString(), card().contains("Zezima"));
	}

	// --- helpers --------------------------------------------------------------

	private void connect() throws Exception
	{
		h.connectAndApprove(Phase.CONNECTED);
		feedViews();
	}

	private void logIn() throws Exception
	{
		fire(GameState.LOGGING_IN);
		fire(GameState.LOGGED_IN);
	}

	private void hop() throws Exception
	{
		fire(GameState.HOPPING);
		fire(GameState.LOADING);
		fire(GameState.LOGGED_IN);
	}

	private void startMidGame() throws Exception
	{
		gameState.set(GameState.LOGGED_IN);
		call("armCurrentGameSession");
	}

	/** The detection step of a game tick; the rest of onGameTick reads widgets this stand-in does not have. */
	private void tick() throws Exception
	{
		call("settleMembershipSignal");
		call("refreshClientGeState");
		call("detectCharacterIfPending");
		flushEdt();
	}

	/** RuneLite's window gains or loses focus, as when the operator returns from the Browser. */
	private void focus(boolean focused) throws Exception
	{
		FocusChanged event = new FocusChanged();
		event.setFocused(focused);
		plugin.onFocusChanged(event);
		flushEdt();
	}

	/** The inactive fixture's Character once the website assigns it the free slot and makes it Primary. */
	private static String assignedAlt() throws IOException
	{
		return fixture("character-detection-response-inactive.json")
			.replace("\"outcome\": \"inactive\"", "\"outcome\": \"assigned\"")
			.replace("\"is_primary\": false", "\"is_primary\": true")
			.replace("\"access\": \"no_capacity\"", "\"access\": \"active\"")
			.replace("\"slot_kind\": null", "\"slot_kind\": \"free\"")
			.replace("\"state\": \"inactive\"", "\"state\": \"free\"")
			.replace("\"reason\": \"no_capacity\"", "\"reason\": null")
			.replace("\"website_path\": \"/account\"", "\"website_path\": null");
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

	private void feedViews() throws Exception
	{
		Method onSessionView = QfaPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
		onSessionView.setAccessible(true);
		h.settle();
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
		}
		flushEdt();
	}

	/** The visible text of the Sidebar's connection card. */
	private List<String> card() throws Exception
	{
		List<String> texts = new ArrayList<>();
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				collect((Container) getFrom(panel, "connectionCard"), texts);
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		});
		return texts;
	}

	/** The labels of the connection card's visible buttons. */
	private List<String> buttons() throws Exception
	{
		List<String> labels = new ArrayList<>();
		for (JButton button : cardButtons())
		{
			labels.add(button.getText());
		}
		return labels;
	}

	/** Presses the connection card's button labelled {@code label}, as the operator would. */
	private void press(String label) throws Exception
	{
		for (JButton button : cardButtons())
		{
			if (button.getText().equals(label))
			{
				SwingUtilities.invokeAndWait(button::doClick);
				return;
			}
		}
		throw new AssertionError("no " + label + " button: " + buttons());
	}

	private List<JButton> cardButtons() throws Exception
	{
		List<JButton> found = new ArrayList<>();
		SwingUtilities.invokeAndWait(() -> {
			try
			{
				collectButtons((Container) getFrom(panel, "connectionCard"), found);
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		});
		return found;
	}

	private static void collectButtons(Container container, List<JButton> out)
	{
		for (Component child : container.getComponents())
		{
			if (!child.isVisible())
			{
				continue;
			}
			if (child instanceof JButton)
			{
				out.add((JButton) child);
			}
			else if (child instanceof Container)
			{
				collectButtons((Container) child, out);
			}
		}
	}

	private static void collect(Container container, List<String> out)
	{
		for (Component child : container.getComponents())
		{
			if (!child.isVisible())
			{
				continue;
			}
			if (child instanceof JLabel)
			{
				out.add(((JLabel) child).getText().replaceAll("<[^>]*>", "").trim());
			}
			else if (child instanceof Container)
			{
				collect((Container) child, out);
			}
		}
	}

	private void awaitCard(BooleanSupplierWithException done) throws Exception
	{
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		while (true)
		{
			h.settle();
			feedViews();
			flushEdt();
			if (done.get())
			{
				return;
			}
			if (System.nanoTime() > giveUp)
			{
				throw new AssertionError("the card never matched: " + card());
			}
			h.work.runNext(Duration.ofMillis(10));
		}
	}

	private interface BooleanSupplierWithException
	{
		boolean get() throws Exception;
	}

	private void settleFor(Duration duration) throws Exception
	{
		long until = System.nanoTime() + duration.toNanos();
		while (System.nanoTime() < until)
		{
			h.work.runNext(Duration.ofMillis(10));
			h.settle();
			feedViews();
		}
	}

	/** The real transport for detection; the advice and Portfolio calls answer nothing. */
	private FlipApiClient quietApi()
	{
		return new FlipApiClient(h.http, new Gson())
		{
			@Override
			public void fetchRecommendations(PluginCredential credential, RecommendationPoll poll,
				RecommendationSetCallback callback)
			{
				polls.incrementAndGet();
			}

			@Override
			public void fetchQuote(PluginCredential credential, int itemId, int horizonMinutes, long gold, int slots,
				Collection<ActiveOffer> activeOffers, PersonalQuoteCallback callback)
			{
			}

			@Override
			public void postDecision(PluginCredential credential, DecisionSubmission decision,
				DecisionAckCallback callback)
			{
			}

			@Override
			public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
			{
			}

			@Override
			public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
			{
			}

			@Override
			public void fetchSlots(PluginCredential credential, SlotsCallback callback)
			{
			}
		};
	}

	private static Map<String, String> files(Path root) throws IOException
	{
		Map<String, String> out = new TreeMap<>();
		try (Stream<Path> walk = Files.walk(root))
		{
			for (Path path : walk.filter(Files::isRegularFile).collect(Collectors.toList()))
			{
				out.put(root.relativize(path).toString(), Files.readString(path));
			}
		}
		return out;
	}

	private static String fixture(String name) throws IOException
	{
		try (InputStream in = CharacterDetectionLoginTest.class.getResourceAsStream("/contract/" + name))
		{
			return new String(in.readAllBytes(), StandardCharsets.UTF_8);
		}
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

	private void call(String method) throws Exception
	{
		Method m = QfaPlugin.class.getDeclaredMethod(method);
		m.setAccessible(true);
		m.invoke(plugin);
	}

	/** The game's first inventory read: the coins are known. */
	@SuppressWarnings("unchecked")
	private void readGold() throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField("gameSession");
		field.setAccessible(true);
		((AtomicReference<GameSession>) field.get(plugin)).updateAndGet(GameSession::goldRead);
	}

	private void set(String name, Object value) throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField(name);
		field.setAccessible(true);
		field.set(plugin, value);
	}

	private String sidebarTitle() throws Exception
	{
		flushEdt();
		return ((JLabel) getFrom(panel, "messageTitle")).getText();
	}

	private static Object getFrom(Object target, String name) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		return field.get(target);
	}
}
