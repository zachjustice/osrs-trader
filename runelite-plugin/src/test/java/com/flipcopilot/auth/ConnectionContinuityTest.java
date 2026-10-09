package com.flipcopilot.auth;

import static org.junit.Assert.*;
import static com.flipcopilot.auth.SessionHarness.me;

import com.flipcopilot.auth.SessionView.Phase;
import com.flipcopilot.auth.SessionHarness.Reply;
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

	@Test public void consecutiveUnauthorizedSuccessorsStopInsteadOfRefreshingForever() throws Exception
	{
		connected();
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		h.session.reportUnauthorized(h.session.authorization());
		assertEquals(SessionView.Outcome.SIGNED_OUT, h.until(Phase.RECONNECT_REQUIRED).outcome());
		assertEquals(1, h.refreshes.get());
		assertNull(h.session.authorization());
	}
}
