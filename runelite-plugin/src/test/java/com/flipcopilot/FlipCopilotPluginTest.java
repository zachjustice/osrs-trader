package com.flipcopilot;

import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.RuneLite;
import net.runelite.client.externalplugins.ExternalPluginManager;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.ShortlistItem;
import java.lang.reflect.Field;
import java.util.Collections;
import java.util.Set;
import javax.swing.SwingUtilities;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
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

		RecommendationSession session = (RecommendationSession) getField(plugin, "session");
		ShortlistItem pinned = new com.google.gson.Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		session.applyResponse(Collections.singletonList(pinned));

		// A slot already active when the plugin starts is disarmed. A BUYING
		// callback alone must not manufacture an accept decision.
	deliver(plugin, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(0, api.decisionCount);

		// Only an observed EMPTY callback arms the slot for the next genuine
		// EMPTY -> BUYING transition.
		deliver(plugin, 0, offer(GrandExchangeOfferState.EMPTY, 554));
		deliver(plugin, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(1, api.decisionCount);

		// RuneLite may report the same active offer repeatedly. It is not a
		// second operator action until the slot has become EMPTY again.
		deliver(plugin, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(1, api.decisionCount);

		// Re-arming after EMPTY permits exactly one new transition.
		session.applyResponse(Collections.singletonList(pinned));
		deliver(plugin, 0, offer(GrandExchangeOfferState.EMPTY, 554));
		deliver(plugin, 0, offer(GrandExchangeOfferState.BUYING, 554));
		assertEquals(2, api.decisionCount);
	}

	private static void deliver(FlipCopilotPlugin plugin, int slot, GrandExchangeOffer offer) throws Exception
	{
		GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
		event.setSlot(slot);
		event.setOffer(offer);
		plugin.onGrandExchangeOfferChanged(event);
		SwingUtilities.invokeAndWait(() -> { });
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
