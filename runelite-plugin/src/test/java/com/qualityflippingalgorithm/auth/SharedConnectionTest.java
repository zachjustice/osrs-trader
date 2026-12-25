package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_A;
import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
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
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.SecureRandom;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.stream.Collectors;
import okhttp3.Request;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Two RuneLite processes of one installation sharing its saved connection,
 * each a {@link SessionHarness} over the same hint file and
 * connections directory and one scripted server. A second process joins
 * through refresh, never another Browser approval or family; each keeps its
 * own access credential; a Connect approved after the file moved on cannot
 * replace the newer connection; cleanup removes only the revision it
 * attempted; and no file or network work leaves the storage executor.
 * {@code CrossProcessConnectionTest} proves the same rules across real JVMs.
 */
public class SharedConnectionTest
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

	private List<Seen> tokenRequests(String grant)
	{
		return a.server.requests(OkHttpTokenExchange.TOKEN_PATH).stream()
			.filter(s -> grant.equals(s.form.get("grant_type")))
			.collect(Collectors.toList());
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

	private String bearer(PluginSession session)
	{
		SessionAuthorization auth = session.authorization();
		assertNotNull("connected", auth);
		return auth.sign(new Request.Builder().url(a.origin() + "/api/flips").build()).header("Authorization");
	}

	@Test
	public void aSecondProcessJoinsThroughRefreshWithoutABrowserOrAnotherFamily() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		SessionAuthorization first = a.session.authorization();
		String family = familyOf(saved().refreshToken());

		b.start();
		assertEquals(DEVICE_A, b.until(Phase.CONNECTED).deviceId());
		assertTrue("no Browser for the second process", b.browser.opened.isEmpty());
		assertEquals("one approval", 1, tokenRequests("authorization_code").size());
		assertEquals("the second process presented the saved credential", 1, tokenRequests("refresh_token").size());
		assertEquals("one family and one live credential", 1, a.server.liveRefresh.size());
		assertEquals(family, familyOf(saved().refreshToken()));

		assertTrue("the peer's refresh leaves the first access credential current", a.session.isCurrent(first));
		assertEquals("Bearer bearer-1", bearer(a.session));
		assertEquals("each process holds its own access credential", "Bearer bearer-2", bearer(b.session));

		// A third start rotates whatever is current on disk, not anything cached.
		try (SessionHarness c = new SessionHarness(hintFile, a.server))
		{
			c.start();
			c.until(Phase.CONNECTED);
			assertEquals(2, tokenRequests("refresh_token").size());
			assertTrue("no rotation reused a consumed credential", a.server.revokedFamilies.isEmpty());
			assertEquals(1, a.server.liveRefresh.size());
			assertEquals("Bearer bearer-3", bearer(c.session));
		}
		assertTrue(a.session.isCurrent(first));
		assertNotNull(b.session.authorization());
	}

	@Test
	public void aLateApprovalCannotReplaceAConnectionAnotherProcessSaved() throws Exception
	{
		a.start();
		b.start();
		a.connect();
		b.connectAndApprove(Phase.CONNECTED);
		SavedConnection newer = saved();
		String newerFamily = familyOf(newer.refreshToken());

		a.approve("code-late");
		assertEquals(DEVICE_A, a.until(Phase.CONNECTED).deviceId());
		a.untilRequested(OkHttpSessionLogout.LOGOUT_PATH, 1);

		assertEquals("the unused session is ended with its own credential, never the newer family's",
			"Bearer bearer-2", a.server.requests(OkHttpSessionLogout.LOGOUT_PATH).get(0).authorization);
		SavedConnection after = saved();
		assertEquals("the newer connection was rotated, not replaced", newerFamily, familyOf(after.refreshToken()));
		assertEquals(newer.revision() + 2, after.revision());
		assertEquals("Bearer bearer-3", bearer(a.session));
		assertEquals("Bearer bearer-1", bearer(b.session));
		assertTrue(a.server.revokedFamilies.isEmpty());
		assertEquals(1, a.browser.opened.size());
	}

	@Test
	public void aDelayedBaselineFinishesBeforeBrowserAndDetectsAPeerRotationDuringApproval() throws Exception
	{
		a.start();
		b.start();
		a.storage.held = true;
		a.session.connect();
		a.work.runAll();
		assertTrue("Browser waits for the locked baseline read", a.browser.opened.isEmpty());

		b.connectAndApprove(Phase.CONNECTED);
		a.storage.held = false;
		a.until(view -> view.phase() == Phase.AWAITING_BROWSER && view.copyableUrl() != null);
		SavedConnection baseline = saved();
		b.connectAndApprove(Phase.CONNECTED);
		SavedConnection rotated = saved();
		String rotatedFamily = familyOf(rotated.refreshToken());
		assertEquals(baseline.revision() + 1, rotated.revision());

		a.approve("code-late");
		a.until(Phase.CONNECTED);
		a.untilRequested(OkHttpSessionLogout.LOGOUT_PATH, 1);
		assertEquals("the peer's revision was resumed, not overwritten", rotated.revision() + 2,
			saved().revision());
		assertEquals(rotatedFamily, familyOf(saved().refreshToken()));
	}

	@Test
	public void aBaselineFromAnEarlierOriginCannotOpenBrowser() throws Exception
	{
		a.start();
		a.storage.held = true;
		a.session.connect();
		a.work.runAll();
		a.session.configure(ServerOrigin.parse("https://other.example"));
		a.work.runAll();
		a.storage.held = false;
		a.settle();
		assertTrue("the old baseline cannot start an authorization", a.browser.opened.isEmpty());
		assertFalse("a cancelled baseline creates no lock file", Files.exists(a.connectionsDir));
		assertEquals("https://other.example", a.last().origin());
	}

	@Test
	public void aReconnectApprovedAfterAPeerRotatedJoinsTheRotatedConnection() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		String family = familyOf(saved().refreshToken());
		a.connect();

		b.start();
		b.until(Phase.CONNECTED);
		SavedConnection rotated = saved();

		a.approve("code-again");
		a.until(Phase.CONNECTED);
		a.untilRequested(OkHttpSessionLogout.LOGOUT_PATH, 1);
		SavedConnection after = saved();
		assertEquals("the approval's own family never reached the file", family, familyOf(after.refreshToken()));
		assertEquals(rotated.revision() + 2, after.revision());
		assertNotNull(b.session.authorization());
	}

	@Test
	public void anApprovalWhoseBaselineIsStillCurrentReplacesTheConnection() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		b.start();
		b.until(Phase.CONNECTED);
		SavedConnection rotated = saved();

		a.connectAndApprove(Phase.CONNECTED);
		SavedConnection after = saved();
		assertEquals("Reconnect began from the rotated revision", rotated.revision() + 1, after.revision());
		assertNotEquals(rotated.refreshToken(), after.refreshToken());
		assertTrue(a.server.requests(OkHttpSessionLogout.LOGOUT_PATH).isEmpty());
	}

	@Test
	public void aMismatchedResumeLeavesANewerConnectionAndResumesItInstead() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		a.session.shutdown();
		a.settle();
		a.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_B)));

		a.start();
		// The resume ran; hold its cleanup until another process has replaced the file.
		a.storage.held = true;
		assertEquals(Outcome.IDENTITY_REJECTED, a.until(Phase.RECONNECT_REQUIRED).outcome());
		assertEquals("the cleanup is queued", 1, a.storage.queue.size());
		SavedConnection resumed = saved();
		String newerRefresh = a.server.newSecret();
		a.server.liveRefresh.put("family-newer", newerRefresh);
		SavedConnection newer = new SavedConnection(resumed.origin(), DEVICE_A, newerRefresh, resumed.revision() + 7, null);
		SessionHarness.store(a.connectionsDir).locked(ServerOrigin.parse(a.origin()), Duration.ofSeconds(5), file -> {
			file.write(newer);
			return null;
		});
		a.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_A)));

		a.storage.held = false;
		assertEquals(DEVICE_A, a.until(Phase.CONNECTED).deviceId());
		SavedConnection after = saved();
		assertNotNull("a newer revision is never deleted by a stale cleanup", after);
		assertEquals("family-newer", familyOf(after.refreshToken()));
		assertEquals(newer.revision() + 2, after.revision());
	}

	@Test
	public void aSaveQueuedBeforeAnOriginChangeIsNeitherInstalledNorBound() throws Exception
	{
		a.start();
		a.connect();
		a.storage.held = true;
		a.approve("code-1");
		runUntilSaveQueued(a);

		a.session.configure(ServerOrigin.parse("https://other.example"));
		a.work.runAll();
		a.storage.held = false;
		a.settle();
		assertNull("the old origin's Connect saved nothing", saved());
		assertEquals("https://other.example", a.last().origin());
		assertNull(a.last().deviceId());
		assertNull(a.session.authorization());
	}

	@Test
	public void anOriginChangeDuringTheWriteRemovesOnlyThatSavesRevision() throws Exception
	{
		a.start();
		a.connect();
		a.storage.held = true;
		a.faults = stage -> {
			if (stage.equals("replaced"))
			{
				// The atomic replacement has happened, but save has not returned.
				a.session.configure(ServerOrigin.parse("https://other.example"));
				a.work.runAll();
			}
		};
		a.approve("code-1");
		runUntilSaveQueued(a);
		a.storage.held = false;
		a.settle();
		assertNull("the abandoned approval cannot be resumed", saved());
		assertEquals("https://other.example", a.last().origin());
		assertNull(a.session.authorization());
	}

	@Test
	public void staleSaveCleanupKeepsAPeerReplacement() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		SavedConnection mine = saved();
		SavedConnection peer = new SavedConnection(mine.origin(), DEVICE_A, a.server.newSecret(),
			mine.revision() + 1, null);
		SessionHarness.store(a.connectionsDir).locked(ServerOrigin.parse(a.origin()), Duration.ofSeconds(5), file -> {
			file.write(peer);
			return null;
		});
		SavedConnections connections = new SavedConnections(SessionHarness.store(a.connectionsDir),
			(origin, credential, requestId) -> TokenRefresher.Outcome.unavailable(), new SecureRandom());
		assertEquals(SavedConnections.Result.SKIPPED,
			connections.forgetIfRevision(ServerOrigin.parse(a.origin()), mine.revision()));
		assertEquals(peer.revision(), saved().revision());
	}

	@Test
	public void aSaveFromAnEarlierConnectCannotInstallOverTheNextIdentity() throws Exception
	{
		a.start();
		a.connect();
		a.storage.held = true;
		a.approve("code-1");
		runUntilSaveQueued(a);
		String earlier = a.server.liveRefresh.values().iterator().next();

		a.session.connect();
		a.work.runAll();
		a.storage.held = false;
		a.until(view -> view.phase() == Phase.AWAITING_BROWSER && view.copyableUrl() != null);
		assertNull("the superseded Connect saved nothing", saved());

		a.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_A)));
		a.approve("code-2");
		SessionView view = a.until(Phase.CONNECTED);
		assertEquals("u-2", view.accountId());
		SavedConnection after = saved();
		assertNotEquals(earlier, after.refreshToken());
		assertEquals("only the second approval is on disk", 2, a.server.liveRefresh.size());
	}

	@Test
	public void fileAndNetworkWorkRunsOnlyOnTheStorageExecutor() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		a.session.shutdown();
		a.settle();
		a.start();
		a.until(Phase.CONNECTED);
		a.session.logout();
		a.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);
		a.settle();

		assertTrue("blocking work off the storage executor: " + a.offStorage, a.offStorage.isEmpty());
		assertTrue("every saved-connection operation took the lock there", a.onStorage.contains("lock"));
		assertTrue(a.onStorage.contains("refresh"));
		assertTrue(a.onStorage.contains("replaced"));
		assertTrue(a.onStorage.contains("delete"));
		assertTrue("the logout tombstone is written there too", a.onStorage.contains("logout-replaced"));
	}

	@Test
	public void aLockTheFileSystemCannotTakeNeverRefreshes() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		a.session.shutdown();
		a.settle();
		String before = saved().refreshToken();
		a.faults = stage -> {
			if (stage.equals("lock"))
			{
				throw new IOException("locking unsupported");
			}
		};

		a.start();
		SessionView view = a.until(Phase.UNREACHABLE);
		assertEquals(Outcome.STORAGE_FAILED, view.outcome());
		assertEquals("never refreshed unlocked", 0, a.refreshes.get());
		assertEquals(before, saved().refreshToken());

		a.faults = ConnectionStore.Faults.NONE;
		a.session.recheck();
		a.until(Phase.CONNECTED);
		assertEquals(1, a.refreshes.get());
	}

	@Test
	public void aConnectThatCouldNotReadItsBaselineNeverReplacesASavedConnection() throws Exception
	{
		a.start();
		a.connectAndApprove(Phase.CONNECTED);
		String family = familyOf(saved().refreshToken());
		try (SessionHarness c = new SessionHarness(hintFile, a.server))
		{
			c.lockWait = Duration.ofMillis(100);
			c.start();
			c.until(Phase.CONNECTED);
			SavedConnection rotated = saved();
			// Another holder keeps the lock while this Connect reads its baseline,
			// so the Connect cannot prove which revision it began from.
			SessionHarness.store(a.connectionsDir).locked(ServerOrigin.parse(a.origin()), Duration.ofSeconds(5), held -> {
				try
				{
					c.connect();
				}
				catch (InterruptedException e)
				{
					throw new AssertionError(e);
				}
				return null;
			});
			c.approve("code-2");
			c.until(Phase.CONNECTED);
			c.untilRequested(OkHttpSessionLogout.LOGOUT_PATH, 1);
			assertEquals("the saved family survives", family, familyOf(saved().refreshToken()));
			assertEquals(rotated.revision() + 2, saved().revision());
		}
	}

	/** Runs everything but the held storage queue until a verified Connect has queued its save. */
	private static void runUntilSaveQueued(SessionHarness h) throws InterruptedException
	{
	while (h.storage.queue.isEmpty())
		{
			if (!h.work.runNext(Duration.ofSeconds(20)))
			{
				throw new AssertionError("never asked to save");
			}
			h.work.runAll();
			h.ui.runAll();
		}
	}
}
