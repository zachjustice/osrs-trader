package com.flipcopilot;

import net.runelite.api.GameState;
import net.runelite.api.ItemContainer;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.RuneLite;
import net.runelite.client.externalplugins.ExternalPluginManager;
import com.flipcopilot.api.ActiveOffer;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.FlipStats;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.auth.PluginIdentity;
import com.flipcopilot.auth.SessionView;
import com.flipcopilot.auth.SessionViews;
import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.ui.FlipCopilotPanel;
import com.flipcopilot.ui.StatsLedger;
import com.flipcopilot.ui.StatsView;
import com.flipcopilot.ui.StatsWindow;
import com.google.gson.Gson;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.Collections;
import java.util.ArrayList;
import java.util.List;
import java.util.Set;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import javax.swing.SwingUtilities;
import javax.swing.JLabel;
import okhttp3.HttpUrl;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

/**
 * Two things live in this file: {@link #main} launches a full dev RuneLite
 * client with FlipCopilotPlugin sideloaded, for manual in-client testing
 * (run via `./gradlew runClient`); the {@code @Test} methods below cover
 * FlipCopilotPlugin's own RuneLite-Client-free decision logic (see
 * FlipCopilotPlugin.isNewLogin/isStale's doc comments for why they are
 * static and testable this way) via `./gradlew test`. FlipCopilotPlugin
 * itself is not directly instantiable in a test -- its fields are Guice
 * `@Inject`-only -- so this is deliberately as close as this plugin gets to
 * an integration test of the login/staleness rules.
 */
