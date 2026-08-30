package com.flipcopilot;

import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.RuneLite;
import net.runelite.client.externalplugins.ExternalPluginManager;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.ShortlistItem;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.Collections;
import java.util.Set;
import javax.swing.SwingUtilities;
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
	public static void main(String[] args) throws Exception
	{
		ExternalPluginManager.loadBuiltin(FlipCopilotPlugin.class);
		RuneLite.main(args);
	}

	// -- isNewLogin: plans/recommendation-query-layer.md Change 3, "Clear
	// [the skip set] at login... A world hop must NOT clear the skip list."
	// isNewLogin is the shared test FlipCopilotPlugin.onGameStateChanged
	// uses for both the Stats card's session start and the recommendations
	// session reset, so covering it here covers both call sites at once. --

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
	 * leg's `previous` is LOADING (sometimes observed as HOPPING itself, if
	 * the hop event fires before LOADING lands) -- neither matches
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
	public void offerAcceptRequiresEmptyThenBuyingAndIgnoresRepeatedBuying() throws Exception
	{
		FlipCopilotPlugin plugin = new FlipCopilotPlugin();
		RecordingApiClient api = new RecordingApiClient();
		setField(plugin, "apiClient", api);
		setField(plugin, "decisionReporter", new DecisionReporter(api));
		setField(plugin, "currentRunId", Long.valueOf(1234));
		FakeClient client = new FakeClient();
		setField(plugin, "client", client.asClient());

		RecommendationSession session = (RecommendationSession) getField(plugin, "session");
		ShortlistItem pinned = new com.google.gson.Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		session.applyResponse(Collections.singletonList(pinned));

		// A slot already active when the plugin starts is disarmed. A BUYING
		// callback alone must not manufacture an accept decision.
	deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(0, api.decisionCount);

		// Only an observed EMPTY callback arms the slot for the next genuine
		// EMPTY -> BUYING transition.
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.EMPTY, 554));
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(1, api.decisionCount);

		// RuneLite may report the same active offer repeatedly. It is not a
		// second operator action until the slot has become EMPTY again.
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(1, api.decisionCount);

		// Re-arming after EMPTY permits exactly one new transition.
		session.applyResponse(Collections.singletonList(pinned));
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.EMPTY, 554));
		deliver(plugin, client, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(2, api.decisionCount);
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
		@Override public int getPrice() { return 100; }
		@Override public int getSpent() { return 0; }
		@Override public GrandExchangeOfferState getState() { return state; }
	}

	private static final class RecordingApiClient extends FlipApiClient
	{
		private int decisionCount;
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
			RecommendationsCallback callback)
		{
			// The event handler's recommendation refresh is intentionally a
			// no-op in this client-free test.
		}

		@Override
		public void postDecision(long runId, int itemId, String action, int buy, int sell, int qty, double netUnit, PostDecisionCallback callback)
		{
			decisionCount++;
			callback.onSuccess();
		}
	}
}
