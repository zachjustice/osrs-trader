package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.LIFETIME_SECONDS;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Outcome;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import java.nio.file.Path;
import java.nio.file.Files;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.stream.Collectors;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Log out of a connection that several RuneLite processes of one installation
 * share, each a {@link SessionHarness} over the same hint file and connections
 * directory and one scripted server that rotates, recovers and revokes like the
 * real one. Log out revokes the family with the saved refresh credential
 * whatever the access credential's state, a consumed predecessor included;
 * every process observes the logout before its next personal request or
 * refresh; a Connect begun before it installs nothing; a Connect after it is
 * kept; and nothing restores the connection after a restart, offline or not.
 * {@code CrossProcessConnectionTest} proves the same rules across real JVMs.
 */
public class SharedLogoutTest
{
	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private Path hintFile;
	private SessionHarness a;
	private SessionHarness b;

	@Before
	public void setUp() throws Exception
	{
		hintFile = temp.getRoot().toPath().resolve("runelite.properties");
		a = new SessionHarness(hintFile);
		b = new SessionHarness(hintFile, a.server);
	}

	@After
	public void tearDown()
	{
		b.close();
		a.close();
	}

	private SavedConnection saved() throws ConnectionStore.StoreException
	{
		return a.saved(a.origin());
	}

	private Long tombstone() throws ConnectionStore.StoreException
	{
		return SessionHarness.store(a.connectionsDir).locked(ServerOrigin.parse(a.origin()), Duration.ofSeconds(5),
			ConnectionStore.Locked::logoutRevision);
	}

	private List<Seen> refreshes()
	{
		return a.server.requests(OkHttpTokenExchange.TOKEN_PATH).stream()
			.filter(s -> "refresh_token".equals(s.form.get("grant_type")))
			.collect(Collectors.toList());
	}

	private List<Seen> revocations()
	{
		return a.server.requests(OkHttpTokenRevocation.REVOKE_PATH);
	}

	private String familyOf(String refresh)
	{
		for (Map.Entry<String, String> live : a.server.liveRefresh.entrySet())
		{
			if (live.getValue().equals(refresh))
			{
				return live.getKey();
			}
		}
		throw new AssertionError("not a live refresh credential");
	}

	/** Waits, without running anything, until the server has seen {@code count} refreshes. */
	private void untilRefreshes(int count) throws InterruptedException
	{
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		synchronized (a.server.seen)
		{
			while (refreshes().size() < count)
			{
				long left = java.util.concurrent.TimeUnit.NANOSECONDS.toMillis(giveUp - System.nanoTime());
				assertTrue("expected " + count + " refreshes", left > 0);
				a.server.seen.wait(left);
			}
		}
	}