public class FlipCopilotPluginTest
{
	@Test
	public void queuedStatsRedrawReadsTheLedgerAfterAnAccountReset() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		List<Long> drawn = new ArrayList<>();
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { })
		{
			@Override
			public void showStats(StatsWindow window, StatsView view)
			{
				drawn.add(view.profit);
			}
		};
		setField(plugin, "panel", panel);
		setField(plugin, "config", localModeConfig());
		setField(plugin, "statsWindow", StatsWindow.ALL);
		setField(plugin, "statsLedger", StatsLedger.of(new Gson().fromJson(
			"{\"items\":[{\"lots\":[{\"sell_completed_at_ms\":1,\"profit\":150,\"buy_cost\":100}]}]}", FlipStats.class)));
		Method render = FlipCopilotPlugin.class.getDeclaredMethod("renderStats");
		render.setAccessible(true);
		// Hold the EDT so neither redraw can run before the reset.
		CountDownLatch edtHeld = new CountDownLatch(1);
		CountDownLatch release = new CountDownLatch(1);
		SwingUtilities.invokeLater(() -> {
			edtHeld.countDown();
			try
			{
				release.await();
			}
			catch (InterruptedException e)
			{
				Thread.currentThread().interrupt();
			}
		});
		assertTrue(edtHeld.await(5, TimeUnit.SECONDS));
		try
		{
			render.invoke(plugin);
			// The binding change drops the ledger before either queued redraw runs.
			setField(plugin, "statsLedger", StatsLedger.empty());
			render.invoke(plugin);
		}
		finally
		{
			release.countDown();
		}
		SwingUtilities.invokeAndWait(() -> { });
		assertEquals("queued redraws must use the reset ledger", java.util.Arrays.asList(0L, 0L), drawn);
	}

	@Test
	public void oldTaxConfigReplyCannotReplaceNewOriginsRules() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		TaxConfigCache cache = new TaxConfigCache();
		TaxConfig old = new TaxConfig(0.01, 100, 1, Collections.emptyList());
		TaxConfig fresh = new TaxConfig(0.02, 200, 2, Collections.emptyList());
		cache.set(old);
		setField(plugin, "taxConfigCache", cache);
		List<FlipApiClient.TaxConfigCallback> replies = new ArrayList<>();
		setField(plugin, "apiClient", new FlipApiClient(null, new Gson(), null)
		{
			@Override
			public void fetchTaxConfig(HttpUrl origin, TaxConfigCallback callback)
			{
				replies.add(callback);
			}
		});
		Method fetch = FlipCopilotPlugin.class.getDeclaredMethod("fetchTaxConfig", String.class);
		fetch.setAccessible(true);
		fetch.invoke(plugin, "http://127.0.0.1:1234");
		fetch.invoke(plugin, "http://127.0.0.1:1235");
		assertNull("origin change clears old rules immediately", cache.get());
		assertEquals("new origin fetched immediately", 2, replies.size());
		replies.get(1).onSuccess(fresh);
		replies.get(0).onSuccess(old);
		assertEquals(fresh, cache.get());
	}

	@Test
	public void pausedTaxPollCannotRestoreThePreviousOrigin() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		TaxConfigCache cache = new TaxConfigCache();
		TaxConfig old = new TaxConfig(0.01, 100, 1, Collections.emptyList());
		TaxConfig fresh = new TaxConfig(0.02, 200, 2, Collections.emptyList());
		setField(plugin, "taxConfigCache", cache);
		AtomicReference<String> configured = new AtomicReference<>("http://127.0.0.1:1234");
		CountDownLatch pollRead = new CountDownLatch(1);
		CountDownLatch resumePoll = new CountDownLatch(1);
		setField(plugin, "config", (FlipCopilotConfig) java.lang.reflect.Proxy.newProxyInstance(
			FlipCopilotPluginTest.class.getClassLoader(), new Class<?>[] { FlipCopilotConfig.class },
			(proxy, method, args) -> {
				if (!"serverOrigin".equals(method.getName()))
				{
					return null;
				}
				String origin = configured.get();
				pollRead.countDown();
				resumePoll.await(5, TimeUnit.SECONDS);
				return origin;
			}));
		List<HttpUrl> asked = Collections.synchronizedList(new ArrayList<>());
		List<FlipApiClient.TaxConfigCallback> replies = Collections.synchronizedList(new ArrayList<>());
		setField(plugin, "apiClient", new FlipApiClient(null, new Gson(), null)
		{
			@Override
			public void fetchTaxConfig(HttpUrl origin, TaxConfigCallback callback)
			{
				asked.add(origin);
				replies.add(callback);
			}
		});
		Method poll = FlipCopilotPlugin.class.getDeclaredMethod("fetchTaxConfig");
		poll.setAccessible(true);
		Method onChange = FlipCopilotPlugin.class.getDeclaredMethod("fetchTaxConfig", String.class);
		onChange.setAccessible(true);

		Thread poller = new Thread(() -> invoke(poll, plugin));
		poller.start();
		assertTrue("poll read origin A", pollRead.await(5, TimeUnit.SECONDS));
		// The operator switches to B while the poll is paused on its read of A.
		configured.set("http://127.0.0.1:1235");
		Thread changer = new Thread(() -> invoke(onChange, plugin, "http://127.0.0.1:1235"));
		changer.start();
		long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5);
		while (changer.getState() != Thread.State.BLOCKED && changer.isAlive() && System.nanoTime() < deadline)
		{
			Thread.yield();
		}
		resumePoll.countDown();
		poller.join(5000);
		changer.join(5000);

		assertEquals(2, replies.size());
		int aIndex = asked.get(0).port() == 1234 ? 0 : 1;
		replies.get(1 - aIndex).onSuccess(fresh);
		replies.get(aIndex).onSuccess(old);
		assertEquals("A's late reply must not replace B's rules", fresh, cache.get());
	}

	private static void invoke(Method method, Object target, Object... args)
	{
		try
		{
			method.invoke(target, args);
		}
		catch (ReflectiveOperationException e)
		{
			throw new AssertionError(e);
		}
	}

	public static void main(String[] args) throws Exception
	{
		// Enables dev-only diagnostics such as the F9 widget dump; see FlipCopilotPlugin.DEV_BUILD.
		System.setProperty("flipcopilot.devBuild", "true");
		ExternalPluginManager.loadBuiltin(FlipCopilotPlugin.class);
		RuneLite.main(args);
	}

	// -- isNewLogin: plans/done/2026_08_22-recommendation-query-layer.md Change 3, "Clear
	// [the skip set] at login... A world hop must NOT clear the skip list."
	// isNewLogin is the shared test FlipCopilotPlugin.onGameStateChanged
	// uses for both the Stats card's session start and the recommendations
	// session reset, so covering it here covers both call sites at once. --

	// -- inGame: a Connect made in one of these states gets no login
	// transition afterwards, so recording has to start at the Connect. --

	@Test
	public void inGameCoversEveryStateAfterLoginBeforeTheLoginScreen()
	{
		assertTrue(FlipCopilotPlugin.inGame(GameState.LOGGED_IN));
		assertTrue(FlipCopilotPlugin.inGame(GameState.HOPPING));
		assertTrue(FlipCopilotPlugin.inGame(GameState.CONNECTION_LOST));
		assertTrue(FlipCopilotPlugin.inGame(GameState.LOADING));
		assertFalse(FlipCopilotPlugin.inGame(GameState.LOGIN_SCREEN));
		assertFalse(FlipCopilotPlugin.inGame(GameState.LOGGING_IN));
		assertFalse(FlipCopilotPlugin.inGame(null));
	}

	// -- judgedState: what onGameStateChanged keeps as `previous`. LOADING
	// is skipped, so a login through LOADING still counts as a login. --

	@Test
	public void aLoginThroughLoadingIsANewLoginAndAHopIsNot()
	{
		assertTrue(newLoginAt(GameState.LOGIN_SCREEN, GameState.LOGGING_IN, GameState.LOADING, GameState.LOGGED_IN));
		assertFalse(newLoginAt(GameState.LOGGED_IN, GameState.HOPPING, GameState.LOADING, GameState.LOGGED_IN));
		assertFalse(newLoginAt(GameState.LOGGED_IN, GameState.LOADING, GameState.LOGGED_IN));
	}

	/** Feeds the states in order; true when the last one is judged a new login. */
	private static boolean newLoginAt(GameState... states)
	{
		GameState last = null;
		boolean login = false;
		for (GameState state : states)
		{
			login = FlipCopilotPlugin.isNewLogin(last, state);
			last = FlipCopilotPlugin.judgedState(last, state);
		}
		return login;
	}

	// -- characterIdentity: a Jagex account login has an empty username, so
	// the account hash names the character or nothing would be recorded. --

	@Test
	public void characterIdentityPrefersTheAccountHash()
	{
		assertEquals("account:42", FlipCopilotPlugin.characterIdentity(42L, ""));
		assertEquals("account:42", FlipCopilotPlugin.characterIdentity(42L, "Name"));
		assertEquals("Name", FlipCopilotPlugin.characterIdentity(-1L, "Name"));
		assertEquals("a login with no hash falls back to the username", "Name",
			FlipCopilotPlugin.characterIdentity(-1L, "Name"));
		assertEquals("neither available: empty, which binds no character", "",
			FlipCopilotPlugin.characterIdentity(-1L, ""));
		assertFalse("the hash identity can never equal a username binding",
			FlipCopilotPlugin.characterIdentity(42L, "Name").equals(FlipCopilotPlugin.characterIdentity(-1L, "Name")));
	}

	// -- bindingOf: what the Sidebar's recommendations belong to. A different
	// value drops the showing session, so one Account's numbers never stay on
	// screen under another. --

	@Test
	public void bindingNamesTheAccountAndDeviceAndOrigin()
	{
		String alpha = FlipCopilotPlugin.bindingOf(SessionViews.bound(SessionView.Phase.CONNECTED, "Op",
			PluginIdentity.AccountStatus.ACTIVE, "device-a", null));
		String sameAccountOtherDevice = FlipCopilotPlugin.bindingOf(SessionViews.bound(SessionView.Phase.CONNECTED,
			"Op", PluginIdentity.AccountStatus.ACTIVE, "device-b", null));
		String paused = FlipCopilotPlugin.bindingOf(SessionViews.bound(SessionView.Phase.PAUSED, "Op",
			PluginIdentity.AccountStatus.ACTIVE, "device-a", null));

		assertNotNull(alpha);
		assertFalse(alpha.equals(sameAccountOtherDevice));
		assertEquals("a pause keeps the Account's numbers on screen", alpha, paused);
	}

	@Test
	public void anInPlaceRenewalKeepsTheBindingAndAStartupResumeHasNone()
	{
		String connected = FlipCopilotPlugin.bindingOf(SessionViews.bound(SessionView.Phase.CONNECTED, "Op",
			PluginIdentity.AccountStatus.ACTIVE, "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55", null));
		for (SessionView.Phase phase : new SessionView.Phase[]{SessionView.Phase.RESUMING, SessionView.Phase.UNREACHABLE})
		{
			assertEquals("a renewal keeps the Account's numbers on screen", connected,
				FlipCopilotPlugin.bindingOf(SessionViews.renewing(phase, SessionView.Outcome.NONE)));
			assertNull("a startup resume binds nothing yet",
				FlipCopilotPlugin.bindingOf(SessionViews.of(phase, SessionView.Outcome.NONE)));
		}
	}

	@Test
	public void bindingIsNullWhenNoAccountIsBoundAndLocalWhenThereIsNoOrigin()
	{
		assertNull(FlipCopilotPlugin.bindingOf(SessionViews.of(SessionView.Phase.RECONNECT_REQUIRED,
			SessionView.Outcome.SIGNED_OUT)));
		assertNull(FlipCopilotPlugin.bindingOf(SessionViews.of(SessionView.Phase.DISCONNECTED,
			SessionView.Outcome.NONE)));
		assertNull("an unaccepted device binds nothing", FlipCopilotPlugin.bindingOf(SessionViews.bound(
			SessionView.Phase.DEVICE_CHANGED, "Op", PluginIdentity.AccountStatus.ACTIVE, "device-b", "device-a")));
		assertEquals("local", FlipCopilotPlugin.bindingOf(SessionViews.of(SessionView.Phase.LOCAL,
			SessionView.Outcome.NONE)));
	}

	@Test
	public void firstServerViewWithoutAnAccountReplacesTheLocalStartupMessage() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		setField(plugin, "panel", panel);
		setField(plugin, "offerTracker", new com.flipcopilot.offers.OfferTracker(null, null,
			new com.flipcopilot.offers.OfferHistoryFile(), new com.flipcopilot.offers.OfferHistoryWal(),
			null, null, null));
		setField(plugin, "config", (FlipCopilotConfig) java.lang.reflect.Proxy.newProxyInstance(
			getClass().getClassLoader(), new Class<?>[] {FlipCopilotConfig.class},
			(proxy, method, args) -> "serverOrigin".equals(method.getName()) ? "https://example.com" : null));
		setField(plugin, "shownBinding", null);
		Method view = FlipCopilotPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
		view.setAccessible(true);
		view.invoke(plugin, SessionViews.of(SessionView.Phase.DISCONNECTED, SessionView.Outcome.NONE));
		assertEquals("Not connected", ((JLabel) getField(panel, "messageTitle")).getText());
	}

	@Test
	public void startupWhileLoggedInReadsExistingInventoryAndWaitsIfUnavailable() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		setField(plugin, "config", localModeConfig());
		AtomicReference<ItemContainer> inventory = new AtomicReference<>();
		setField(plugin, "client", java.lang.reflect.Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] {net.runelite.api.Client.class}, (proxy, method, args) -> {
				if ("getGameState".equals(method.getName())) return GameState.LOGGED_IN;
				if ("getItemContainer".equals(method.getName())) return inventory.get();
				return null;
			}));
		Method read = FlipCopilotPlugin.class.getDeclaredMethod("readCurrentInventory");
		read.setAccessible(true);
		read.invoke(plugin);
		assertFalse((Boolean) getField(plugin, "goldKnown"));
		inventory.set((ItemContainer) java.lang.reflect.Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] {ItemContainer.class}, (proxy, method, args) ->
				"count".equals(method.getName()) ? 123 : null));
		read.invoke(plugin);
		assertTrue((Boolean) getField(plugin, "goldKnown"));
		assertEquals(123L, getField(plugin, "currentGoldCount"));
	}

	@Test
	public void authenticatedEmptyResultReplacesPinnedCardWithFullSlotsMessage() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		setField(plugin, "panel", panel);
		setField(plugin, "config", localModeConfig());
		RecommendationSession session = (RecommendationSession) getField(plugin, "session");
		session.applyResponse(Collections.singletonList(new com.google.gson.Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class)), 42L);
		Method apply = FlipCopilotPlugin.class.getDeclaredMethod("applyShortlist", java.util.List.class,
			Long.class, int.class, Double.class);
		apply.setAccessible(true);
		apply.invoke(plugin, Collections.emptyList(), 43L, 0, null);
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
		assertEquals("All slots filled", ((JLabel) getField(panel, "messageTitle")).getText());
	}

	// -- countFreeSlots: the `slots` count sent with every Recommendations
	// request. A slot is occupied by ANY non-EMPTY offer, including finished
	// or cancelled ones not yet collected. --

	private static GrandExchangeOffer[] slotsOf(GrandExchangeOfferState... states)
	{
		GrandExchangeOffer[] offers = new GrandExchangeOffer[states.length];
		for (int i = 0; i < states.length; i++)
		{
			offers[i] = offer(states[i], 1);
		}
		return offers;
	}

	private static GrandExchangeOffer[] eightSlots(GrandExchangeOfferState fill, int occupied)
	{
		GrandExchangeOfferState[] states = new GrandExchangeOfferState[8];
		for (int i = 0; i < 8; i++)
		{
			states[i] = i < occupied ? fill : GrandExchangeOfferState.EMPTY;
		}
		return slotsOf(states);
	}

	@Test
	public void completeActiveSnapshotCountsBuysAndSellsButOmitsUncollectedTerminals()
	{
		GrandExchangeOffer[] offers = slotsOf(
			GrandExchangeOfferState.BUYING, GrandExchangeOfferState.SELLING,
			GrandExchangeOfferState.BOUGHT, GrandExchangeOfferState.SOLD,
			GrandExchangeOfferState.CANCELLED_BUY, GrandExchangeOfferState.CANCELLED_SELL,
			GrandExchangeOfferState.EMPTY, GrandExchangeOfferState.EMPTY);
		assertEquals(List.of(new ActiveOffer(0, 1, true), new ActiveOffer(1, 1, false)),
			FlipCopilotPlugin.activeOffersFor(GameState.LOGGED_IN, offers));
		assertNull(FlipCopilotPlugin.activeOffersFor(GameState.LOGIN_SCREEN, offers));
		assertNull(FlipCopilotPlugin.activeOffersFor(GameState.LOGGED_IN, new GrandExchangeOffer[8]));
	}

	@Test
	public void countsEveryEmptySlotFromZeroToEight()
	{
		for (int occupied = 0; occupied <= 8; occupied++)
		{
			assertEquals(Integer.valueOf(8 - occupied),
				FlipCopilotPlugin.countFreeSlots(eightSlots(GrandExchangeOfferState.BUYING, occupied)));
		}
	}

	@Test
	public void completedCancelledAndUncollectedSlotsCountAsOccupied()
	{
		GrandExchangeOffer[] offers = slotsOf(
			GrandExchangeOfferState.BOUGHT, GrandExchangeOfferState.SOLD,
			GrandExchangeOfferState.CANCELLED_BUY, GrandExchangeOfferState.CANCELLED_SELL,
			GrandExchangeOfferState.SELLING, GrandExchangeOfferState.BUYING,
			GrandExchangeOfferState.EMPTY, GrandExchangeOfferState.EMPTY);
		assertEquals(Integer.valueOf(2), FlipCopilotPlugin.countFreeSlots(offers));
	}

	@Test
	public void uninitializedSlotsAreUnknownNotZero()
	{
		assertNull(FlipCopilotPlugin.countFreeSlots(null));
		assertNull(FlipCopilotPlugin.countFreeSlots(new GrandExchangeOffer[8]));
		assertNull(FlipCopilotPlugin.countFreeSlots(slotsOf(GrandExchangeOfferState.EMPTY)));
	}

	@Test
	public void freeSlotsAreOnlyKnownWhileLoggedIn()
	{
		GrandExchangeOffer[] allEmpty = eightSlots(GrandExchangeOfferState.BUYING, 0);
		assertEquals(Integer.valueOf(8),
			FlipCopilotPlugin.clientFreeSlotsFor(GameState.LOGGED_IN, allEmpty));
		for (GameState state : new GameState[] {GameState.LOGIN_SCREEN, GameState.LOGGING_IN,
			GameState.LOADING, GameState.HOPPING, GameState.CONNECTION_LOST})
		{
			assertNull(FlipCopilotPlugin.clientFreeSlotsFor(state, allEmpty));
		}
	}

	@Test
	public void loginScreenToLoggedInIsANewLogin()
	{
		assertTrue(FlipCopilotPlugin.isNewLogin(GameState.LOGIN_SCREEN, GameState.LOGGED_IN));
	}

	@Test
	public void loggingInToLoggedInIsANewLogin()
	{
		assertTrue(FlipCopilotPlugin.isNewLogin(GameState.LOGGING_IN, GameState.LOGGED_IN));
	}

	/**
	 * A world hop is LOGGED_IN -> HOPPING -> LOADING -> LOGGED_IN. The final
	 * leg's `previous` is HOPPING, since judgedState never keeps LOADING;
	 * LOADING stays covered here as a defensive case. Neither matches
	 * LOGIN_SCREEN/LOGGING_IN, so isNewLogin must say false for both, which
	 * is what keeps a world hop from clearing the skip set.
	 */
	@Test
	public void worldHopIsNotANewLogin()
	{
		assertFalse(FlipCopilotPlugin.isNewLogin(GameState.LOADING, GameState.LOGGED_IN));
		assertFalse(FlipCopilotPlugin.isNewLogin(GameState.HOPPING, GameState.LOGGED_IN));
	}

	@Test
	public void loggedInToLoggedInIsNotANewLogin()
	{
		// GameStateChanged can fire with no real transition (e.g. a
		// duplicate event); must never be read as a login.
		assertFalse(FlipCopilotPlugin.isNewLogin(GameState.LOGGED_IN, GameState.LOGGED_IN));
	}

	// -- isStale: Change 4, "Show a 'stale' mark when generated_at is more
	// than 300 seconds old." --

	@Test
	public void freshResponseIsNotStale()
	{
		long now = 1_700_000_000_000L;
		double generatedAt = (now / 1000d) - 10d; // 10s old
		assertFalse(FlipCopilotPlugin.isStale(generatedAt, now));
	}

	@Test
	public void responseExactlyAtTheThresholdIsNotStale()
	{
		long now = 1_700_000_000_000L;
		double generatedAt = (now / 1000d) - FlipCopilotPlugin.STALE_AFTER_SECONDS;
		assertFalse(FlipCopilotPlugin.isStale(generatedAt, now));
	}

	@Test
	public void responsePastTheThresholdIsStale()
	{
		long now = 1_700_000_000_000L;
		double generatedAt = (now / 1000d) - FlipCopilotPlugin.STALE_AFTER_SECONDS - 1;
		assertTrue(FlipCopilotPlugin.isStale(generatedAt, now));
	}

	@Test
	public void noResponseYetIsNotStale()
	{
		assertFalse(FlipCopilotPlugin.isStale(null, System.currentTimeMillis()));
	}

	@Test
	public void offerAcceptAdvancesForAnyPinnedBuyStateAndIgnoresRepeats() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		RecordingApiClient api = new RecordingApiClient();
		setField(plugin, "apiClient", api);
		setField(plugin, "config", localModeConfig());
		setField(plugin, "decisionReporter", new DecisionReporter(api));
		setField(plugin, "currentRunId", Long.valueOf(1234));
		FakeClient client = new FakeClient();
		setField(plugin, "client", client.asClient());

		RecommendationSession session = (RecommendationSession) getField(plugin, "session");
		ShortlistItem pinned = new com.google.gson.Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		session.applyResponse(Collections.singletonList(pinned));

		// The panel must advance based on the actual pinned item, not on a
		// preceding EMPTY callback. RuneLite need not send EMPTY after startup.
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(1, api.decisionCount);
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());

		// Repeated callbacks for that offer cannot produce another accept once
		// its matching pin has been cleared.
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(1, api.decisionCount);

		// An instant fill can first be reported as BOUGHT rather than BUYING.
		session.applyResponse(Collections.singletonList(pinned));
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BOUGHT, 554));
		assertEquals(2, api.decisionCount);
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
	}

	@Test
	public void offerTransitionsRefreshOncePerTickAndPartialFillsNever() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		RecordingApiClient api = new RecordingApiClient();
		setField(plugin, "apiClient", api);
		setField(plugin, "config", localModeConfig());
		FakeClient client = new FakeClient();
		client.logIn();
		setField(plugin, "client", client.asClient());
		Method flush = FlipCopilotPlugin.class.getDeclaredMethod("flushAdviceRefresh");
		flush.setAccessible(true);
		Runnable tick = () -> {
			try
			{
				flush.invoke(plugin);
				SwingUtilities.invokeAndWait(() -> { });
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		};

		// The first complete read is the baseline, not a change.
		deliver(plugin, client, 1, offer(GrandExchangeOfferState.EMPTY, 0));
		tick.run();
		assertEquals(0, api.recommendationFetches);

		// Placing a buy changes the snapshot: one refresh on the next tick.
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		tick.run();
		tick.run();
		assertEquals(1, api.recommendationFetches);

		// Partial fills leave the snapshot as it was and send nothing.
		deliver(plugin, client, 0, new FakeOffer(GrandExchangeOfferState.BUYING, 554, 3));
		deliver(plugin, client, 0, new FakeOffer(GrandExchangeOfferState.BUYING, 554, 7));
		tick.run();
		assertEquals(1, api.recommendationFetches);

		// Finishing and collecting in one tick are a single refresh.
		deliver(plugin, client, 0, new FakeOffer(GrandExchangeOfferState.BOUGHT, 554, 10));
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.EMPTY, 0));
		tick.run();
		assertEquals(2, api.recommendationFetches);
	}

	/**
	 * A trade-horizon switch clears the viewing item's quote but deliberately
	 * KEEPS viewingItemId -- the operator is still on the same offer screen.
	 * So the `viewingItemId != itemId` check cannot catch an old-tier reply
	 * still in flight, and trackViewingItem short-circuits on an unchanged
	 * id, meaning nothing would refetch and the stale numbers would sit on
	 * screen under the new tier's label. Only the session-generation guard
	 * rejects it.
	 */
	@Test
	public void viewingItemQuoteFromThePreviousTierIsDropped() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		RecordingApiClient api = new RecordingApiClient();
		setField(plugin, "apiClient", api);
		setField(plugin, "config", localModeConfig());
		setField(plugin, "viewingItemId", Integer.valueOf(554));

		RecommendationSession session = (RecommendationSession) getField(plugin, "session");

		Method fetch = FlipCopilotPlugin.class.getDeclaredMethod("fetchViewingItemQuote", int.class);
		fetch.setAccessible(true);
		fetch.invoke(plugin, 554);
		assertNotNull("expected the quote request to be issued", api.capturedQuoteCallback);

		// The operator switches tier: a new session, hence a new generation.
		session.startNewSession();

		ItemQuote stale = new com.google.gson.Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ItemQuote.class);
		api.capturedQuoteCallback.onSuccess(stale);
		SwingUtilities.invokeAndWait(() -> { });

		assertNull("an old-tier quote must not be written after a tier switch",
			getField(plugin, "viewingItemQuote"));
	}

	// Keeps the fake client's own offers array in sync with what's being
	// delivered -- onGrandExchangeOfferChanged now reads getGrandExchangeOffers()
	// synchronously (see FlipCopilotPlugin's own comment on standingBuyItemIds),
	// so the fake must reflect the slot's new state before the event fires,
	// same as the real client would.
	private static void deliver(FlipCopilotPlugin plugin, FakeClient client, int slot, GrandExchangeOffer offer) throws Exception
	{
		client.place(slot, offer);
		GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
		event.setSlot(slot);
		event.setOffer(offer);
		plugin.onGrandExchangeOfferChanged(event);
		SwingUtilities.invokeAndWait(() -> { });
	}

	/**
	 * A minimal {@link net.runelite.api.Client} double for tests that don't
	 * run inside a real client: a dynamic proxy so this doesn't have to
	 * implement Client's full, huge surface -- every method besides
	 * getGrandExchangeOffers() returns a zero/false/null default. Backs
	 * FlipCopilotPlugin.collectStandingBuyItemIds(), the only Client method
	 * these tests exercise.
	 */
	private static final class FakeClient
	{
		private final net.runelite.api.GrandExchangeOffer[] offers = new net.runelite.api.GrandExchangeOffer[8];
		private GameState gameState;

		/** Logged in with every Slot read and empty: the first complete GE read. */
		void logIn()
		{
			gameState = GameState.LOGGED_IN;
			for (int slot = 0; slot < offers.length; slot++)
			{
				offers[slot] = offer(GrandExchangeOfferState.EMPTY, 0);
			}
		}

		void place(int slot, net.runelite.api.GrandExchangeOffer offer)
		{
			offers[slot] = offer;
		}

		net.runelite.api.Client asClient()
		{
			return (net.runelite.api.Client) java.lang.reflect.Proxy.newProxyInstance(
				FlipCopilotPluginTest.class.getClassLoader(),
				new Class<?>[] { net.runelite.api.Client.class },
				(proxy, method, args) -> {
					if ("getGrandExchangeOffers".equals(method.getName()))
					{
						return offers;
					}
					if ("getGameState".equals(method.getName()))
					{
						return gameState;
					}
					Class<?> returnType = method.getReturnType();
					if (returnType == boolean.class)
					{
						return false;
					}
					if (returnType.isPrimitive())
					{
						return 0;
					}
					return null;
				});
		}
	}

	/** The settings of an installation with no Server address: today's loopback mode. */
	private static FlipCopilotConfig localModeConfig()
	{
		return (FlipCopilotConfig) java.lang.reflect.Proxy.newProxyInstance(
			FlipCopilotPluginTest.class.getClassLoader(), new Class<?>[] { FlipCopilotConfig.class },
			(proxy, method, args) -> "serverOrigin".equals(method.getName()) ? "" : null);
	}

	private static Object getField(Object target, String name) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		return field.get(target);
	}

	private static void setField(Object target, String name, Object value) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		field.set(target, value);
	}

	private static FakeOffer offer(GrandExchangeOfferState state, int itemId)
	{
		return new FakeOffer(state, itemId, 0);
	}

	private static final class FakeOffer implements GrandExchangeOffer
	{
		private final GrandExchangeOfferState state;
		private final int itemId;
		private final int quantitySold;

		private FakeOffer(GrandExchangeOfferState state, int itemId, int quantitySold)
		{
			this.state = state;
			this.itemId = itemId;
			this.quantitySold = quantitySold;
		}

		@Override public int getQuantitySold() { return quantitySold; }
		@Override public int getItemId() { return itemId; }
		@Override public int getTotalQuantity() { return 10; }
		@Override public long getPrice() { return 100; }
		@Override public long getSpent() { return 0; }
		@Override public GrandExchangeOfferState getState() { return state; }
	}

	private static final class RecordingApiClient extends FlipApiClient
	{
		private int decisionCount;
		private int recommendationFetches;
		private ItemQuoteCallback capturedQuoteCallback;
		private int capturedQuoteHorizon;

		@Override
		public void fetchQuote(int itemId, int horizonMinutes, ItemQuoteCallback callback)
		{
			// Capture instead of dispatching, so a test can land the reply
			// at a chosen moment -- specifically, after a tier switch.
			this.capturedQuoteCallback = callback;
			this.capturedQuoteHorizon = horizonMinutes;
		}

		private RecordingApiClient()
		{
			super(null, null, null);
		}

		@Override
		public void fetchRecommendations(long gold, int horizonMinutes, Set<Integer> skip, Set<Integer> holding,
			Integer freeSlots, RecommendationsCallback callback)
		{
			// Counted, never answered: these tests check when a refresh is sent.
			recommendationFetches++;
		}

		@Override
		public void postDecision(long runId, int itemId, String action, int buy, int sell, int qty, double netUnit, PostDecisionCallback callback)
		{
			decisionCount++;
			callback.onSuccess();
		}
	}
}
