package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertThrows;

import com.qualityflippingalgorithm.auth.AuthorizationStatus.Phase;
import java.util.List;
import java.util.function.LongFunction;
import org.junit.Test;

/** Each phase's factory builds only the payload that phase promises. */
public class AuthorizationStatusTest
{
	private static final AccessToken TOKEN = new AccessToken("bearer", 3600, "recommendations:read");

	@Test
	public void eachFactoryCarriesOnlyItsPhasePayload()
	{
		AuthorizationStatus awaiting = AuthorizationStatus.awaitingBrowser(3, "https://flip.example/authorize");
		assertEquals(Phase.AWAITING_BROWSER, awaiting.phase());
		assertEquals(3, awaiting.attempt());
		assertEquals("https://flip.example/authorize", awaiting.copyableUrl());
		assertNull(awaiting.token());

		AuthorizationStatus authorized = AuthorizationStatus.authorized(3, TOKEN);
		assertEquals(Phase.AUTHORIZED, authorized.phase());
		assertSame(TOKEN, authorized.token());
		assertNull(authorized.copyableUrl());

		AuthorizationStatus bindFailed = AuthorizationStatus.bindFailed();
		assertEquals(Phase.BIND_FAILED, bindFailed.phase());
		assertEquals(0, bindFailed.attempt());

		for (AuthorizationStatus status : List.of(AuthorizationStatus.exchanging(3), AuthorizationStatus.denied(3),
			AuthorizationStatus.refused(3), AuthorizationStatus.timedOut(3), AuthorizationStatus.cancelled(3),
			AuthorizationStatus.exchangeFailed(3), awaiting, authorized, bindFailed))
		{
			assertNull(status.toString(), AuthorizationHarness.payloadMismatch(status));
		}
	}

	@Test
	public void awaitingBrowserNeedsACopyableUrl()
	{
		assertThrows(NullPointerException.class, () -> AuthorizationStatus.awaitingBrowser(1, null));
		assertThrows(IllegalArgumentException.class, () -> AuthorizationStatus.awaitingBrowser(1, ""));
	}

	@Test
	public void authorizedNeedsAToken()
	{
		assertThrows(NullPointerException.class, () -> AuthorizationStatus.authorized(1, null));
	}

	@Test
	public void everyAttemptPhaseNeedsAnAttempt()
	{
		List<LongFunction<AuthorizationStatus>> factories = List.of(
			id -> AuthorizationStatus.awaitingBrowser(id, "https://flip.example/authorize"),
			AuthorizationStatus::exchanging,
			id -> AuthorizationStatus.authorized(id, TOKEN),
			AuthorizationStatus::denied,
			AuthorizationStatus::refused,
			AuthorizationStatus::timedOut,
			AuthorizationStatus::cancelled,
			AuthorizationStatus::exchangeFailed);
		for (LongFunction<AuthorizationStatus> factory : factories)
		{
			assertThrows(IllegalArgumentException.class, () -> factory.apply(0));
			assertThrows(IllegalArgumentException.class, () -> factory.apply(-1));
		}
	}
}
