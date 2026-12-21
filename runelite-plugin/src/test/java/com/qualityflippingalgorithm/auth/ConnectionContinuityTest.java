package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.*;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;

import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import java.nio.file.Path;
import java.time.Duration;
import org.junit.After;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/** Connection lifecycle through the real refresh and identity HTTP boundaries. */
public class ConnectionContinuityTest
{
	@Rule public final TemporaryFolder temp = new TemporaryFolder();
	private SessionHarness h;

	@After public void close()
	{
		if (h != null) h.close();
	}

	private void connected() throws Exception
	{
		Path file = temp.getRoot().toPath().resolve("hints.properties");
		h = new SessionHarness(file);
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
	}

	@Test public void sleepPastExpiryRenewsWithoutBrowserAndKeepsIdentity() throws Exception
	{
		connected();
		SessionAuthorization old = h.session.authorization();
		h.clock.now += SessionHarness.LIFETIME_SECONDS * 1000 + 1;
		assertNull(h.session.authorization());
		h.until(Phase.CONNECTED);
		SessionAuthorization renewed = h.session.authorization();
		assertNotNull(renewed);
		assertFalse(h.session.isCurrent(old));
		assertEquals(old.identity().userId(), renewed.identity().userId());
		assertEquals(1, h.refreshes.get());
		assertEquals(1, h.browser.opened.size());
	}

	@Test public void preExpiryTimerRenewsAndSimultaneousCurrent401sShareOneRefresh() throws Exception
	{
		connected();
		SessionAuthorization failed = h.session.authorization();
		h.clock.now += SessionHarness.LIFETIME_SECONDS * 1000 - 60_000;
		h.scheduler.fireLast();
		h.session.reportUnauthorized(failed);
		h.session.reportUnauthorized(failed);
		h.until(Phase.CONNECTED);
		assertEquals(1, h.refreshes.get());
		assertFalse(h.session.isCurrent(failed));
		int views = h.views.size();
		h.session.reportUnauthorized(failed);
		h.settle();
		assertEquals(views, h.views.size());
		assertNotNull(h.session.authorization());
	}

