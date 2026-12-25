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
import static org.junit.Assume.assumeTrue;

import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.ScriptedServer;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Outcome;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.attribute.PosixFilePermissions;
import java.time.Duration;
import java.util.List;
import java.util.concurrent.atomic.AtomicReference;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * The saved connection through {@link PluginSession}, end to end with
 * {@link SessionHarness}: Connect saves the refresh credential privately,
 * a restart renews it and binds only the saved Linked device, and Log out,
 * refusals, mismatches, origin switches and file failures each leave the
 * saved state exactly as ADR 0012 says.
 */
public class SavedConnectionSessionTest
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

	private Path savedFile(String origin)
	{
		return h.connectionsDir.resolve(ConnectionStore.key(ServerOrigin.parse(origin)) + ".json");
	}

	private String fileText(String origin) throws IOException
	{
		return new String(Files.readAllBytes(savedFile(origin)), StandardCharsets.UTF_8);
	}

	private List<Seen> refreshes(ScriptedServer server)
	{
		return server.requests(OkHttpTokenExchange.TOKEN_PATH).stream()
			.filter(s -> "refresh_token".equals(s.form.get("grant_type")))
			.collect(java.util.stream.Collectors.toList());
	}

	/** Connect, then close RuneLite: only what is on disk survives. */
	private void connectAndRestart() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.session.shutdown();
		h.settle();
	}

	@Test
	public void connectSavesTheRefreshCredentialPrivatelyAndNothingElse() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);

		SavedConnection saved = h.saved(h.origin());
		assertNotNull("Connect saved the connection", saved);
		assertEquals(DEVICE_A, saved.deviceId());
		assertTrue("a fresh connection starts at a random positive revision", saved.revision() >= 1);
		assertNull(saved.pendingRequestId());
		assertEquals("the live refresh credential the server issued",
			h.server.liveRefresh.values().iterator().next(), saved.refreshToken());
		String text = fileText(h.origin());
		assertFalse("the access credential never leaves memory", text.contains("bearer-1"));
		if (PrivateStorage.isPosix(h.connectionsDir))
		{
			assertEquals("rwx------", PosixFilePermissions.toString(Files.getPosixFilePermissions(h.connectionsDir)));
			assertEquals("rw-------", PosixFilePermissions.toString(Files.getPosixFilePermissions(savedFile(h.origin()))));
		}
		assertFalse("configuration holds no credential", h.hintStorage.contents().contains(saved.refreshToken()));
	}

	@Test
	public void aRestartRefreshesBindsTheSavedDeviceAndServesPersonalRequests() throws Exception
	{
		connectAndRestart();
		String before = h.saved(h.origin()).refreshToken();
		long revision = h.saved(h.origin()).revision();

		h.start();
		SessionView view = h.until(Phase.CONNECTED);
		assertEquals(DEVICE_A, view.deviceId());
		assertEquals("no Browser", 1, h.browser.opened.size());

		Seen refresh = refreshes(h.server).get(0);
		assertEquals(4, refresh.form.size());
		assertEquals(OkHttpTokenExchange.CLIENT_ID, refresh.form.get("client_id"));
		assertEquals(before, refresh.form.get("refresh_token"));
		assertTrue(SavedConnection.isSecret(refresh.form.get("refresh_request_id")));
		assertNull("no Authorization header", refresh.authorization);
		assertNull("no cookie", refresh.cookie);
		assertTrue("no query", refresh.query == null);

		SavedConnection after = h.saved(h.origin());
		assertNotEquals("the replacement is saved", before, after.refreshToken());
		assertNull("and the pending request is cleared with it", after.pendingRequestId());
		assertEquals("one write for the pending ID, one for the replacement", revision + 2, after.revision());

		SessionAuthorization auth = h.session.authorization();
		assertNotNull(auth);
		assertEquals("Bearer bearer-2", auth.sign(new okhttp3.Request.Builder().url(h.origin() + "/api/flips").build())
			.header("Authorization"));
		assertEquals("Bearer bearer-2", h.server.requests(OkHttpIdentityCheck.ME_PATH).get(1).authorization);
	}

	@Test
	public void thePendingRequestIsSavedBeforeTheRefreshIsSent() throws Exception
	{
		connectAndRestart();
		AtomicReference<String> onDisk = new AtomicReference<>();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			try
			{
				onDisk.set(fileText(h.origin()));
			}
			catch (IOException e)
			{
				onDisk.set("unreadable");
			}
			return h.server.token(request);
		});
		h.start();
		h.until(Phase.CONNECTED);
		String id = refreshes(h.server).get(0).form.get("refresh_request_id");
		assertTrue("the request ID was durable when the server saw it", onDisk.get().contains(id));
	}

	@Test
	public void anUnansweredRefreshKeepsTheCredentialAndRetriesTheSameRequest() throws Exception
	{
		connectAndRestart();
		String credential = h.saved(h.origin()).refreshToken();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, Reply.dropped());

		h.start();
		SessionView view = h.until(Phase.UNREACHABLE);
		assertNull(view.deviceId());
		assertNull(h.session.authorization());
		SavedConnection kept = h.saved(h.origin());
		assertEquals(credential, kept.refreshToken());
		String pending = kept.pendingRequestId();
		assertEquals(refreshes(h.server).get(0).form.get("refresh_request_id"), pending);

		for (Reply failure : List.of(new Reply(503, "{}"), new Reply(429, "{}").header("Retry-After", "5"),
			new Reply(200, "{\"access_token\":\"x\"}"), new Reply(302, "").header("Location", "https://elsewhere.example")))
		{
			h.server.script(OkHttpTokenExchange.TOKEN_PATH, failure);
			h.session.recheck();
			SessionView after = h.until(v -> v.phase() == Phase.UNREACHABLE || v.phase() == Phase.CONNECTED);
			assertEquals("after " + failure.status + " (" + refreshes(h.server).size() + " refreshes sent)",
				Phase.UNREACHABLE, after.phase());
			assertEquals(credential, h.saved(h.origin()).refreshToken());
			assertEquals("a retry never mints a new ID for the credential", pending, h.saved(h.origin()).pendingRequestId());
			if (failure.headers.containsKey("Retry-After"))
			{
				h.clock.now += 5_000;
			}
		}

		h.session.recheck();
		h.until(Phase.CONNECTED);
		for (Seen sent : refreshes(h.server))
		{
			assertEquals(pending, sent.form.get("refresh_request_id"));
		}
		assertNull(h.saved(h.origin()).pendingRequestId());
	}

	@Test
	public void aDefinitiveRefusalRemovesTheSavedConnection() throws Exception
	{
		connectAndRestart();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(400,
			"{\"error\":\"invalid_grant\",\"error_description\":\"The authorization grant is invalid, expired, or already used.\"}"));
		h.start();
		SessionView view = h.until(Phase.RECONNECT_REQUIRED);
		assertEquals(Outcome.SIGNED_OUT, view.outcome());
		assertNull(h.saved(h.origin()));
		assertTrue("the lock file stays", Files.exists(h.connectionsDir.resolve(
			ConnectionStore.key(ServerOrigin.parse(h.origin())) + ".lock")));
		assertEquals("the device hint stays for Reconnect", DEVICE_A, h.hintFor(h.origin()));
	}

	@Test
	public void anotherRefusalIsNotDefinitiveAndAsksToCheckTheServer() throws Exception
	{
		connectAndRestart();
		String credential = h.saved(h.origin()).refreshToken();
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(400, "{\"error\":\"invalid_request\"}"));
		h.start();
		SessionView view = h.until(Phase.UNREACHABLE);
		assertEquals("an incompatible server is told apart from a wait", Outcome.INCOMPATIBLE_SERVER, view.outcome());
		SavedConnection kept = h.saved(h.origin());
		assertEquals(credential, kept.refreshToken());
		String pending = kept.pendingRequestId();
		assertEquals("the pending request is kept for a later check",
			refreshes(h.server).get(0).form.get("refresh_request_id"), pending);

		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(404, "{\"detail\":\"not found\"}"));
		h.session.recheck();
		h.until(v -> v.phase() == Phase.UNREACHABLE && refreshes(h.server).size() == 2);
		assertEquals(Outcome.INCOMPATIBLE_SERVER, h.last().outcome());
		assertEquals(pending, h.saved(h.origin()).pendingRequestId());

		h.session.recheck();
		h.until(Phase.CONNECTED);
		assertEquals(pending, refreshes(h.server).get(2).form.get("refresh_request_id"));
	}

	@Test
	public void aResumedCredentialForAnotherDeviceIsRemovedAndNotBound() throws Exception
	{
		connectAndRestart();
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_B)));
		h.start();
		SessionView view = h.until(Phase.RECONNECT_REQUIRED);
		assertEquals(Outcome.IDENTITY_REJECTED, view.outcome());
		assertNull(view.deviceId());
		assertNull(h.session.authorization());
		assertNull("the mismatched saved state is gone", h.saved(h.origin()));
		assertEquals("the verified hint is untouched", DEVICE_A, h.hintFor(h.origin()));
	}

	@Test
	public void aRevokedFamilyFoundByApiMeSignsOut() throws Exception
	{
		connectAndRestart();
		h.server.script(OkHttpIdentityCheck.ME_PATH, new Reply(401, "{\"detail\":\"x\",\"code\":\"authentication_required\"}"));
		h.start();
		assertEquals(Outcome.SIGNED_OUT, h.until(Phase.RECONNECT_REQUIRED).outcome());
		assertNull(h.session.authorization());
	}

	@Test
	public void shutdownKeepsTheSavedConnection() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		String before = fileText(h.origin());
		h.session.shutdown();
		h.settle();
		assertEquals(before, fileText(h.origin()));
		assertTrue("shutdown sends nothing", h.server.requests(OkHttpSessionLogout.LOGOUT_PATH).isEmpty());
	}

	@Test
	public void aResumeFinishingAfterTheWorkExecutorShutsDownDropsItsAnswerQuietly() throws Exception
	{
		connectAndRestart();
		h.storage.held = true;
		h.start();
		assertEquals(1, h.storage.queue.size());
		h.session.shutdown();
		h.work.rejecting = true;
		h.storage.held = false;
		// A rejected hand-off would throw out of the storage task here.
		h.storage.runAll();
		assertTrue(h.work.queue.isEmpty());
		assertNull(h.session.authorization());
		assertNotNull(h.saved(h.origin()).refreshToken());
	}

	@Test
	public void logoutRemovesTheSavedConnectionAndRevokesItsFamily() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		String credential = h.saved(h.origin()).refreshToken();
		h.session.logout();
		h.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);
		h.settle();
		assertNull(h.saved(h.origin()));
		assertEquals(credential, h.server.requests(OkHttpTokenRevocation.REVOKE_PATH).get(0).form.get("token"));
		assertEquals("the shared family is revoked", 1, h.server.revokedFamilies.size());

		h.session.shutdown();
		h.start();
		assertNotEquals("a restart after Log out does not sign back in", Phase.CONNECTED, h.last().phase());
		assertTrue(refreshes(h.server).isEmpty());
	}

	@Test
	public void shutdownImmediatelyAfterLogoutCannotLeaveAConnectionToResume() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.session.logout();
		h.session.shutdown();
		h.settle();
		assertNull("Log out removes the saved credential even when RuneLite closes immediately", h.saved(h.origin()));
	}

	@Test
	public void logoutRemovesTheSharedConnectionWhateverPeerRotatedItAndRevokesTheNewest() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		SavedConnection mine = h.saved(h.origin());
		// Another RuneLite of this installation rotated the shared credential since.
		SavedConnection newer = new SavedConnection(mine.origin(), DEVICE_A, h.server.newSecret(), mine.revision() + 5, null);
		SessionHarness.store(h.connectionsDir).locked(ServerOrigin.parse(h.origin()), Duration.ofSeconds(5), file -> {
			file.write(newer);
			return null;
		});
		h.session.logout();
		h.untilRequested(OkHttpTokenRevocation.REVOKE_PATH, 1);
		h.settle();
		assertNull("Log out is installation-wide: no silent reconnection remains", h.saved(h.origin()));
		assertEquals(newer.refreshToken(), h.server.requests(OkHttpTokenRevocation.REVOKE_PATH).get(0).form.get("token"));
	}

	@Test
	public void aLogoutBeforeTheSaveRunsKeepsTheCredentialOffDisk() throws Exception
	{
		h.start();
		h.connect();
		h.storage.held = true;
		h.approve("code-1");
		// Run everything but the storage queue until the verified Connect queues its save.
		while (h.storage.queue.isEmpty())
		{
			if (!h.work.runNext(Duration.ofSeconds(20)))
			{
				throw new AssertionError("never asked to save");
			}
			h.work.runAll();
			h.ui.runAll();
		}
		assertNotEquals("nothing binds before the credential is saved", Phase.CONNECTED, h.last().phase());
		h.session.logout();
		h.work.runAll();
		h.storage.held = false;
		h.settle();
		assertNull("a Connect logged out before its save ran is never installed", h.saved(h.origin()));
		assertNull(h.session.authorization());
	}

	@Test
	public void originsKeepSeparateConnections() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		String first = h.saved(h.origin()).refreshToken();
		try (ScriptedServer other = new ScriptedServer())
		{
			other.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-9", "Op Other", "active", DEVICE_B)));
			other.respond(OkHttpTokenExchange.TOKEN_PATH, other::token);
			h.session.configure(ServerOrigin.parse(other.origin()));
			h.settle();
			assertEquals("nothing saved for the other origin", Phase.DISCONNECTED, h.last().phase());
			assertTrue(other.seen.isEmpty());

			h.connectAndApprove(Phase.CONNECTED);
			assertEquals(DEVICE_B, h.saved(other.origin()).deviceId());
			assertEquals("the first origin's connection is untouched", first, h.saved(h.origin()).refreshToken());

			h.session.configure(ServerOrigin.parse(h.origin()));
			h.until(Phase.CONNECTED);
			for (Seen sent : refreshes(other))
			{
				assertNotEquals("the other origin never sees the first origin's credential", first, sent.form.get("refresh_token"));
			}
			assertEquals(first, refreshes(h.server).get(0).form.get("refresh_token"));
			assertEquals(DEVICE_A, h.last().deviceId());
		}
	}

	@Test
	public void aLateResumeForAnEarlierOriginChangesNothing() throws Exception
	{
		connectAndRestart();
		try (ScriptedServer other = new ScriptedServer())
		{
			h.start();
			// The resume for the first origin is queued on storage; switch before it runs.
			h.session.configure(ServerOrigin.parse(other.origin()));
			h.work.runAll();
			h.settle();
			assertEquals(Phase.DISCONNECTED, h.last().phase());
			assertNull(h.session.authorization());
			assertTrue(other.seen.isEmpty());
		}
	}

	@Test
	public void aWideDirectoryIsReportedAndNeverUsed() throws Exception
	{
		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		connectAndRestart();
		Files.setPosixFilePermissions(h.connectionsDir, PosixFilePermissions.fromString("rwxr-xr-x"));
		h.start();
		SessionView view = h.until(Phase.RECONNECT_REQUIRED);
		assertEquals(Outcome.STORAGE_FAILED, view.outcome());
		assertEquals(ConnectionStore.Failure.INSECURE.message(), view.storageProblem());
		assertTrue("nothing was sent", refreshes(h.server).isEmpty());

		// Connect still works for this run, and says it was not saved.
		SessionView connected = h.connectAndApprove(Phase.CONNECTED);
		h.settle();
		assertEquals(Outcome.STORAGE_FAILED, h.last().outcome());
		assertEquals(DEVICE_A, connected.deviceId());
		assertEquals("rwxr-xr-x", PosixFilePermissions.toString(Files.getPosixFilePermissions(h.connectionsDir)));
	}

	@Test
	public void aLinkedSavedFileIsNeverRead() throws Exception
	{
		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		connectAndRestart();
		Path file = savedFile(h.origin());
		Path moved = temp.getRoot().toPath().resolve("moved.json");
		Files.move(file, moved);
		Files.createSymbolicLink(file, moved);
		h.start();
		assertEquals(Outcome.STORAGE_FAILED, h.until(Phase.RECONNECT_REQUIRED).outcome());
		assertTrue(refreshes(h.server).isEmpty());
		assertTrue(Files.isSymbolicLink(file));
	}

	@Test
	public void shutdownDuringLockAcquisitionCancelsTheRefresh() throws Exception
	{
		connectAndRestart();
		h.faults = stage -> {
			if ("lock".equals(stage))
			{
				h.session.shutdown();
			}
		};
		h.start();
		h.settle();
		assertTrue(refreshes(h.server).isEmpty());
		assertNull(h.saved(h.origin()).pendingRequestId());
	}

	@Test
	public void aBusyLockDefersWithoutRefreshing() throws Exception
	{
		connectAndRestart();
		h.lockWait = Duration.ofMillis(100);
		AtomicReference<SessionView> during = new AtomicReference<>();
		SessionHarness.store(h.connectionsDir).locked(ServerOrigin.parse(h.origin()), Duration.ofSeconds(5), held -> {
			h.start();
			during.set(h.last());
			return null;
		});
		assertEquals(Phase.UNREACHABLE, during.get().phase());
		assertTrue("never refreshed unlocked", refreshes(h.server).isEmpty());
		h.session.recheck();
		h.until(Phase.CONNECTED);
	}

	@Test
	public void aFailedReplacementKeepsThePreviousCredentialAndItsPendingRequestForRecovery() throws Exception
	{
		connectAndRestart();
		String credential = h.saved(h.origin()).refreshToken();
		AtomicReference<String> pendingSeen = new AtomicReference<>();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			if (!pendingSeen.compareAndSet(null, request.form.get("refresh_request_id")))
			{
				return h.server.token(request);
			}
			// The server commits; the next write here is the replacement.
			h.faults = stage -> {
				if (stage.equals("move"))
				{
					throw new IOException("crash before replacement");
				}
			};
			return h.server.token(request);
		});
		h.start();
		SessionView view = h.until(v -> v.phase() == Phase.UNREACHABLE);
		assertEquals("a failed write is not a reason to approve again", Outcome.STORAGE_FAILED, view.outcome());
		assertNull(h.session.authorization());
		SavedConnection kept = h.saved(h.origin());
		assertEquals("the previous credential is still there", credential, kept.refreshToken());
		assertEquals("with its pending request for recovery", pendingSeen.get(), kept.pendingRequestId());

		// The disk recovers; checking again resumes the same operation and the
		// server returns the successor it committed.
		h.faults = ConnectionStore.Faults.NONE;
		h.session.recheck();
		h.until(Phase.CONNECTED);
		List<Seen> sent = refreshes(h.server);
		assertEquals(2, sent.size());
		assertEquals(pendingSeen.get(), sent.get(1).form.get("refresh_request_id"));
		assertEquals(h.server.liveRefresh.values().iterator().next(), h.saved(h.origin()).refreshToken());
		assertNull(h.saved(h.origin()).pendingRequestId());
		assertTrue("recovery revoked nothing", h.server.revokedFamilies.isEmpty());
		assertEquals("no Browser", 1, h.browser.opened.size());
	}

	@Test
	public void aLostResponseIsRecoveredWithTheSameSuccessorAfterARestart() throws Exception
	{
		connectAndRestart();
		String credential = h.saved(h.origin()).refreshToken();
		// The server commits the rotation; its answer never arrives.
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			h.server.token(request);
			return Reply.dropped();
		});
		h.start();
		h.until(Phase.UNREACHABLE);
		String pending = h.saved(h.origin()).pendingRequestId();
		assertNotNull(pending);
		String successor = h.server.liveRefresh.values().iterator().next();
		assertNotEquals("the server rotated", credential, successor);

		// RuneLite closes and reopens: only the file survives.
		h.session.shutdown();
		h.settle();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, h.server::token);
		h.start();
		SessionView view = h.until(Phase.CONNECTED);
		assertEquals(DEVICE_A, view.deviceId());
		List<Seen> sent = refreshes(h.server);
		assertEquals(2, sent.size());
		assertEquals("the retry carries the saved request", pending, sent.get(1).form.get("refresh_request_id"));
		assertEquals(credential, sent.get(1).form.get("refresh_token"));
		assertEquals("the same successor is saved", successor, h.saved(h.origin()).refreshToken());
		assertEquals(successor, h.server.liveRefresh.values().iterator().next());
		assertNull(h.saved(h.origin()).pendingRequestId());
		assertTrue(h.server.revokedFamilies.isEmpty());
		assertEquals("no Browser", 1, h.browser.opened.size());
	}

	@Test
	public void aRecoveryWithoutAccessSavesTheSuccessorAndRotatesAgainBeforeBinding() throws Exception
	{
		connectAndRestart();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			h.server.token(request);
			return Reply.dropped();
		});
		h.start();
		h.until(Phase.UNREACHABLE);
		String pending = h.saved(h.origin()).pendingRequestId();
		String successor = h.server.liveRefresh.values().iterator().next();
		int meBefore = h.server.requests(OkHttpIdentityCheck.ME_PATH).size();

		h.server.recoveredAccessExpired = true;
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, h.server::token);
		h.session.recheck();
		h.until(Phase.CONNECTED);
		List<Seen> sent = refreshes(h.server);
		assertEquals("lost, recovered, rotated again", 3, sent.size());
		assertEquals(pending, sent.get(1).form.get("refresh_request_id"));
		assertEquals("the recovered successor is what rotates", successor, sent.get(2).form.get("refresh_token"));
		assertNotEquals("under a fresh request", pending, sent.get(2).form.get("refresh_request_id"));
		SavedConnection after = h.saved(h.origin());
		assertEquals(h.server.liveRefresh.values().iterator().next(), after.refreshToken());
		assertNull(after.pendingRequestId());
		assertEquals("/api/me is checked once, with the new bearer", meBefore + 1,
			h.server.requests(OkHttpIdentityCheck.ME_PATH).size());
		String bearer = h.server.requests(OkHttpIdentityCheck.ME_PATH).get(meBefore).authorization;
		assertTrue(bearer, bearer.startsWith("Bearer bearer-"));
		assertTrue(h.server.revokedFamilies.isEmpty());
	}

	@Test
	public void aRecoveryWithoutAccessWhoseNextRotationIsLostKeepsTheSuccessor() throws Exception
	{
		connectAndRestart();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			h.server.token(request);
			return Reply.dropped();
		});
		h.start();
		h.until(Phase.UNREACHABLE);
		String successor = h.server.liveRefresh.values().iterator().next();
		h.server.recoveredAccessExpired = true;
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			if (request.form.get("refresh_token").equals(successor))
			{
				return Reply.dropped();
			}
			return h.server.token(request);
		});
		h.session.recheck();
		h.until(Phase.UNREACHABLE);
		SavedConnection kept = h.saved(h.origin());
		assertEquals("the recovered successor was saved first", successor, kept.refreshToken());
		assertEquals("with the next operation pending", refreshes(h.server).get(2).form.get("refresh_request_id"),
			kept.pendingRequestId());
	}

	@Test
	public void aRetryAfterTheRecoveryWindowAsksForReconnect() throws Exception
	{
		connectAndRestart();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			h.server.token(request);
			return Reply.dropped();
		});
		h.start();
		h.until(Phase.UNREACHABLE);

		h.server.recoveryWindowOver = true;
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, h.server::token);
		h.session.recheck();
		SessionView view = h.until(Phase.RECONNECT_REQUIRED);
		assertEquals(Outcome.RECOVERY_INTERRUPTED, view.outcome());
		assertNull(h.saved(h.origin()));
		assertEquals("the device hint stays for Reconnect", DEVICE_A, h.hintFor(h.origin()));
	}

	@Test
	public void aRevokedFamilyRefusesRecoveryBeforeTheWindowEnds() throws Exception
	{
		connectAndRestart();
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			h.server.token(request);
			return Reply.dropped();
		});
		h.start();
		h.until(Phase.UNREACHABLE);
		SavedConnection pending = h.saved(h.origin());
		assertNotNull(pending.pendingRequestId());
		assertFalse(h.server.recoveryWindowOver);
		String family = h.server.consumedRefresh.get(pending.refreshToken());
		assertNotNull(family);
		h.server.revokedFamilies.add(family);
		h.server.respond(OkHttpTokenExchange.TOKEN_PATH, h.server::token);
		h.session.recheck();
		SessionView view = h.until(Phase.RECONNECT_REQUIRED);
		assertEquals(Outcome.RECOVERY_INTERRUPTED, view.outcome());
		assertNull(h.saved(h.origin()));
		assertEquals(DEVICE_A, h.hintFor(h.origin()));
	}

	@Test
	public void aFailedPendingWriteSendsNothing() throws Exception
	{
		connectAndRestart();
		String before = fileText(h.origin());
		h.faults = stage -> {
			if (stage.equals("move"))
			{
				throw new IOException("disk full");
			}
		};
		h.start();
		SessionView view = h.until(Phase.UNREACHABLE);
		assertEquals(Outcome.STORAGE_FAILED, view.outcome());
		assertTrue("no refresh without a durable request ID", refreshes(h.server).isEmpty());
		assertEquals(before, fileText(h.origin()));
		h.faults = ConnectionStore.Faults.NONE;
		h.session.recheck();
		h.until(Phase.CONNECTED);
	}

	@Test
	public void aFailedSaveAfterConnectIsReportedAndTheConnectionStillWorks() throws Exception
	{
		h.faults = stage -> {
			if (stage.equals("temp"))
			{
				throw new IOException("disk full");
			}
		};
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.settle();
		assertEquals(Outcome.STORAGE_FAILED, h.last().outcome());
		assertEquals(Phase.CONNECTED, h.last().phase());
		assertNotNull(h.session.authorization());
		assertFalse(Files.exists(savedFile(h.origin()), LinkOption.NOFOLLOW_LINKS));
	}
}
