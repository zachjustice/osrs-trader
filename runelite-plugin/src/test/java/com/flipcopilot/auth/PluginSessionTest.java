package com.flipcopilot.auth;

import static com.flipcopilot.auth.SessionHarness.DEVICE_A;
import static com.flipcopilot.auth.SessionHarness.DEVICE_B;
import static com.flipcopilot.auth.SessionHarness.LIFETIME_SECONDS;
import static com.flipcopilot.auth.SessionHarness.me;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import com.flipcopilot.auth.SessionHarness.Reply;
import com.flipcopilot.auth.SessionHarness.ScriptedServer;
import com.flipcopilot.auth.SessionHarness.Seen;
import com.flipcopilot.auth.SessionView.Outcome;
import com.flipcopilot.auth.SessionView.Phase;
import java.time.Duration;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import okhttp3.Request;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Connect binds the Sidebar to the Account and Linked device {@code /api/me}
 * names, end to end through {@link SessionHarness}: the real listener, real
 * form and JSON over a scripted loopback server, real OkHttp callbacks, a
 * durable hint file, and hand-driven executors, scheduler and clock.
 */
public class PluginSessionTest
{
	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
	}

	@After
	public void tearDown()
	{
		h.close();
	}

	// --- binding --------------------------------------------------------

	@Test
	public void aNewInstallationSendsNoHintAndBindsWhatApiMeNames() throws Exception
	{
		h.start();
		assertEquals(Phase.DISCONNECTED, h.last().phase());
		assertNull(h.session.authorization());

		SessionView pending = h.connect();
		assertEquals(h.browser.opened.get(0), pending.copyableUrl());
		assertNull("a new installation offers no device hint", h.authorizationParams().get("requested_device_id"));

		h.approve("the-code");
		SessionView connected = h.until(Phase.CONNECTED);

		Seen token = h.server.requests(OkHttpTokenExchange.TOKEN_PATH).get(0);
		assertEquals("authorization_code", token.form.get("grant_type"));
		assertEquals("the-code", token.form.get("code"));
		Seen me = h.server.requests(OkHttpIdentityCheck.ME_PATH).get(0);
		assertEquals("GET", me.method);
		assertEquals("Bearer bearer-1", me.authorization);
		assertNull(me.query);
		assertNull(me.cookie);
		assertEquals("", me.body);

		assertEquals("Op Alpha", connected.accountName());
		assertEquals(DEVICE_A, connected.deviceId());
		assertEquals(h.origin(), connected.origin());
		assertEquals(DEVICE_A, h.hintFor(h.origin()));

		SessionAuthorization auth = h.session.authorization();
		assertNotNull(auth);
		assertEquals(DEVICE_A, auth.identity().deviceId());
		assertEquals("u-1", auth.identity().userId());
		assertEquals(DEVICE_A, auth.credential().linkedDeviceId());
		assertTrue(h.session.isCurrent(auth));
	}

	@Test
	public void reauthorizationOffersTheVerifiedDeviceAsTheHint() throws Exception
	{
		h.hints.remember(ServerOrigin.parse(h.origin()).url().toString(), DEVICE_A);
		h.start();
		assertEquals(Phase.RECONNECT_REQUIRED, h.last().phase());

		h.connectAndApprove(Phase.CONNECTED);

		assertEquals(DEVICE_A, h.authorizationParams().get("requested_device_id"));
		assertEquals(DEVICE_A, h.last().deviceId());
		assertEquals(DEVICE_A, h.hintFor(h.origin()));
	}

	@Test
	public void aRefusedHintIsSurfacedAsADeviceChangeAndNothingIsBound() throws Exception
	{
		h.hints.remember(ServerOrigin.parse(h.origin()).url().toString(), DEVICE_A);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_B)));
		h.start();

		SessionView changed = h.connectAndApprove(Phase.DEVICE_CHANGED);

		assertEquals(DEVICE_A, changed.previousDeviceId());
		assertEquals(DEVICE_B, changed.deviceId());
		assertNull("no personal request runs under an unaccepted device", h.session.authorization());
		assertEquals("the remembered device is untouched", DEVICE_A, h.hintFor(h.origin()));

		h.session.acceptDeviceChange();
		SessionView connected = h.until(Phase.CONNECTED);
		assertEquals(DEVICE_B, connected.deviceId());
		assertEquals(DEVICE_B, h.hintFor(h.origin()));
		assertEquals(DEVICE_B, h.session.authorization().identity().deviceId());
	}

	@Test
	public void keepingTheOldDeviceDropsTheNewCredential() throws Exception
	{
		h.hints.remember(ServerOrigin.parse(h.origin()).url().toString(), DEVICE_A);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_B)));
		h.start();
		h.connectAndApprove(Phase.DEVICE_CHANGED);

		h.session.keepDevice();
		SessionView kept = h.until(Phase.RECONNECT_REQUIRED);

		assertEquals(Outcome.DEVICE_KEPT, kept.outcome());
		assertNull(h.session.authorization());
		assertEquals(DEVICE_A, h.hintFor(h.origin()));
		h.connect();
		assertEquals("the next Connect still offers the kept device", DEVICE_A,
			h.authorizationParams().get("requested_device_id"));
	}

	@Test
	public void malformedIncompleteOrNonPluginIdentityIsRejected() throws Exception
	{
		String[] bodies = {
			"not json",
			"{}",
			me("u-1", "Op", "active", DEVICE_A).replace("\"plugin\"", "\"browser\""),
			me("u-1", "Op", "active", DEVICE_A).replace(",\"device_id\":\"" + DEVICE_A + "\"", ""),
			me("u-1", "Op", "active", DEVICE_A).replace("\"" + DEVICE_A + "\"", "null"),
			me("u-1", "Op", "active", "not-a-uuid"),
			me("", "Op", "active", DEVICE_A),
			me("u-1", "Op", "suspended", DEVICE_A),
			me("u-1", "Op", "active", DEVICE_A).replace("\"status\":\"active\",", ""),
		};
		h.start();
		for (String body : bodies)
		{
			h.server.script(OkHttpIdentityCheck.ME_PATH, new Reply(200, body));
			h.connect();
			h.approve("code");
			SessionView rejected = h.until(view -> view.outcome() == Outcome.IDENTITY_REJECTED);
			assertEquals(body, Phase.DISCONNECTED, rejected.phase());
			assertNull(body, rejected.accountName());
			assertNull(body, h.session.authorization());
			assertNull(body, h.hintFor(h.origin()));
			h.views.clear();
		}
	}

	@Test
	public void aPendingOrDisabledAccountBindsButPausesPersonalWork() throws Exception
	{
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op", "pending", DEVICE_A)));
		h.start();

		SessionView paused = h.connectAndApprove(Phase.PAUSED);

		assertEquals(PluginIdentity.AccountStatus.PENDING, paused.accountStatus());
		assertEquals("Op", paused.accountName());
		assertNull(h.session.authorization());
		assertEquals("the device is verified even while paused", DEVICE_A, h.hintFor(h.origin()));

		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op", "active", DEVICE_A)));
		h.session.recheck();
		h.until(Phase.CONNECTED);
		assertNotNull(h.session.authorization());
		assertEquals(2, h.server.requests(OkHttpIdentityCheck.ME_PATH).size());
		assertEquals("a recheck needs no Browser", 1, h.browser.opened.size());
	}

	@Test
	public void aForbiddenPersonalRequestPausesAndRecheckResumes() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();

		h.session.reportForbidden(auth);
		h.settle();
		assertEquals(Phase.PAUSED, h.last().phase());
		assertEquals("Op Alpha", h.last().accountName());
		assertNull(h.session.authorization());

		h.session.recheck();
		h.until(Phase.CONNECTED);
		assertEquals("Bearer bearer-1", h.server.requests(OkHttpIdentityCheck.ME_PATH).get(1).authorization);
	}

	@Test
	public void overlappingPersonalRepliesCannotApplyAfterA403ButA401Renews() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization forbidden = h.session.authorization();
		SessionAuthorization successful = h.session.authorization();
		SessionAuthorization unauthorized = h.session.authorization();

		h.session.reportForbidden(forbidden);
		h.settle();
		assertEquals(Phase.PAUSED, h.last().phase());
		assertFalse("the overlapping success must not apply", h.session.isCurrent(successful));
		assertNull(h.session.authorization());

		h.session.reportUnauthorized(unauthorized);
		h.until(Phase.CONNECTED);
		assertEquals("the overlapping 401 renews once", 1, h.refreshes.get());
		assertNotNull(h.session.authorization());
	}

	// --- outcomes -------------------------------------------------------

	@Test
	public void deniedTimedOutCancelledAndFailedAttemptsAreDistinct() throws Exception
	{
		h.start();

		h.connect();
		h.deny();
		assertEquals(Outcome.DENIED, h.until(view -> view.outcome() != Outcome.NONE).outcome());

		h.connect();
		h.scheduler.fireLast();
		assertEquals(Outcome.TIMED_OUT, h.until(view -> view.outcome() != Outcome.NONE).outcome());

		h.connect();
		h.session.cancel();
		assertEquals(Outcome.CANCELLED, h.until(view -> view.outcome() != Outcome.NONE).outcome());

		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(400, "{\"error\":\"invalid_grant\"}"));
		h.connect();
		h.approve("code");
		assertEquals(Outcome.FAILED, h.until(view -> view.outcome() != Outcome.NONE).outcome());

		assertEquals(Phase.DISCONNECTED, h.last().phase());
		assertNull(h.session.authorization());
		assertTrue(h.server.requests(OkHttpIdentityCheck.ME_PATH).isEmpty());
	}

	@Test
	public void anIdentityReadThatCannotReachTheServerFailsWithoutBinding() throws Exception
	{
		h.server.script(OkHttpIdentityCheck.ME_PATH, new Reply(503, "{}"));
		h.start();
		h.connect();
		h.approve("code");
		SessionView failed = h.until(view -> view.outcome() != Outcome.NONE);
		assertEquals(Outcome.FAILED, failed.outcome());
		assertNull(h.session.authorization());
		assertNull(h.hintFor(h.origin()));
	}

	// --- late results ---------------------------------------------------

	@Test
	public void aLateIdentityAfterCancelIsIgnored() throws Exception
	{
		h.identityIgnoresCancel = true;
		Reply held = new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_A));
		held.hold = new CountDownLatch(1);
		h.server.script(OkHttpIdentityCheck.ME_PATH, held);
		h.start();
		h.connect();
		h.approve("code");
		h.untilRequested(OkHttpIdentityCheck.ME_PATH, 1);

		h.session.cancel();
		h.settle();
		assertEquals(Outcome.CANCELLED, h.last().outcome());
		int viewsAfterCancel = h.views.size();

		held.hold.countDown();
		assertTrue("the late reply still lands", h.work.runNext(Duration.ofSeconds(20)));
		h.settle();

		assertEquals(viewsAfterCancel, h.views.size());
		assertEquals(Phase.DISCONNECTED, h.last().phase());
		assertNull(h.session.authorization());
		assertNull(h.hintFor(h.origin()));
	}

	@Test
	public void shutdownOfAConnectedRenewalIsTerminalAndALateIdentityCannotReconnect() throws Exception
	{
		h.identityIgnoresCancel = true;
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();
		Reply held = new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_A));
		held.hold = new CountDownLatch(1);
		h.server.script(OkHttpIdentityCheck.ME_PATH, held);
		h.session.reportUnauthorized(auth);
		h.untilRequested(OkHttpIdentityCheck.ME_PATH, 2);

		h.session.shutdown();
		SessionView stopped = h.session.view();
		assertEquals(Phase.STOPPED, stopped.phase());
		assertNull(stopped.accountId());
		assertNull(stopped.deviceId());
		assertFalse(stopped.renewing());

		held.hold.countDown();
		assertTrue("the late reply still lands", h.work.runNext(Duration.ofSeconds(20)));
		h.settle();
		h.session.reportForbidden(auth);
		h.session.recheck();
		h.settle();

		assertEquals(Phase.STOPPED, h.session.view().phase());
		assertNull(h.session.view().deviceId());
		assertNull(h.session.authorization());
		assertFalse(h.session.isCurrent(auth));
	}

	@Test
	public void shutdownWaitsForAnAlreadyDeliveringSnapshot() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.session.reportForbidden(h.session.authorization());
		h.work.runAll();

		Thread shutdown = new Thread(h.session::shutdown);
		h.beforeDelivery = () -> {
			shutdown.start();
			long deadline = System.nanoTime() + Duration.ofSeconds(5).toNanos();
			while (shutdown.isAlive() && shutdown.getState() != Thread.State.BLOCKED
				&& System.nanoTime() < deadline)
			{
				Thread.yield();
			}
			assertEquals(Phase.PAUSED, h.session.view().phase());
		};
		h.ui.runNext(Duration.ofSeconds(5));
		h.beforeDelivery = () -> { };
		shutdown.join(5000);
		assertFalse(shutdown.isAlive());
		h.ui.runAll();
		assertEquals(Phase.STOPPED, h.last().phase());
	}

	@Test
	public void shutdownSuppressesQueuedSnapshotsButPublishesStopped() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();
		int delivered = h.views.size();

		h.session.reportForbidden(auth);
		h.work.runAll();
		h.session.shutdown();
		assertEquals("the paused and stopped snapshots wait for the UI executor", 2, h.ui.queue.size());

		h.ui.runAll();
		assertEquals("the queued paused snapshot is suppressed during teardown", delivered + 1, h.views.size());
		assertEquals(Phase.STOPPED, h.last().phase());
		assertNull(h.last().accountId());
		assertNull(h.session.authorization());
	}

	@Test
	public void queuedStartOverDoesNotForgetTheHintAfterShutdown() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		assertEquals(DEVICE_A, h.hintFor(h.origin()));

		h.session.startOver();
		h.session.shutdown();
		h.work.runAll();

		assertEquals("shutdown leaves the remembered device for the next Plugin start", DEVICE_A, h.hintFor(h.origin()));
		assertEquals(Phase.STOPPED, h.session.view().phase());
	}

	@Test
	public void aLateIdentityFromASupersededAttemptIsIgnored() throws Exception
	{
		h.identityIgnoresCancel = true;
		Reply held = new Reply(200, me("u-old", "Old", "active", DEVICE_B));
		held.hold = new CountDownLatch(1);
		h.server.script(OkHttpIdentityCheck.ME_PATH, held);
		h.start();
		h.connect();
		h.approve("first");
		h.untilRequested(OkHttpIdentityCheck.ME_PATH, 1);

		h.connect();
		held.hold.countDown();
		assertTrue(h.work.runNext(Duration.ofSeconds(20)));
		h.settle();
		assertEquals("the late reply leaves the new attempt pending", Phase.AWAITING_BROWSER, h.last().phase());
		assertNull(h.session.authorization());

		h.approve("second");
		SessionView connected = h.until(Phase.CONNECTED);
		assertEquals(DEVICE_A, connected.deviceId());
		assertEquals("u-1", h.session.authorization().identity().userId());
	}

	@Test
	public void aCallbackAfterCancelExchangesNothing() throws Exception
	{
		h.start();
		h.connect();
		String redirect = h.authorizationParams().get("redirect_uri");
		String state = h.authorizationParams().get("state");
		h.session.cancel();
		h.settle();

		try
		{
			AuthorizationHarness.get(redirect, "/callback?code=late&state=" + AuthorizationHarness.enc(state));
		}
		catch (java.io.IOException closed)
		{
			// the listener is gone, which is the point
		}
		h.settle();
		assertTrue(h.server.requests(OkHttpTokenExchange.TOKEN_PATH).isEmpty());
		assertEquals(Outcome.CANCELLED, h.last().outcome());
	}

	// --- exits ----------------------------------------------------------

	@Test
	public void a401RenewsOnceAndALate401CannotSignOutItsSuccessor() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();
		int meCalls = h.server.requests(OkHttpIdentityCheck.ME_PATH).size();
		int tokenCalls = h.server.requests(OkHttpTokenExchange.TOKEN_PATH).size();

		h.session.reportUnauthorized(auth);
		h.until(Phase.CONNECTED);

		assertEquals(Phase.CONNECTED, h.last().phase());
		assertEquals("Op Alpha", h.last().accountName());
		assertNotNull(h.session.authorization());
		assertFalse(h.session.isCurrent(auth));
		assertEquals(meCalls + 1, h.server.requests(OkHttpIdentityCheck.ME_PATH).size());
		assertEquals(tokenCalls + 1, h.server.requests(OkHttpTokenExchange.TOKEN_PATH).size());
		assertEquals(1, h.browser.opened.size());
		assertEquals("the device stays remembered", DEVICE_A, h.hintFor(h.origin()));

		int views = h.views.size();
		h.session.reportUnauthorized(auth);
		h.settle();
		assertEquals("a stale 401 changes nothing", views, h.views.size());
		assertNotNull(h.session.authorization());
	}

	// --- log out --------------------------------------------------------

	@Test
	public void onlineLogoutClearsLocallyThenRevokesTheSavedFamilyWithoutBearerCsrfOrCookie() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();
		long before = h.last().generation();
		String saved = h.saved(h.origin()).refreshToken();

		h.session.logout();
		h.work.runAll();

		assertNull(h.session.authorization());
		assertFalse(h.session.isCurrent(auth));
		assertTrue(h.session.view().generation() > before);
		assertEquals("the Sidebar has not yet delivered logout", Phase.CONNECTED, h.last().phase());
		h.ui.runAll();
		assertEquals(Phase.RECONNECT_REQUIRED, h.last().phase());
		assertEquals(Outcome.LOGGED_OUT, h.last().outcome());
		assertNull(h.last().accountName());
		h.work.runAll();
		assertEquals("nothing goes out before the credential is off disk", 0, h.revokeStarts.get());
		assertEquals(0, h.server.requests(OkHttpTokenRevocation.REVOKE_PATH).size());

		h.storage.runAll();
		h.work.runAll();
		assertEquals(1, h.revokeStarts.get());
		assertNull("the saved credential is gone", h.saved(h.origin()));
		h.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);
		Seen revoke = h.server.requests(OkHttpTokenRevocation.REVOKE_PATH).get(0);
		assertEquals("POST", revoke.method);
		assertEquals(java.util.Map.of("client_id", "flip-runelite", "token", saved, "token_type_hint", "refresh_token"),
			revoke.form);
		assertNull("the refresh credential is the only credential", revoke.authorization);
		assertNull(revoke.query);
		assertNull(revoke.cookie);
		assertNull(revoke.csrfToken);
		h.settle();
		assertEquals(Outcome.LOGGED_OUT, h.last().outcome());
		assertEquals("the bearer is not sent as well", 0, h.logoutStarts.get());
		assertTrue("the shared family is revoked", h.server.liveRefresh.isEmpty());
		assertEquals(DEVICE_A, h.hintFor(h.origin()));
	}

	@Test
	public void offlineLogoutSaysTheServerSessionMayStillBeLiveAndStaysLoggedOut() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.server.close();

		h.session.logout();
		SessionView view = h.until(v -> v.outcome() == Outcome.LOGOUT_UNCONFIRMED);

		assertEquals(Phase.RECONNECT_REQUIRED, view.phase());
		assertNull(h.session.authorization());
	}

	@Test
	public void aRefusedLogoutIsUnconfirmedButNeverReenablesTraffic() throws Exception
	{
		h.server.script(OkHttpTokenRevocation.REVOKE_PATH, new Reply(500, "{}"));
		h.start();
		h.connectAndApprove(Phase.CONNECTED);

		h.session.logout();
		h.until(v -> v.outcome() == Outcome.LOGOUT_UNCONFIRMED);

		assertNull(h.session.authorization());
	}

	@Test
	public void aLateLogoutFailureAfterAnotherConnectChangesNothing() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply slow = new Reply(500, "{}");
		slow.hold = hold;
		h.server.script(OkHttpTokenRevocation.REVOKE_PATH, slow);
		h.start();
		h.connectAndApprove(Phase.CONNECTED);

		h.session.logout();
		h.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);
		h.connect();
		hold.countDown();
		int views = h.views.size();
		String hint = h.hintFor(h.origin());
		assertTrue("the late logout callback still lands", h.work.runNext(Duration.ofSeconds(20)));
		h.settle();

		assertEquals(Phase.AWAITING_BROWSER, h.last().phase());
		assertEquals(views, h.views.size());
		assertNull(h.session.authorization());
		assertEquals("the late callback leaves the durable hint alone", hint, h.hintFor(h.origin()));
	}

	@Test
	public void aLateIdentityAfterLogoutChangesNothing() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply slow = new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_A));
		slow.hold = hold;
		h.server.script(OkHttpIdentityCheck.ME_PATH, slow);
		h.server.byDefault(OkHttpSessionLogout.LOGOUT_PATH, new Reply(200, "{}"));
		h.identityIgnoresCancel = true;
		h.start();
		h.connect();
		h.approve("code");
		h.untilRequested(OkHttpIdentityCheck.ME_PATH, 1);

		h.session.logout();
		h.settle();
		hold.countDown();
		int views = h.views.size();
		assertTrue("the late identity callback still lands", h.work.runNext(Duration.ofSeconds(20)));
		h.settle();

		assertEquals(views, h.views.size());
		assertEquals(Outcome.LOGGED_OUT, h.last().outcome());
		assertNull(h.session.authorization());
		assertNull("nothing durable written by the late reply", h.hintFor(h.origin()));
	}

	@Test
	public void connectAfterLogoutOffersTheSameDeviceHint() throws Exception
	{
		h.server.byDefault(OkHttpSessionLogout.LOGOUT_PATH, new Reply(200, "{}"));
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.session.logout();
		h.until(v -> v.outcome() == Outcome.LOGGED_OUT);
		h.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);

		h.connectAndApprove(Phase.CONNECTED);

		assertEquals(DEVICE_A, h.authorizationParams().get("requested_device_id"));
		assertEquals(DEVICE_A, h.last().deviceId());
		assertEquals(DEVICE_A, h.hintFor(h.origin()));
	}

	@Test
	public void startOverForgetsTheOldDeviceHintBeforeConnectingAgain() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);

		h.session.startOver();
		h.until(Phase.DISCONNECTED);
		assertNull("Start over removes the old device hint", h.hintFor(h.origin()));

		h.connect();
		assertNull("the new request does not reauthorize the old device", h.authorizationParams().get("requested_device_id"));
		h.approve("code-fresh");
		h.until(Phase.CONNECTED);
		assertNotNull("the fresh connection can make personal requests", h.session.authorization());
	}

	@Test
	public void startOverAfterLogoutCanCompleteAFreshConnection() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.session.logout();
		h.until(v -> v.outcome() == Outcome.LOGGED_OUT);

		h.connect();
		h.deny();
		h.until(Phase.RECONNECT_REQUIRED);
		h.session.startOver();
		h.until(Phase.DISCONNECTED);
		assertNull(h.hintFor(h.origin()));

		h.connect();
		assertNull(h.authorizationParams().get("requested_device_id"));
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_B)));
		h.approve("code-fresh");
		h.until(Phase.CONNECTED);
		assertNotNull(h.session.authorization());
		assertEquals(DEVICE_B, h.last().deviceId());
		assertEquals(DEVICE_B, h.hintFor(h.origin()));
		assertEquals(DEVICE_B, h.saved(h.origin()).deviceId());
	}

	@Test
	public void logoutWithoutACredentialMakesNoRequest() throws Exception
	{
		h.start();
		h.connect();

		h.session.logout();
		h.until(v -> v.outcome() == Outcome.LOGOUT_UNCONFIRMED);

		assertEquals(Phase.DISCONNECTED, h.last().phase());
		assertEquals(0, h.server.requests(OkHttpSessionLogout.LOGOUT_PATH).size());
	}

	@Test
	public void aRevokedCredentialAtApiMeAsksForReconnect() throws Exception
	{
		h.server.script(OkHttpIdentityCheck.ME_PATH, new Reply(401,
			"{\"detail\":\"A valid Plugin bearer token is required.\",\"code\":\"authentication_required\"}"));
		h.start();
		h.connect();
		h.approve("code");
		SessionView view = h.until(Phase.RECONNECT_REQUIRED);
		assertEquals(Outcome.SIGNED_OUT, view.outcome());
		assertNull(h.session.authorization());
		assertEquals(1, h.server.requests(OkHttpIdentityCheck.ME_PATH).size());
	}

	@Test
	public void expiryRenewsBeforeItsFixedLifetime() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		assertEquals(Duration.ofSeconds(LIFETIME_SECONDS - 60), h.scheduler.delays.get(h.scheduler.delays.size() - 1));

		h.clock.now += LIFETIME_SECONDS * 1000 - 60_001;
		assertNotNull(h.session.authorization());
		h.clock.now += 1;
		assertNull("a request at the renewal point gets no old bearer", h.session.authorization());
		h.until(Phase.CONNECTED);
		assertNotNull(h.session.authorization());
	}

	@Test
	public void theRenewalTimerReconnectsWithoutARequest() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.clock.now += LIFETIME_SECONDS * 1000;
		h.scheduler.fireLast();
		SessionView view = h.until(Phase.CONNECTED);
		assertEquals(Outcome.NONE, view.outcome());
		assertEquals(1, h.refreshes.get());
	}

	@Test
	public void aRestartResumesTheSavedConnectionWithoutTheBrowser() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization before = h.session.authorization();
		h.session.shutdown();
		assertNull(h.session.authorization());
		assertFalse(h.session.isCurrent(before));

		h.start();
		SessionView resumed = h.until(Phase.CONNECTED);
		assertEquals(DEVICE_A, resumed.deviceId());
		assertEquals("no Browser approval", 1, h.browser.opened.size());
		assertEquals("refresh_token", h.server.requests(OkHttpTokenExchange.TOKEN_PATH).get(1).form.get("grant_type"));
		assertEquals("Bearer bearer-2", h.server.requests(OkHttpIdentityCheck.ME_PATH).get(1).authorization);
		assertFalse(h.session.isCurrent(before));
	}

	// --- origins --------------------------------------------------------

	@Test
	public void changingTheOriginClearsTheCredentialAndSelectsAnotherIdentity() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization before = h.session.authorization();
		long generation = h.last().generation();

		try (ScriptedServer other = new ScriptedServer())
		{
			h.session.configure(other.origin());
			h.settle();

			SessionView view = h.last();
			assertEquals(Phase.DISCONNECTED, view.phase());
			assertEquals(other.origin(), view.origin());
			assertTrue(view.generation() > generation);
			assertNull(view.accountName());
			assertNull(h.session.authorization());
			assertFalse(h.session.isCurrent(before));
			assertNull("the other origin has no device of its own yet", h.hintFor(other.origin()));
			assertEquals("the first origin's device is kept for it", DEVICE_A, h.hintFor(h.origin()));

			h.session.configure(h.origin());
			SessionView back = h.until(Phase.CONNECTED);
			assertEquals("back on the first origin, its saved connection resumes", DEVICE_A, back.deviceId());
			assertEquals("without the Browser", 1, h.browser.opened.size());
			assertTrue("the other origin was sent nothing", other.seen.isEmpty());
		}
	}

	@Test
	public void anEquivalentSpellingIsNotAChange() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();
		int views = h.views.size();

		h.session.configure(" HTTP://127.0.0.1:" + h.server.server.getAddress().getPort() + "/ ");
		h.settle();

		assertEquals(views, h.views.size());
		assertTrue(h.session.isCurrent(auth));
		assertNotNull(h.session.authorization());
	}

	@Test
	public void anInvalidOriginRefusesConnectAndAnEmptyOneIsDisconnectedWithNoOrigin() throws Exception
	{
		h.start("http://flip.example");
		assertEquals(Phase.INVALID_ORIGIN, h.last().phase());
		assertNotNull(h.last().originError());
		assertFalse(h.last().originError().contains("flip.example"));

		h.session.connect();
		h.settle();
		assertTrue(h.bound.isEmpty());
		assertTrue(h.browser.opened.isEmpty());

		h.session.configure("");
		h.settle();
		assertEquals(Phase.DISCONNECTED, h.last().phase());
		assertNull(h.last().origin());
		h.session.connect();
		h.settle();
		assertTrue(h.browser.opened.isEmpty());
		assertNull(h.session.authorization());
	}

	@Test
	public void aPersonalRequestIsSignedOnlyForTheConfiguredOrigin() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();

		Request own = auth.sign(new Request.Builder().url(h.origin() + "/api/slots").build());
		assertEquals("Bearer bearer-1", own.header("Authorization"));
		for (String elsewhere : new String[] {"https://127.0.0.1:" + h.server.server.getAddress().getPort() + "/api/slots",
			"http://127.0.0.1:1/api/slots", "http://[::1]:" + h.server.server.getAddress().getPort() + "/api/slots",
			"https://evil.example/api/slots"})
		{
			try
			{
				auth.sign(new Request.Builder().url(elsewhere).build());
				fail("signed " + elsewhere);
			}
			catch (IllegalArgumentException expected)
			{
				// refused
			}
		}
		assertTrue(auth.credential().toString().contains(h.origin()));
		assertFalse(auth.credential().toString().contains("bearer-1"));
	}

	@Test
	public void theIdentityReadRefusesACrossOriginRedirect() throws Exception
	{
		try (ScriptedServer evil = new ScriptedServer())
		{
			evil.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-evil", "Evil", "active", DEVICE_B)));
			h.server.script(OkHttpIdentityCheck.ME_PATH,
				new Reply(302, "").header("Location", evil.origin() + OkHttpIdentityCheck.ME_PATH));
			h.start();
			h.connect();
			h.approve("code");
			SessionView failed = h.until(view -> view.outcome() != Outcome.NONE);

			assertEquals(Outcome.FAILED, failed.outcome());
			assertTrue("the bearer never left the configured origin", evil.seen.isEmpty());
			assertNull(h.session.authorization());
		}
	}

	// --- threads and safety ---------------------------------------------

	@Test
	public void operatorActionsRunOnTheWorkExecutorAndViewsOnTheSidebarThread() throws Exception
	{
		h.start();
		h.session.connect();
		assertTrue("Connect binds nothing on the calling thread", h.bound.isEmpty());
		assertTrue(h.browser.opened.isEmpty());
		h.work.runAll();
		assertTrue("Browser waits for the storage read", h.bound.isEmpty());
		h.storage.runAll();
		h.work.runAll();
		assertFalse(h.bound.isEmpty());
		assertTrue("the Browser opens on a background hop", h.browser.opened.size() <= 1);
		h.approve("code");
		h.until(Phase.CONNECTED);

		assertFalse(h.viewsOnUi.isEmpty());
		assertFalse("every Sidebar change ran on the ui executor", h.viewsOnUi.contains(false));
	}

	@Test
	public void connectPublishesACancellableViewWhileTheBaselineReadIsHeld() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);

		h.storage.held = true;
		h.session.connect();
		h.work.runAll();
		h.ui.runAll();
		SessionView waiting = h.last();
		assertEquals(Phase.AWAITING_BROWSER, waiting.phase());
		assertNull("the Browser URL waits for the baseline read", waiting.copyableUrl());
		assertNull("the replaced credential is no longer usable", h.session.authorization());
		assertTrue("the baseline read remains held", h.storage.queue.size() > 0);

		h.session.cancel();
		h.work.runAll();
		h.ui.runAll();
		assertEquals(Phase.RECONNECT_REQUIRED, h.last().phase());
		assertEquals(Outcome.CANCELLED, h.last().outcome());

		h.storage.held = false;
		h.settle();
		assertTrue("a cancelled attempt never opens the Browser", h.browser.opened.size() == 1);
	}

	@Test
	public void nothingInTheSessionCanReachTheGameOrAGrandExchangePrompt()
	{
		for (Class<?> type : new Class<?>[] {PluginSession.class, BrowserAuthorization.class, OkHttpIdentityCheck.class,
			OkHttpTokenExchange.class, SessionAuthorization.class, SessionView.class, CallbackListener.class})
		{
			for (java.lang.reflect.Field field : type.getDeclaredFields())
			{
				assertGameFree(type + "." + field.getName(), field.getType());
			}
			for (java.lang.reflect.Constructor<?> constructor : type.getDeclaredConstructors())
			{
				for (Class<?> parameter : constructor.getParameterTypes())
				{
					assertGameFree(type + " constructor", parameter);
				}
			}
			for (java.lang.reflect.Method method : type.getDeclaredMethods())
			{
				for (Class<?> parameter : method.getParameterTypes())
				{
					assertGameFree(type + "." + method.getName(), parameter);
				}
			}
		}
	}

	private static void assertGameFree(String where, Class<?> type)
	{
		String name = type.getName();
		assertFalse(where + " reaches " + name, name.startsWith("net.runelite.api.")
			|| name.startsWith("com.flipcopilot.fill.") || name.equals("net.runelite.client.callback.ClientThread"));
	}

	@Test
	public void viewsListEveryStateTheSidebarShows() throws Exception
	{
		h.start();
		List<SessionView> seen = h.views;
		h.connectAndApprove(Phase.CONNECTED);
		boolean awaiting = false;
		boolean finishing = false;
		for (SessionView view : seen)
		{
			awaiting |= view.phase() == Phase.AWAITING_BROWSER && view.copyableUrl() != null;
			finishing |= view.phase() == Phase.FINISHING && view.copyableUrl() == null;
		}
		assertTrue(awaiting);
		assertTrue(finishing);
		assertNull("only a pending approval carries the URL", h.last().copyableUrl());
	}
}
