package com.flipcopilot;

import static net.runelite.http.api.RuneLiteAPI.GSON;

import net.runelite.api.GameState;
import net.runelite.api.ItemContainer;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.RuneLite;
import net.runelite.client.externalplugins.ExternalPluginManager;
import com.flipcopilot.api.ActiveOffer;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.auth.PluginIdentity;
import com.flipcopilot.auth.SessionView;
import com.flipcopilot.auth.SessionViews;
import com.flipcopilot.api.SellGuidance;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.fill.OfferFiller;
import com.flipcopilot.ui.FlipCopilotPanel;
import java.awt.Canvas;
import java.awt.event.KeyEvent;
import net.runelite.client.config.Keybind;
import net.runelite.client.input.KeyListener;
import com.flipcopilot.ui.TradeHorizonTier;
import com.google.gson.Gson;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.Collections;
import java.util.ArrayList;
import java.util.List;
import java.util.Set;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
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
	/** The server origin is the only server setting: the old host and port settings are gone. */
	@Test
	public void theServerOriginIsTheOnlyServerSetting()
	{
		java.util.Set<String> names = new java.util.TreeSet<>();
		for (Method method : FlipCopilotConfig.class.getDeclaredMethods())
		{
			names.add(method.getName());
		}
		assertTrue(names.contains("serverOrigin"));
		assertFalse(names.contains("serverHost"));
		assertFalse(names.contains("serverPort"));
		assertEquals("", new FlipCopilotConfig() { }.serverOrigin());
	}

	@Test
	public void enterAcceptsThePromptEvenWhenConfiguredAsFill() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		AtomicReference<Keybind> binding = new AtomicReference<>(new Keybind(KeyEvent.VK_ENTER, 0));
		setField(plugin, "config", new FlipCopilotConfig()
		{
			@Override
			public Keybind fillHotkey()
			{
				return binding.get();
			}
		});
		setField(plugin, "client", java.lang.reflect.Proxy.newProxyInstance(
			getClass().getClassLoader(), new Class<?>[] {net.runelite.api.Client.class},
			(proxy, method, args) -> 7)); // Open quantity prompt.
		AtomicInteger fills = new AtomicInteger();
		setField(plugin, "offerFiller", new OfferFiller(null, null)
		{
			@Override
			public boolean fillSuggestion()
			{
				fills.incrementAndGet();
				return true;
			}
		});
		KeyListener listener = (KeyListener) getField(plugin, "hotkeyListener");
		KeyEvent enter = keyPress(KeyEvent.VK_ENTER, '\n');
		listener.keyPressed(enter);
		assertFalse(enter.isConsumed());
		assertEquals(0, fills.get());

		binding.set(new Keybind(KeyEvent.VK_E, 0));
		KeyEvent fill = keyPress(KeyEvent.VK_E, 'e');
		listener.keyPressed(fill);
		assertTrue(fill.isConsumed());
		assertEquals(1, fills.get());
	}

	private static KeyEvent keyPress(int code, char character)
	{
		return new KeyEvent(new Canvas(), KeyEvent.KEY_PRESSED, 0, 0, code, character)
		{
			@Override
			public int getExtendedKeyCode()
			{
				return getKeyCode();
			}
		};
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
		setField(plugin, "apiClient", new FlipApiClient(null, new Gson())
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
	public void sameOriginTaxRepliesOutOfOrderNeverRollTheRulesBack() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		TaxConfigCache cache = new TaxConfigCache();
		TaxConfig older = new TaxConfig(0.01, 100, 1, Collections.emptyList());
		TaxConfig newer = new TaxConfig(0.02, 200, 2, Collections.emptyList());
		TaxConfig other = new TaxConfig(0.03, 300, 3, Collections.emptyList());
		setField(plugin, "taxConfigCache", cache);
		List<FlipApiClient.TaxConfigCallback> replies = new ArrayList<>();
		setField(plugin, "apiClient", new FlipApiClient(null, new Gson())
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
		fetch.invoke(plugin, "http://127.0.0.1:1234");
		replies.get(1).onSuccess(newer);
		replies.get(0).onSuccess(older);
		assertEquals("the older poll's late answer is dropped", newer, cache.get());

		fetch.invoke(plugin, "http://127.0.0.1:1234");
		replies.get(2).onFailure(new java.io.IOException("offline"));
		assertEquals("a failed refresh keeps the last good rules", newer, cache.get());

		fetch.invoke(plugin, "http://127.0.0.1:1235");
		assertNull("the old origin's rules are retired", cache.get());
		replies.get(0).onSuccess(older);
		replies.get(1).onSuccess(newer);
		assertNull("replies sent to the old origin never apply", cache.get());
		replies.get(3).onSuccess(other);
		assertEquals(other, cache.get());
	}

	@Test
	public void withNoServerAddressNoTaxConfigIsAskedForAndOldRulesAreDropped() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		TaxConfigCache cache = new TaxConfigCache();
		cache.set(new TaxConfig(0.01, 100, 1, Collections.emptyList()));
		setField(plugin, "taxConfigCache", cache);
		AtomicInteger asked = new AtomicInteger();
		setField(plugin, "apiClient", new FlipApiClient(null, new Gson())
		{
			@Override
			public void fetchTaxConfig(HttpUrl origin, TaxConfigCallback callback)
			{
				asked.incrementAndGet();
			}
		});
		Method fetch = FlipCopilotPlugin.class.getDeclaredMethod("fetchTaxConfig", String.class);
		fetch.setAccessible(true);
		fetch.invoke(plugin, "");
		fetch.invoke(plugin, "   ");
		assertEquals("no origin, nothing to ask", 0, asked.get());
		assertNull("rules from a previous origin are not kept", cache.get());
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
		setField(plugin, "apiClient", new FlipApiClient(null, new Gson())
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

	// -- isNewLogin keeps the Stats session range through a world hop. --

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
	public void bindingIsNullWhenNoAccountIsBound()
	{
		assertNull(FlipCopilotPlugin.bindingOf(SessionViews.of(SessionView.Phase.RECONNECT_REQUIRED,
			SessionView.Outcome.SIGNED_OUT)));
		assertNull(FlipCopilotPlugin.bindingOf(SessionViews.of(SessionView.Phase.DISCONNECTED,
			SessionView.Outcome.NONE)));
		assertNull("an unaccepted device binds nothing", FlipCopilotPlugin.bindingOf(SessionViews.bound(
			SessionView.Phase.DEVICE_CHANGED, "Op", PluginIdentity.AccountStatus.ACTIVE, "device-b", "device-a")));
	}

	@Test
	public void queuedShutdownFromPreviousSessionCannotDisconnectReplacementPanel() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		setField(plugin, "panel", new FlipCopilotPanel(() -> { }, window -> { }, tier -> { }));
		com.flipcopilot.auth.PluginSession.Listener previous = plugin.sessionListener();
		setField(plugin, "panel", new FlipCopilotPanel(() -> { }, window -> { }, tier -> { }));
		setField(plugin, "sessionPhase", SessionView.Phase.CONNECTED);
		setField(plugin, "offerTracker", new com.flipcopilot.offers.OfferTracker(null, null, GSON));
		setField(plugin, "shownFirstSessionView", true);

		previous.onChange(SessionViews.of(SessionView.Phase.STOPPED, SessionView.Outcome.NONE));
		assertEquals(SessionView.Phase.CONNECTED, getField(plugin, "sessionPhase"));
	}

	@Test
	public void firstViewWithoutAnAccountReplacesTheStartupMessage() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		setField(plugin, "panel", panel);
		setField(plugin, "offerTracker", new com.flipcopilot.offers.OfferTracker(null, null, GSON));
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
		setField(plugin, "config", unsetOriginConfig());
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
		assertFalse(gameSession(plugin).goldKnown());
		inventory.set((ItemContainer) java.lang.reflect.Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] {ItemContainer.class}, (proxy, method, args) ->
				"count".equals(method.getName()) ? 123 : null));
		read.invoke(plugin);
		assertTrue(gameSession(plugin).goldKnown());
		assertEquals(123L, getField(plugin, "currentGoldCount"));
	}

	@Test
	public void authenticatedEmptyResultReplacesPinnedCardWithFullSlotsMessage() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		setField(plugin, "panel", panel);
		setField(plugin, "config", unsetOriginConfig());
		setField(plugin, "sessionPhase", SessionView.Phase.CONNECTED);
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

	@Test
	public void exhaustionDropsBuyAdviceAndShowsSellActionsOrTheUpgradeCard() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		setField(plugin, "panel", panel);
		setField(plugin, "config", unsetOriginConfig());
		setField(plugin, "sessionPhase", SessionView.Phase.CONNECTED);
		RecommendationSession session = (RecommendationSession) getField(plugin, "session");
		ShortlistItem pinned = new com.google.gson.Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		session.skip();
		session.applyResponse(Collections.singletonList(pinned), 42L);
		setField(plugin, "currentItems", Collections.singletonList(pinned));
		long asked = session.generation();
		Method exhaust = FlipCopilotPlugin.class.getDeclaredMethod("applyAdviceMode", boolean.class, List.class,
			Long.class, long.class);
		exhaust.setAccessible(true);
		Method render = FlipCopilotPlugin.class.getDeclaredMethod("renderCurrentCandidate");
		render.setAccessible(true);
		List<SellGuidance> guidance = List.of(new com.google.gson.Gson().fromJson(
			"{\"item_id\":555,\"name\":\"Water rune\",\"units\":40,\"active_buy_offers\":1,\"sell\":7}", SellGuidance.class));

		SwingUtilities.invokeAndWait(() -> {
			invoke(exhaust, plugin, true, guidance, 1_787_359_402_000L, 1L);
			invoke(render, plugin);
		});

		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
		assertTrue(((List<?>) getField(plugin, "currentItems")).isEmpty());
		assertTrue("a reply asked before exhaustion is dropped on arrival", session.generation() != asked);
		assertEquals("Finish your trades", ((JLabel) getField(panel, "messageTitle")).getText());
		String body = ((JLabel) getField(panel, "messageBody")).getText();
		assertTrue(body, body.contains("Sell 40 Water rune at 7 gp") && body.contains("Sell Water rune when its buy offer fills"));
		assertFalse(body, body.contains("Buy"));
		Method displayedItem = FlipCopilotPlugin.class.getDeclaredMethod("displayedItemId");
		displayedItem.setAccessible(true);
		for (int viewed : new int[]{555, 999})
		{
			setField(plugin, "viewingItemId", viewed);
			SwingUtilities.invokeAndWait(() -> invoke(render, plugin));
			assertEquals("allocated or unrelated viewed item keeps sell actions", "Finish your trades",
				((JLabel) getField(panel, "messageTitle")).getText());
			assertTrue(((JLabel) getField(panel, "messageBody")).getText().contains("Sell 40 Water rune at 7 gp"));
			assertEquals("the wiki hotkey cannot open a hidden viewed item while exhausted", FlipCopilotPlugin.NO_ITEM,
				displayedItem.invoke(plugin));
		}

		long exhaustedGeneration = session.generation();
		SwingUtilities.invokeAndWait(() -> {
			invoke(exhaust, plugin, true, Collections.emptyList(), 1_787_359_402_000L, 2L);
			invoke(render, plugin);
		});
		assertEquals("a later exhausted answer is not a new session", exhaustedGeneration, session.generation());
		assertEquals("Upgrade to see more", ((JLabel) getField(panel, "messageTitle")).getText());
		assertTrue(((javax.swing.JButton[]) getField(panel, "remedyButtons"))[0].isVisible());
		for (int viewed : new int[]{555, 999})
		{
			setField(plugin, "viewingItemId", viewed);
			SwingUtilities.invokeAndWait(() -> invoke(render, plugin));
			assertEquals("allocated or unrelated viewed item keeps upgrade", "Upgrade to see more",
				((JLabel) getField(panel, "messageTitle")).getText());
			assertTrue(((javax.swing.JButton[]) getField(panel, "remedyButtons"))[0].isVisible());
			assertEquals("the wiki hotkey cannot open a hidden viewed item while exhausted", FlipCopilotPlugin.NO_ITEM,
				displayedItem.invoke(plugin));
		}

		SwingUtilities.invokeAndWait(() -> invoke(exhaust, plugin, false, null, null, 3L));
		assertEquals("a newer answer shows the viewed item again", 999, displayedItem.invoke(plugin));
		session.applyResponse(Collections.singletonList(pinned), 44L);
		assertEquals("buy advice returns with the next window", 554, session.pinnedItemId());
	}

	@Test
	@SuppressWarnings("unchecked")
	public void theViewingQuoteReachesTheSidebarAndPricingOnlyForMatchingInputs() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		setField(plugin, "panel", panel);
		setField(plugin, "config", unsetOriginConfig());
		setField(plugin, "sessionPhase", SessionView.Phase.CONNECTED);
		setField(plugin, "tradeHorizonTier", TradeHorizonTier.M480);
		setField(plugin, "viewingItemId", 999);
		Method currentKey = FlipCopilotPlugin.class.getDeclaredMethod("currentViewingKey");
		currentKey.setAccessible(true);
		Method render = FlipCopilotPlugin.class.getDeclaredMethod("renderCurrentCandidate");
		render.setAccessible(true);
		Method pricing = FlipCopilotPlugin.class.getDeclaredMethod("resolveViewingPricing");
		pricing.setAccessible(true);
		AtomicReference<ViewingQuote> viewing = (AtomicReference<ViewingQuote>) getField(plugin, "viewingQuote");
		ViewingQuote.Key asked = (ViewingQuote.Key) currentKey.invoke(plugin);
		com.flipcopilot.api.ItemQuote quote = new Gson().fromJson(
			"{\"item_id\":999,\"name\":\"Bird nest\",\"buy\":100,\"sell\":120,\"qty\":5}",
			com.flipcopilot.api.ItemQuote.class);
		viewing.set(ViewingQuote.CLOSED.open(asked).publish(asked, quote, null));

		JLabel title = (JLabel) getField(panel, "messageTitle");
		AtomicReference<String> displayed = new AtomicReference<>();
		Runnable redraw = () -> {
			invoke(render, plugin);
			displayed.set(title.getText());
		};
		SwingUtilities.invokeAndWait(redraw);
		assertNotNull("the same inputs keep their Quote", pricing.invoke(plugin));
		assertFalse("Pricing item #999".equals(displayed.get()));

		// The horizon moves before the reset that follows it, with the Quote still stored.
		setField(plugin, "tradeHorizonTier", TradeHorizonTier.M60);
		assertNull("pricing ignores a Quote asked under another horizon", pricing.invoke(plugin));
		SwingUtilities.invokeAndWait(redraw);
		assertEquals("Pricing item #999", displayed.get());
		viewing.set(viewing.get().publish(asked, quote, null));
		assertNull("a lookup pending across the change does not commit", pricing.invoke(plugin));

		setField(plugin, "tradeHorizonTier", TradeHorizonTier.M480);
		Method invalidate = FlipCopilotPlugin.class.getDeclaredMethod("invalidatePersonalContext");
		invalidate.setAccessible(true);
		viewing.set(ViewingQuote.CLOSED.open(asked).publish(asked, quote, null));
		invalidate.invoke(plugin);
		SwingUtilities.invokeAndWait(redraw);
		assertNull("accepted evidence invalidates the old price even on a cache miss", pricing.invoke(plugin));
		assertEquals("Pricing item #999", displayed.get());

		asked = (ViewingQuote.Key) currentKey.invoke(plugin);
		viewing.set(ViewingQuote.CLOSED.open(asked).publish(asked, quote, null));
		setField(plugin, "currentGoldCount", 500L);
		SwingUtilities.invokeAndWait(redraw);
		assertNull("a change in spendable gold invalidates the old price", pricing.invoke(plugin));
		assertEquals("Pricing item #999", displayed.get());

		asked = (ViewingQuote.Key) currentKey.invoke(plugin);
		setField(plugin, "viewingItemId", 1511);
		viewing.set(ViewingQuote.CLOSED.open(asked).publish(asked, quote, null));
		assertNull("pricing ignores another item's Quote", pricing.invoke(plugin));
		SwingUtilities.invokeAndWait(redraw);
		assertEquals("Pricing item #1511", displayed.get());
	}

	// -- detailsScreenItemId: the Offer status screen's item, through the
	// 1-indexed selected-slot varbit. --

	@Test
	public void anOfferStatusScreenOnAnEmptySlotHasNoItemToView()
	{
		GrandExchangeOffer[] offers = {
			offer(GrandExchangeOfferState.EMPTY, 0),
			offer(GrandExchangeOfferState.BUYING, 1603),
		};

		assertEquals(1603, FlipCopilotPlugin.detailsScreenItemId(2, offers));
		assertEquals("a Slot just collected names no item, so the Viewing item stays",
			FlipCopilotPlugin.NO_ITEM, FlipCopilotPlugin.detailsScreenItemId(1, offers));
		assertEquals("no Slot selected", FlipCopilotPlugin.NO_ITEM, FlipCopilotPlugin.detailsScreenItemId(0, offers));
		assertEquals("offers not loaded", FlipCopilotPlugin.NO_ITEM, FlipCopilotPlugin.detailsScreenItemId(2, null));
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
	public void freeWorldCountsOnlyFirstThreeSlots()
	{
		GrandExchangeOffer[] offers = slotsOf(
			GrandExchangeOfferState.BUYING, GrandExchangeOfferState.EMPTY, GrandExchangeOfferState.EMPTY,
			GrandExchangeOfferState.BUYING, GrandExchangeOfferState.EMPTY, GrandExchangeOfferState.EMPTY,
			GrandExchangeOfferState.EMPTY, GrandExchangeOfferState.EMPTY);
		assertEquals(Integer.valueOf(2), FlipCopilotPlugin.countFreeSlots(offers, 3));
		assertEquals(Integer.valueOf(6), FlipCopilotPlugin.countFreeSlots(offers, 8));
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
	 * LOGIN_SCREEN/LOGGING_IN, so isNewLogin must say false for both.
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

	// -- isStale: a 'stale' mark once generated_at is more than 300 seconds
	// old --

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
	public void offerChangesAndPinnedBuysKeepTradingDetailsOutOfLogs() throws Exception
	{
		FakeClient client = new FakeClient();
		FlipCopilotPlugin plugin = observingOffers(client);
		RecommendationSession session = (RecommendationSession) getField(plugin, "session");
		ShortlistItem candidate = new Gson().fromJson(
			"{\"item_id\":786451,\"name\":\"Synthetic candidate\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		try (TradingLog log = new TradingLog())
		{
			session.applyResponse(Collections.singletonList(candidate));
			deliver(plugin, client, 6, offer(GrandExchangeOfferState.SELLING, 835219));
			assertEquals(786451, session.pinnedItemId());
			deliver(plugin, client, 7, offer(GrandExchangeOfferState.BOUGHT, 786451));
			assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
			log.assertOmits("835219", "786451", "6", "7", "SELLING", "BOUGHT", "pinned", "Synthetic candidate");
		}
	}

	@Test
	public void offerAcceptAdvancesForAnyPinnedBuyStateAndIgnoresRepeats() throws Exception
	{
		FakeClient client = new FakeClient();
		FlipCopilotPlugin plugin = observingOffers(client);

		RecommendationSession session = (RecommendationSession) getField(plugin, "session");
		ShortlistItem pinned = new com.google.gson.Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		session.applyResponse(Collections.singletonList(pinned));

		// The panel must advance based on the actual pinned item, not on a
		// preceding EMPTY callback. RuneLite need not send EMPTY after startup.
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());

		// A repeated callback does not touch a pin that has since moved on.
		session.applyResponse(Collections.singletonList(new com.google.gson.Gson().fromJson(
			"{\"item_id\":555,\"name\":\"Water rune\",\"buy\":5,\"sell\":6,\"qty\":10,\"net_unit\":1}",
			ShortlistItem.class)));
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(555, session.pinnedItemId());

		// An instant fill can first be reported as BOUGHT rather than BUYING.
		session.startNewSession();
		session.applyResponse(Collections.singletonList(pinned));
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BOUGHT, 554));
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
	}

	private static FlipCopilotPlugin observingOffers(FakeClient client) throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		setField(plugin, "config", unsetOriginConfig());
		setField(plugin, "client", client.asClient());
		return plugin;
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

	/** The settings of an installation with no Server address. */
	private static FlipCopilotConfig unsetOriginConfig()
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

	@SuppressWarnings("unchecked")
	private static GameSession gameSession(FlipCopilotPlugin plugin) throws Exception
	{
		return ((AtomicReference<GameSession>) getField(plugin, "gameSession")).get();
	}

	private static void setField(Object target, String name, Object value) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		field.set(target, value);
	}

	private static FakeOffer offer(GrandExchangeOfferState state, int itemId)
	{
		return new FakeOffer(state, itemId);
	}

	private static final class FakeOffer implements GrandExchangeOffer
	{
		private final GrandExchangeOfferState state;
		private final int itemId;

		private FakeOffer(GrandExchangeOfferState state, int itemId)
		{
			this.state = state;
			this.itemId = itemId;
		}

		@Override public int getQuantitySold() { return 0; }
		@Override public int getItemId() { return itemId; }
		@Override public int getTotalQuantity() { return 10; }
		@Override public long getPrice() { return 100; }
		@Override public long getSpent() { return 0; }
		@Override public GrandExchangeOfferState getState() { return state; }
	}
}