	/** A connected, and B joined its connection by refresh. */
	private String bothConnected() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		b.start();
		b.until(Phase.CONNECTED);
		return familyOf(saved().refreshToken());
	}

	private void loggedOut(SessionHarness h) throws Exception
	{
		h.session.logout();
		h.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, revocations().size() + 1);
		h.settle();
	}

	// -- access credential state ---------------------------------------------

	@Test
	public void anExpiredAccessCredentialIsNotNeededToRevokeTheFamily() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		String credential = saved().refreshToken();
		String family = familyOf(credential);
		a.clock.now += LIFETIME_SECONDS * 1000 + 1;

		loggedOut(a);

		assertEquals(credential, revocations().get(0).form.get("token"));
		assertNull(revocations().get(0).authorization);
		assertTrue(a.server.revokedFamilies.contains(family));
		assertEquals("the expired bearer is not sent", 0, a.logoutStarts.get());
		assertEquals(Outcome.LOGGED_OUT, a.last().outcome());
		assertNull(saved());
		assertNotNull("the tombstone outlives the credential", tombstone());
	}

	@Test
	public void anInterruptedRefreshIsRevokedWithItsConsumedPredecessor() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		String predecessor = saved().refreshToken();
		String family = familyOf(predecessor);
		AtomicBoolean lose = new AtomicBoolean(true);
		a.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			Reply reply = a.server.token(request);
			// Committed on the server; the answer never arrives.
			return "refresh_token".equals(request.form.get("grant_type")) && lose.getAndSet(false) ? Reply.dropped() : reply;
		});
		a.clock.now += LIFETIME_SECONDS * 1000;
		assertNull(a.session.authorization());
		a.until(Phase.UNREACHABLE);
		SavedConnection pending = saved();
		assertEquals(predecessor, pending.refreshToken());
		assertNotNull("the lost operation is pending", pending.pendingRequestId());
		String lostSuccessor = a.server.liveRefresh.get(family);
		assertNotEquals(predecessor, lostSuccessor);

		loggedOut(a);

		assertEquals("the consumed predecessor names the family", predecessor, revocations().get(0).form.get("token"));
		assertTrue(a.server.revokedFamilies.contains(family));
		assertFalse("the lost successor is dead too", a.server.liveRefresh.containsValue(lostSuccessor));
		assertEquals("no access credential was held", 0, a.logoutStarts.get());
		assertEquals(Outcome.LOGGED_OUT, a.last().outcome());
		assertNull(saved());

		// The pending retry, had it fired, resumes nothing.
		int sent = refreshes().size();
		a.scheduler.fireLast();
		a.settle();
		assertEquals(sent, refreshes().size());
		assertNull(a.session.authorization());
	}

	@Test
	public void withNothingSavedTheHeldBearerEndsItsSession() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		SessionHarness.store(a.connectionsDir).locked(ServerOrigin.parse(a.origin()), Duration.ofSeconds(5), file -> {
			file.delete();
			return null;
		});

		a.session.logout();
		a.untilRequested(OkHttpSessionLogout.LOGOUT_PATH, 1);
		a.settle();

		assertTrue(revocations().isEmpty());
		assertEquals("Bearer bearer-1", a.server.requests(OkHttpSessionLogout.LOGOUT_PATH).get(0).authorization);
	}

	@Test
	public void failedRemovalAfterPeerReplacesFamilyIsUnconfirmedDespiteSuccessfulBearerLogout() throws Exception
	{
		bothConnected();
		b.connectAndApprove(Phase.CONNECTED);
		String newerFamily = familyOf(saved().refreshToken());
		a.server.byDefault(OkHttpSessionLogout.LOGOUT_PATH, new Reply(204, ""));
		a.faults = stage -> {
			if ("lock".equals(stage))
			{
				throw new java.io.IOException("injected lock failure");
			}
		};

		a.session.logout();
		a.untilRequested(OkHttpSessionLogout.LOGOUT_PATH, 1);
		assertEquals(Outcome.LOGOUT_UNCONFIRMED, a.until(v -> v.outcome() == Outcome.LOGOUT_UNCONFIRMED).outcome());
		assertEquals(newerFamily, familyOf(saved().refreshToken()));
		assertFalse(a.server.revokedFamilies.contains(newerFamily));
	}

	@Test
	public void logoutWithoutSavedCredentialOrBearerIsUnconfirmed() throws Exception
	{
		a.start();
		a.session.logout();
		assertEquals(Outcome.LOGOUT_UNCONFIRMED, a.until(v -> v.outcome() == Outcome.LOGOUT_UNCONFIRMED).outcome());
		assertEquals(0, a.logoutStarts.get());
		assertEquals(0, a.revokeStarts.get());
	}

	// -- two processes ---------------------------------------------------------

	@Test
	public void anotherProcessObservesTheLogoutBeforeItsNextPersonalRequest() throws Exception
	{
		String family = bothConnected();
		SessionAuthorization inFlight = b.session.authorization();
		assertNotNull(inFlight);
		int sent = refreshes().size();

		loggedOut(a);

		assertFalse("a reply sees the peer logout before any new request", b.session.isCurrent(inFlight));
		assertNull("no further personal work", b.session.authorization());
		b.settle();
		assertEquals(Outcome.LOGGED_OUT, b.last().outcome());
		assertNotEquals(Phase.CONNECTED, b.last().phase());
		assertNull(b.last().accountName());
		assertFalse("a reply in flight is no longer applied", b.session.isCurrent(inFlight));
		assertEquals("its own bearer is offered to the server too", 1, b.logoutStarts.get());
		assertEquals("nothing refreshed", sent, refreshes().size());
		assertTrue(a.server.revokedFamilies.contains(family));
		assertNull(saved());
	}

	@Test
	public void unreadableTombstoneWithoutLogoutStopsWorkWithoutClaimingRevocation() throws Exception
	{
		bothConnected();
		SessionAuthorization inFlight = b.session.authorization();
		assertNotNull(inFlight);
		String credential = saved().refreshToken();
		b.server.byDefault(OkHttpSessionLogout.LOGOUT_PATH, Reply.dropped());
		Path tombstone = a.connectionsDir.resolve(ConnectionStore.key(ServerOrigin.parse(a.origin())) + ".logout.json");
		Files.write(tombstone, "not json".getBytes(StandardCharsets.UTF_8));

		assertNull(b.session.authorization());
		assertFalse("a reply in flight is no longer current", b.session.isCurrent(inFlight));
		b.settle();
		assertEquals(Outcome.STORAGE_FAILED, b.last().outcome());
		assertNotEquals(Phase.CONNECTED, b.last().phase());
		assertNull(b.last().accountName());
		assertTrue(b.last().storageProblem().contains("logout record"));
		assertFalse(b.last().storageProblem().contains("logged out"));
		assertEquals("storage failure must not send a bearer logout", 0, b.logoutStarts.get());
		assertEquals(0, b.revokeStarts.get());
		assertEquals("the shared refresh credential is still saved", credential, saved().refreshToken());
	}

	@Test
	public void aPeerDueToRenewObservesTheLogoutBeforeRefreshing() throws Exception
	{
		bothConnected();
		loggedOut(a);
		int sent = refreshes().size();

		b.clock.now += LIFETIME_SECONDS * 1000;
		assertNull(b.session.authorization());
		b.settle();

		assertEquals(Outcome.LOGGED_OUT, b.last().outcome());
		assertEquals("the logout is seen under the lock before anything is sent", sent, refreshes().size());
		assertNull(b.session.authorization());
	}

	@Test
	public void aLateForbiddenReplyObservesAPeersLogout() throws Exception
	{
		bothConnected();
		SessionAuthorization inFlight = b.session.authorization();
		assertNotNull(inFlight);
		loggedOut(a);

		b.session.reportForbidden(inFlight);
		b.settle();

		assertEquals(Outcome.LOGGED_OUT, b.last().outcome());
		assertNotEquals(Phase.CONNECTED, b.last().phase());
	}

	@Test
	public void logoutWaitsForAPeersRefreshUnderTheLockAndRevokesItsSuccessor() throws Exception
	{
		String family = bothConnected();
		String before = saved().refreshToken();
		CountDownLatch release = new CountDownLatch(1);
		AtomicBoolean held = new AtomicBoolean(true);
		a.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			Reply reply = a.server.token(request);
			if ("refresh_token".equals(request.form.get("grant_type")) && held.getAndSet(false))
			{
				reply.hold = release;
			}
			return reply;
		});
		int sent = refreshes().size();

		// B renews; its refresh holds the shared lock while the answer is late.
		b.clock.now += LIFETIME_SECONDS * 1000;
		assertNull(b.session.authorization());
		b.work.runAll();
		Thread renewing = new Thread(b.storage::runAll, "b-storage");
		renewing.start();
		untilRefreshes(sent + 1);

		// A logs out meanwhile: its storage work waits for the lock.
		a.session.logout();
		a.work.runAll();
		a.ui.runAll();
		Thread loggingOut = new Thread(a.storage::runAll, "a-storage");
		loggingOut.start();
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		while (loggingOut.getState() != Thread.State.TIMED_WAITING && loggingOut.getState() != Thread.State.WAITING)
		{
			assertTrue("the logout never waited for the lock", System.nanoTime() < giveUp);
			Thread.onSpinWait();
		}
		assertTrue("the credential is still on disk while the refresh runs", java.nio.file.Files.exists(
			a.connectionsDir.resolve(ConnectionStore.key(ServerOrigin.parse(a.origin())) + ".json")));

		release.countDown();
		renewing.join(Duration.ofSeconds(30).toMillis());
		loggingOut.join(Duration.ofSeconds(60).toMillis());
		assertFalse(renewing.isAlive());
		assertFalse(loggingOut.isAlive());
		String successor = a.server.recoveries.get(before)[1];

		a.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);
		a.settle();
		assertEquals("the credential the peer rotated is the one revoked", successor,
			revocations().get(0).form.get("token"));
		assertTrue(a.server.revokedFamilies.contains(family));
		assertNull("the rotated credential is not left behind", saved());

		// B's renewal answered; it binds nothing over the logout.
		b.until(v -> v.outcome() == Outcome.LOGGED_OUT);
		assertNull(b.session.authorization());
		assertNull(saved());
	}

	@Test
	public void aConnectBegunBeforeAnotherProcessLoggedOutInstallsNothing() throws Exception
	{
		bothConnected();
		b.connect();

		loggedOut(a);
		b.approve("code-stale");
		b.until(v -> v.outcome() == Outcome.LOGGED_OUT);

		assertNull("a stale approval cannot recreate the connection", saved());
		assertNull(b.session.authorization());
		b.untilRequested(OkHttpSessionLogout.LOGOUT_PATH, 1);
		Seen ended = a.server.requests(OkHttpSessionLogout.LOGOUT_PATH).get(0);
		assertEquals("the approval's unused session is ended with its own bearer",
			"Bearer bearer-" + a.server.tokens.get(), ended.authorization);
		assertEquals("only the logged-out family is revoked", 1, a.server.revokedFamilies.size());
	}

	@Test
	public void aDeliberateConnectAfterLogoutIsKeptAndALateLogoutAnswerCannotTouchIt() throws Exception
	{
		String family = bothConnected();
		CountDownLatch release = new CountDownLatch(1);
		Reply slow = new Reply(500, "{}");
		slow.hold = release;
		a.server.script(OkHttpTokenRevocation.REVOKE_PATH, slow);

		a.session.logout();
		a.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);
		assertNull(b.session.authorization());
		b.settle();

		b.connectAndApprove(Phase.CONNECTED);
		SavedConnection newer = saved();
		String newerFamily = familyOf(newer.refreshToken());
		assertNotEquals(family, newerFamily);
		assertTrue("the new connection is numbered above the logout", newer.revision() > tombstone());

		release.countDown();
		assertTrue("the late answer lands", a.work.runNext(Duration.ofSeconds(20)));
		a.settle();
		assertEquals("only the process that logged out reports it", Outcome.LOGOUT_UNCONFIRMED, a.last().outcome());
		assertNull("A does not join the newer connection by itself", a.session.authorization());
		assertNotNull(b.session.authorization());
		assertEquals(newer.revision(), saved().revision());
		assertFalse(a.server.revokedFamilies.contains(newerFamily));

		// A later start joins the deliberate connection silently.
		try (SessionHarness c = new SessionHarness(hintFile, a.server))
		{
			c.start();
			c.until(Phase.CONNECTED);
			assertEquals(newerFamily, familyOf(saved().refreshToken()));
		}
	}

	@Test
	public void offlineLogoutStaysLoggedOutLocallyAcrossPeersAndRestarts() throws Exception
	{
		String family = bothConnected();
		// Every revocation attempt is lost, OkHttp's own retry included.
		a.server.respond(OkHttpTokenRevocation.REVOKE_PATH, request -> Reply.dropped());

		a.session.logout();
		SessionView view = a.until(v -> v.outcome() == Outcome.LOGOUT_UNCONFIRMED);
		assertNotEquals(Phase.CONNECTED, view.phase());
		assertNull(a.session.authorization());
		assertNull("removed locally even though revocation is unconfirmed", saved());
		assertFalse("the server never learned of it", a.server.revokedFamilies.contains(family));
		assertNull("the peer stops too", b.session.authorization());
		int sent = refreshes().size();

		a.session.shutdown();
		b.session.shutdown();
		a.settle();
		b.settle();
		a.start();
		b.start();
		assertNotEquals(Phase.CONNECTED, a.last().phase());
		assertNotEquals(Phase.CONNECTED, b.last().phase());
		assertNull(a.session.authorization());
		assertNull(b.session.authorization());
		assertEquals("no restart refreshes anything", sent, refreshes().size());
	}

	@Test
	public void aLogoutThatStoppedBeforeRemovingTheFileStillEndsTheConnection() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		a.session.shutdown();
		a.settle();
		SavedConnection left = saved();
		// A Log out durably recorded its tombstone, then the process died.
		SessionHarness.store(a.connectionsDir).locked(ServerOrigin.parse(a.origin()), Duration.ofSeconds(5), file -> {
			file.writeLogout(left.revision() + 1);
			return null;
		});
		int sent = refreshes().size();

		a.start();

		assertEquals(Outcome.LOGGED_OUT, a.last().outcome());
		assertNull(a.session.authorization());
		assertNull("the ended connection is removed", saved());
		assertEquals(sent, refreshes().size());
	}

	@Test
	public void malformedTombstoneAfterCrashCannotRefreshRetainedCredential() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		a.session.shutdown();
		a.settle();
		long revision = saved().revision();
		Path tombstone = a.connectionsDir.resolve(ConnectionStore.key(ServerOrigin.parse(a.origin())) + ".logout.json");
		SessionHarness.store(a.connectionsDir).locked(ServerOrigin.parse(a.origin()), Duration.ofSeconds(5), file -> {
			file.writeLogout(revision + 1);
			return null;
		});
		Files.write(tombstone, "not json".getBytes(StandardCharsets.UTF_8));
		int sent = refreshes().size();

		a.start();

		assertNull(a.session.authorization());
		assertEquals(sent, refreshes().size());
		assertEquals(Outcome.STORAGE_FAILED, a.last().outcome());
	}

	@Test
	public void aRevokedDeviceLogsOutAllTheSame() throws Exception
	{
		String family = bothConnected();
		// The operator revoked the Linked device on the website first.
		a.server.liveRefresh.remove(family);
		a.server.revokedFamilies.add(family);

		loggedOut(a);

		assertEquals(Outcome.LOGGED_OUT, a.last().outcome());
		assertNull(saved());
		assertNull(b.session.authorization());
		a.session.shutdown();
		a.settle();
		a.start();
		assertNull(a.session.authorization());
	}

	@Test
	public void logoutRevokesOnlyItsOwnInstallationsFamily() throws Exception
	{
		String family = bothConnected();
		try (SessionHarness other = new SessionHarness(temp.getRoot().toPath().resolve("other.properties"), a.server))
		{
			other.start();
			other.connectAndApprove(Phase.CONNECTED);
			String otherFamily = familyOf(other.saved(other.origin()).refreshToken());

			loggedOut(a);

			assertTrue(a.server.revokedFamilies.contains(family));
			assertFalse(a.server.revokedFamilies.contains(otherFamily));
			assertNotNull("another installation is not logged out", other.session.authorization());
			assertNotNull(other.saved(other.origin()));
		}
	}
}