	@Test public void offlineRenewalKeepsPendingIdAndRetriesWithBoundedBackoff() throws Exception
	{
		connected();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, Reply.dropped());
		h.clock.now += SessionHarness.LIFETIME_SECONDS * 1000;
		assertNull(h.session.authorization());
		h.until(Phase.UNREACHABLE);
		String pending = h.saved(h.origin()).pendingRequestId();
		assertNotNull(pending);
		assertEquals(1, h.refreshes.get());
		assertEquals(Duration.ofMillis(1250), h.scheduler.delays.get(h.scheduler.delays.size() - 1));
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(503, "{}"));
		h.scheduler.fireLast();
		h.until(view -> view.phase() == Phase.UNREACHABLE && h.refreshes.get() == 2);
		assertEquals(Duration.ofMillis(2500), h.scheduler.delays.get(h.scheduler.delays.size() - 1));
		assertEquals(pending, h.saved(h.origin()).pendingRequestId());
		h.scheduler.fireLast();
		h.until(Phase.CONNECTED);
		assertEquals(pending, h.server.requests(OkHttpTokenExchange.TOKEN_PATH).get(3).form.get("refresh_request_id"));
		assertNull(h.saved(h.origin()).pendingRequestId());
		assertEquals(1, h.browser.opened.size());
	}

	@Test public void retryAfterDelaysAutomaticRecovery() throws Exception
	{
		connected();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(429, "{}").header("Retry-After", "600"));
		h.session.reportUnauthorized(h.session.authorization());
		h.until(Phase.UNREACHABLE);
		assertEquals(Duration.ofMinutes(10), h.scheduler.delays.get(h.scheduler.delays.size() - 1));
	}

	@Test public void revokedRefreshNeedsReconnectAndRemovesOnlyItsSavedRevision() throws Exception
	{
		connected();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(400, "{\"error\":\"invalid_grant\"}"));
		h.session.reportUnauthorized(h.session.authorization());
		assertEquals(SessionView.Outcome.SIGNED_OUT, h.until(Phase.RECONNECT_REQUIRED).outcome());
		assertNull(h.saved(h.origin()));
		assertNull(h.session.authorization());
	}

	@Test public void renewedIdentityMustMatchTheOriginalAccountAndDevice() throws Exception
	{
		connected();
		h.server.script(OkHttpIdentityCheck.ME_PATH, new Reply(200,
			me("u-2", "Other", "active", SessionHarness.DEVICE_A)));
		h.session.reportUnauthorized(h.session.authorization());
		assertEquals(SessionView.Outcome.IDENTITY_REJECTED, h.until(Phase.RECONNECT_REQUIRED).outcome());
		h.settle();
		assertNull(h.saved(h.origin()));
		assertNull(h.session.authorization());
	}

	@Test public void unusableIdentityResponseKeepsSavedConnectionForAutomaticRetry() throws Exception
	{
		connected();
		h.server.script(OkHttpIdentityCheck.ME_PATH, new Reply(200, "{}"));
		h.session.reportUnauthorized(h.session.authorization());
		SessionView failed = h.until(Phase.UNREACHABLE);
		assertEquals(SessionView.Outcome.PROTOCOL_FAILED, failed.outcome());
		assertNotNull(h.saved(h.origin()));
		assertNull(h.session.authorization());
		h.scheduler.fireLast();
		h.until(Phase.CONNECTED);
		assertEquals(1, h.browser.opened.size());
	}

	@Test public void identityRateLimitKeepsTheReplacementAndHonorsRetryAfter() throws Exception
	{
		connected();
		h.server.script(OkHttpIdentityCheck.ME_PATH, new Reply(429, "{}").header("Retry-After", "17"));
		h.session.reportUnauthorized(h.session.authorization());
		h.until(Phase.UNREACHABLE);
		assertNotNull(h.saved(h.origin()));
		assertEquals(Duration.ofSeconds(17), h.scheduler.delays.get(h.scheduler.delays.size() - 1));
	}

	@Test public void unusableRefreshSuccessReportsProtocolProblemAndKeepsPendingRequest() throws Exception
	{
		connected();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(200, "{\"access_token\":\"broken\"}"));
		h.session.reportUnauthorized(h.session.authorization());
		SessionView failed = h.until(Phase.UNREACHABLE);
		assertEquals(SessionView.Outcome.PROTOCOL_FAILED, failed.outcome());
		assertNotNull(h.saved(h.origin()).pendingRequestId());
		assertNull(h.session.authorization());
	}

	@Test public void aRefusedSuccessorKeepsTheSavedConnectionAndWaitsAGrowingBackoff() throws Exception
	{
		connected();
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		String saved = h.saved(h.origin()).refreshToken();
		h.session.reportUnauthorized(h.session.authorization());
		SessionView refused = h.until(Phase.UNREACHABLE);
		assertEquals(SessionView.Outcome.AUTHENTICATION_FAILED, refused.outcome());
		assertTrue("the binding is carried while it waits", refused.renewing());
		assertEquals("u-1", refused.accountId());
		assertEquals("no definitive refusal: the saved family stays", saved, h.saved(h.origin()).refreshToken());
		assertNull(h.session.authorization());
		assertEquals(1, h.refreshes.get());
		assertEquals(Duration.ofMillis(1250), h.scheduler.delays.get(h.scheduler.delays.size() - 1));

		h.session.recheck();
		h.settle();
		assertEquals("Check again waits out the backoff too", 1, h.refreshes.get());

		h.clock.now += 1250;
		h.session.recheck();
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 2);
		h.session.reportUnauthorized(h.session.authorization());
		assertEquals(SessionView.Outcome.AUTHENTICATION_FAILED, h.until(Phase.UNREACHABLE).outcome());
		assertEquals("each refusal in a row waits longer", Duration.ofMillis(2500),
			h.scheduler.delays.get(h.scheduler.delays.size() - 1));
		assertEquals(2, h.refreshes.get());
		assertNotNull(h.saved(h.origin()));
		assertEquals(1, h.browser.opened.size());
	}

	@Test public void aShortLivedRefreshAnswerIsUsedAndRenewedBeforeItExpires() throws Exception
	{
		connected();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			Reply full = h.server.token(request);
			return new Reply(full.status, full.body.replace("\"expires_in\":" + SessionHarness.LIFETIME_SECONDS,
				"\"expires_in\":30"));
		});
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		assertNotNull("a 30-second bearer is still usable", h.session.authorization());
		assertEquals("its renewal waits half its lifetime, not zero", Duration.ofSeconds(15),
			h.scheduler.delays.get(h.scheduler.delays.size() - 1));
		h.settle();
		assertEquals("no rotation loop", 1, h.refreshes.get());

		h.clock.now += 14_999;
		assertNotNull(h.session.authorization());
		h.clock.now += 1;
		assertNull("first use at the renewal point renews", h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 2);
	}

	@Test public void checkAgainWaitsForTheRetryAfterDeadline() throws Exception
	{
		connected();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(429, "{}").header("Retry-After", "30"));
		h.session.reportUnauthorized(h.session.authorization());
		h.until(Phase.UNREACHABLE);
		assertEquals(1, h.refreshes.get());
		int timers = h.scheduler.tasks.size();

		h.clock.now += 29_999;
		h.session.recheck();
		h.settle();
		assertEquals("no refresh inside the server's delay", 1, h.refreshes.get());
		assertEquals(Phase.UNREACHABLE, h.last().phase());
		assertFalse("the automatic retry stays armed", h.scheduler.cancelled.get(timers - 1));

		h.clock.now += 1;
		h.session.recheck();
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 2);
	}

	@Test public void anEarlyAutomaticRetryWaitsForTheRetryAfterDeadline() throws Exception
	{
		connected();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(429, "{}").header("Retry-After", "30"));
		h.session.reportUnauthorized(h.session.authorization());
		h.until(Phase.UNREACHABLE);
		h.clock.now += 10_000;
		h.scheduler.fireLast();
		h.settle();
		assertEquals(1, h.refreshes.get());
		assertEquals("rearmed for the rest of the delay", Duration.ofSeconds(20),
			h.scheduler.delays.get(h.scheduler.delays.size() - 1));
	}

	@Test public void aTransientRenewalCarriesTheVerifiedBindingThroughout() throws Exception
	{
		connected();
		SessionView before = h.last();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(503, "{}"));
		h.session.reportUnauthorized(h.session.authorization());
		h.until(Phase.UNREACHABLE);
		h.scheduler.fireLast();
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 2);
		boolean sawUnreachable = false;
		for (SessionView view : h.views.subList(h.views.indexOf(before) + 1, h.views.size() - 1))
		{
			assertTrue(view.toString(), view.renewing());
			assertEquals(before.accountId(), view.accountId());
			assertEquals(before.deviceId(), view.deviceId());
			assertEquals(before.origin(), view.origin());
			sawUnreachable |= view.phase() == Phase.UNREACHABLE;
		}
		assertTrue(sawUnreachable);
	}
}
