package com.flipcopilot;

import net.runelite.api.GameState;
import net.runelite.client.RuneLite;
import net.runelite.client.externalplugins.ExternalPluginManager;
import org.junit.Test;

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
}
