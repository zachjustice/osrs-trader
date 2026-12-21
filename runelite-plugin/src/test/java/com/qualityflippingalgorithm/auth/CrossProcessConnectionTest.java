package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_A;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.ScriptedServer;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.attribute.BasicFileAttributes;
import java.nio.file.attribute.PosixFilePermissions;
import java.time.Duration;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.stream.Collectors;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * The saved connection shared by separate RuneLite processes,
 * with real JVMs ({@link ConnectionPeer}) on one temporary private directory
 * and one scripted token server that enforces rotation and reuse. Proves that
 * simultaneous startups rotate one at a time from whatever is current on
 * disk, that a process killed at any persistence boundary leaves state a
 * peer finishes without a new request ID or family, that a delayed answer
 * holds the lock while a peer waits or defers, that a late approval or a
 * stale cleanup cannot replace or delete a newer revision, and that a lock
 * held elsewhere, failing or insecure never permits a refresh. The lock file
 * itself is never replaced. Log out waits for a peer's refresh
 * under the lock and removes what it rotated; a peer sees the logout before
 * refreshing; a Connect begun before it installs nothing; and a process killed
 * between the tombstone and the removal still leaves the connection ended.
 */
public class CrossProcessConnectionTest
{
	private static final Duration WAIT = Duration.ofSeconds(30);

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private ScriptedServer server;
	private ServerOrigin origin;
	private Path dir;
	private final List<Process> started = new ArrayList<>();

	@Before
	public void setUp() throws Exception
	{
		server = new ScriptedServer();
		server.respond(OkHttpTokenExchange.TOKEN_PATH, server::token);
		origin = ServerOrigin.parse(server.origin());
		dir = temp.getRoot().toPath().resolve("flipcopilot").resolve("connections");
	}

	@After
	public void tearDown()
	{
		for (Process process : started)
		{
			process.destroyForcibly();
		}
		server.close();
	}

	// -- helpers -------------------------------------------------------------

	/** A running peer and its output. */
	private final class Peer
	{
		private final BlockingQueue<Optional<String>> lines = new LinkedBlockingQueue<>();
		final Process process;

		Peer(String... args) throws IOException
		{
			List<String> command = new ArrayList<>();
			command.add(Paths.get(System.getProperty("java.home"), "bin", "java").toString());
			command.add("-cp");
			command.add(System.getProperty("java.class.path"));
			command.add(ConnectionPeer.class.getName());
			command.add(dir.toString());
			command.add(origin.toString());
			for (String arg : args)
			{
				command.add(arg);
			}
			process = new ProcessBuilder(command).redirectErrorStream(true).start();
			started.add(process);
			// A reader thread, so a peer that hangs fails the wait instead of blocking the build.
			BufferedReader out = new BufferedReader(new InputStreamReader(process.getInputStream(), StandardCharsets.UTF_8));
			Thread reader = new Thread(() -> {
				try
				{
					String line;
					while ((line = out.readLine()) != null)
					{
						lines.add(Optional.of(line));
					}
				}
				catch (IOException e)
				{
					// The pipe closed under a destroyed process; the end marker below says so.
				}
				lines.add(Optional.empty());
			}, "peer-output");
			reader.setDaemon(true);
			reader.start();
		}

		/** The next line starting with {@code prefix}, skipping anything the JVM printed. */
		String line(String prefix) throws InterruptedException
		{
			StringBuilder skipped = new StringBuilder();
			long giveUp = System.nanoTime() + WAIT.toNanos();
			while (true)
			{
				Optional<String> next = lines.poll(Math.max(0, giveUp - System.nanoTime()), TimeUnit.NANOSECONDS);
				if (next == null)
				{
					throw new AssertionError("peer printed no " + prefix + " within " + WAIT + "; printed:\n" + skipped);
				}
				if (!next.isPresent())
				{
					lines.add(next);
					throw new AssertionError("peer ended without " + prefix + "; printed:\n" + skipped);
				}
				if (next.get().startsWith(prefix))
				{
					return next.get();
				}
				skipped.append(next.get()).append('\n');
			}
		}

		void proceed() throws IOException
		{
			OutputStream in = process.getOutputStream();
			in.write('\n');
			in.flush();
		}

		int exit() throws InterruptedException
		{
			assertTrue("peer finished", process.waitFor(WAIT.toMillis(), TimeUnit.MILLISECONDS));
			return process.exitValue();
		}
	}

	/** Starts a family on the server and saves its credential at {@code revision}. */
	private String seed(String family, long revision) throws Exception
	{
		String refresh = server.newSecret();
		server.liveRefresh.put(family, refresh);
		SessionHarness.store(dir).locked(origin, WAIT, file -> {
			file.write(new SavedConnection(origin.toString(), DEVICE_A, refresh, revision, null));
			return null;
		});
		return refresh;
	}

	private SavedConnection saved() throws Exception
	{
		return SessionHarness.store(dir).locked(origin, WAIT, ConnectionStore.Locked::read);
	}

	private Long tombstone() throws Exception
	{
		return SessionHarness.store(dir).locked(origin, WAIT, ConnectionStore.Locked::logoutRevision);
	}

	/** The saved file read without the lock another process is holding; replacement is atomic. */
	private SavedConnection unlockedRead() throws IOException
	{
		Path file = dir.resolve(ConnectionStore.key(origin) + ".json");
		return SavedConnection.parse(new String(Files.readAllBytes(file), StandardCharsets.UTF_8), origin.toString());
	}

	private List<Seen> refreshes()
	{
		return server.requests(OkHttpTokenExchange.TOKEN_PATH).stream()
			.filter(s -> "refresh_token".equals(s.form.get("grant_type")))
			.collect(Collectors.toList());
	}

	private Path lockFile()
	{
		return dir.resolve(ConnectionStore.key(origin) + ".lock");
	}

	@Test
	public void gameLogoutKeepsAWindowsConnectionAndDeviceSignOutEndsBothWindows() throws Exception
	{
		seed("shared-window", 1);
		server.byDefault(OkHttpIdentityCheck.ME_PATH,
			new Reply(200, SessionHarness.me("u-1", "Op", "active", DEVICE_A)));
		Peer first = new Peer("game-window");
		Peer second = new Peer("game-window");
		assertEquals("GAME_LOGOUT_CONNECTED", first.line("GAME_LOGOUT"));
		assertEquals("GAME_LOGOUT_CONNECTED", second.line("GAME_LOGOUT"));
		assertNotNull(saved());

		Peer signingOut = new Peer("logout");
		signingOut.line("STARTED");
		assertTrue(signingOut.line("LOGOUT").startsWith("LOGOUT DONE"));
		first.proceed();
		second.proceed();
		assertEquals("SIGNED_OUT", first.line("SIGNED_OUT"));
		assertEquals("SIGNED_OUT", second.line("SIGNED_OUT"));
		assertNull(saved());
		assertEquals(0, first.exit());
		assertEquals(0, second.exit());
	}

	/** The lock file's identity (device and inode on POSIX); null where the platform has none. */
	private Object lockIdentity() throws IOException
	{
		return Files.readAttributes(lockFile(), BasicFileAttributes.class, LinkOption.NOFOLLOW_LINKS).fileKey();
	}

	private void untilRefreshes(int count) throws InterruptedException
	{
		long giveUp = System.nanoTime() + WAIT.toNanos();
		synchronized (server.seen)
		{
			while (refreshes().size() < count)
			{
				long left = TimeUnit.NANOSECONDS.toMillis(giveUp - System.nanoTime());
				if (left <= 0)
				{
					fail("expected " + count + " refreshes, saw " + refreshes().size());
				}
				server.seen.wait(left);
			}
		}
	}

	/** The access credential in a {@code RESUME RESUMED <token>} line. */
	private static String token(String line)
	{
		String[] parts = line.split(" ");
		assertEquals(line, "RESUMED", parts[1]);
		return parts[2];
	}

	/** The access credential a recorded token answer carried. */
	private static String accessIn(String answer)
	{
		int start = answer.indexOf("\"access_token\":\"") + "\"access_token\":\"".length();
		return answer.substring(start, answer.indexOf('"', start));
	}

	// -- scenarios -----------------------------------------------------------

	@Test
	public void simultaneousStartupsRotateOneAtATimeFromWhatIsOnDisk() throws Exception
	{
		seed("family-1", 1);
		Object lock = lockIdentity();
		int count = 4;
		List<Peer> peers = new ArrayList<>();
		for (int i = 0; i < count; i++)
		{
			peers.add(new Peer("resume"));
		}
		Set<String> tokens = new HashSet<>();
		for (Peer peer : peers)
		{
			tokens.add(token(peer.line("RESUME")));
			assertEquals(0, peer.exit());
		}

		assertEquals("each process holds its own access credential", count, tokens.size());
		List<Seen> sent = refreshes();
		assertEquals(count, sent.size());
		Set<String> presented = new HashSet<>();
		for (Seen request : sent)
		{
			presented.add(request.form.get("refresh_token"));
		}
		assertEquals("every rotation presented the credential current on disk", count, presented.size());
		assertTrue("no consumed credential was ever reused", server.revokedFamilies.isEmpty());
		assertEquals("one family", 1, server.liveRefresh.size());
		SavedConnection after = saved();
		assertEquals(server.liveRefresh.get("family-1"), after.refreshToken());
		assertNull(after.pendingRequestId());
		assertEquals("a pending and a replacement write per rotation", 1 + 2 * count, after.revision());
		assertEquals("the lock file is never replaced", lock, lockIdentity());
	}

	@Test
	public void aPeerFinishesAfterAProcessDiesAtEachPersistenceBoundary() throws Exception
	{
		// stage#n, whether the dead process's request reached the server, whether its pending ID was durable
		Object[][] boundaries = {
			{"move#1", false, false},
			{"replaced#1", false, true},
			{"send#1", false, true},
			{"answered#1", true, true},
			{"temp#2", true, true},
			{"move#2", true, true},
			{"replaced#2", true, false},
		};
		int family = 0;
		for (Object[] boundary : boundaries)
		{
			String stage = (String) boundary[0];
			boolean reached = (Boolean) boundary[1];
			boolean pendingKept = (Boolean) boundary[2];
			String name = "family-" + (++family);
			dir = temp.newFolder(stage.replace('#', '-')).toPath().resolve("connections");
			String original = seed(name, 1);
			Object lock = lockIdentity();
			int before = refreshes().size();

			Peer dying = new Peer("resume", "--halt=" + stage);
			assertEquals(stage + ": died there", ConnectionPeer.HALTED, dying.exit());
			List<Seen> sent = refreshes().subList(before, refreshes().size());
			assertEquals(stage + ": request reached the server", reached ? 1 : 0, sent.size());
			SavedConnection left = saved();
			assertEquals(stage + ": pending ID left on disk", pendingKept, left.pendingRequestId() != null);
			if (reached && pendingKept)
			{
				assertEquals(stage, original, left.refreshToken());
				assertEquals(stage, sent.get(0).form.get("refresh_request_id"), left.pendingRequestId());
			}

			Peer next = new Peer("resume");
			String access = token(next.line("RESUME"));
			assertEquals(0, next.exit());
			List<Seen> all = refreshes().subList(before, refreshes().size());
			Seen resumed = all.get(all.size() - 1);
			if (pendingKept)
			{
				assertEquals(stage + ": the saved request ID is resumed, never replaced",
					left.pendingRequestId(), resumed.form.get("refresh_request_id"));
				assertEquals(stage, left.refreshToken(), resumed.form.get("refresh_token"));
			}
			if (reached && pendingKept)
			{
				assertEquals(stage + ": the server recovered the same answer",
					accessIn(server.recoveries.get(original)[2]), access);
			}
			if (!reached && !pendingKept)
			{
				assertEquals(stage + ": a new operation for the untouched credential", original,
					resumed.form.get("refresh_token"));
			}
			SavedConnection after = saved();
			assertEquals(stage, server.liveRefresh.get(name), after.refreshToken());
			assertNull(stage, after.pendingRequestId());
			assertFalse(stage + ": no family was revoked", server.revokedFamilies.contains(name));
			assertEquals(stage + ": the lock file is never replaced", lock, lockIdentity());
		}
	}

	@Test
	public void aProcessKilledWhileItsAnswerIsDelayedIsRecoveredByAPeer() throws Exception
	{
		String original = seed("family-1", 1);
		CountDownLatch release = new CountDownLatch(1);
		AtomicInteger calls = new AtomicInteger();
		server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			Reply reply = server.token(request);
			if (calls.incrementAndGet() == 1)
			{
				// Committed on the server; the answer is late and its reader dies.
				reply.hold = release;
			}
			return reply;
		});

		Peer dying = new Peer("resume");
		untilRefreshes(1);
		dying.process.destroyForcibly();
		assertTrue(dying.process.waitFor(WAIT.toMillis(), TimeUnit.MILLISECONDS));
		release.countDown();
		String pending = saved().pendingRequestId();
		assertEquals(refreshes().get(0).form.get("refresh_request_id"), pending);

		Peer next = new Peer("resume");
		assertEquals(accessIn(server.recoveries.get(original)[2]), token(next.line("RESUME")));
		assertEquals(0, next.exit());
		assertEquals(pending, refreshes().get(1).form.get("refresh_request_id"));
		assertEquals(original, refreshes().get(1).form.get("refresh_token"));
		assertEquals(server.liveRefresh.get("family-1"), saved().refreshToken());
		assertTrue(server.revokedFamilies.isEmpty());
	}

	@Test
	public void aDelayedAnswerHoldsTheLockWhileOnePeerWaitsAndAnotherDefers() throws Exception
	{
		String original = seed("family-1", 1);
		CountDownLatch release = new CountDownLatch(1);
		AtomicInteger calls = new AtomicInteger();
		server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			Reply reply = server.token(request);
			if (calls.incrementAndGet() == 1)
			{
				reply.hold = release;
			}
			return reply;
		});

		Peer first = new Peer("resume");
		untilRefreshes(1);
		Peer waiting = new Peer("resume", "--lock-wait=" + WAIT.toMillis());
		waiting.line("STARTED");
		Peer deferring = new Peer("resume", "--lock-wait=200");
		assertEquals("contention defers the work", "RESUME UNAVAILABLE", deferring.line("RESUME"));
		assertEquals(0, deferring.exit());
		assertEquals("nothing else was sent while the lock was held", 1, refreshes().size());
		assertEquals("the deferred peer left the pending operation alone",
			refreshes().get(0).form.get("refresh_request_id"), unlockedRead().pendingRequestId());

		release.countDown();
		String firstToken = token(first.line("RESUME"));
		String waitingToken = token(waiting.line("RESUME"));
		assertEquals(0, first.exit());
		assertEquals(0, waiting.exit());
		assertNotEquals(firstToken, waitingToken);
		assertEquals("the waiting peer rotated the first one's successor",
			server.recoveries.get(original)[1], refreshes().get(1).form.get("refresh_token"));
		assertEquals(2, refreshes().size());
		assertTrue(server.revokedFamilies.isEmpty());
	}

	@Test
	public void aLateApprovalInAnotherProcessCannotReplaceTheNewerConnection() throws Exception
	{
		seed("family-1", 1);
		String approved = server.newSecret();
		Peer connecting = new Peer("connect", SessionHarness.DEVICE_B, approved);
		assertEquals("BASELINE 1", connecting.line("BASELINE"));

		Peer rotating = new Peer("resume");
		token(rotating.line("RESUME"));
		assertEquals(0, rotating.exit());
		connecting.proceed();
		assertEquals("SAVE OBSOLETE", connecting.line("SAVE"));
		assertEquals(0, connecting.exit());
		SavedConnection after = saved();
		assertEquals(server.liveRefresh.get("family-1"), after.refreshToken());
		assertEquals(DEVICE_A, after.deviceId());
		assertEquals(3, after.revision());

		// The same approval begun from the current revision is installed.
		Peer current = new Peer("connect", SessionHarness.DEVICE_B, approved);
		assertEquals("BASELINE 3", current.line("BASELINE"));
		current.proceed();
		assertEquals("SAVE DONE", current.line("SAVE"));
		assertEquals(0, current.exit());
		assertEquals(approved, saved().refreshToken());
		assertEquals(4, saved().revision());
	}

	@Test
	public void terminalCleanupDeletesOnlyTheRevisionItAttempted() throws Exception
	{
		seed("family-1", 1);
		Object lock = lockIdentity();
		Peer stale = new Peer("resume-then-forget");
		token(stale.line("RESUME"));
		Peer rotating = new Peer("resume");
		token(rotating.line("RESUME"));
		assertEquals(0, rotating.exit());
		SavedConnection newer = saved();

		stale.proceed();
		assertEquals("FORGET SKIPPED", stale.line("FORGET"));
		assertEquals(0, stale.exit());
		assertEquals("a newer revision is never deleted", newer.revision(), saved().revision());

		Peer owner = new Peer("resume-then-forget");
		token(owner.line("RESUME"));
		owner.proceed();
		assertEquals("FORGET DONE", owner.line("FORGET"));
		assertEquals(0, owner.exit());
		assertNull(saved());
		assertTrue("the lock file stays", Files.exists(lockFile(), LinkOption.NOFOLLOW_LINKS));
		assertEquals(lock, lockIdentity());
	}

	@Test
	public void aHeldFailingOrInsecureLockNeverPermitsARefresh() throws Exception
	{
		seed("family-1", 1);
		Path java = Paths.get(System.getProperty("java.home"), "bin", "java");
		Process holder = new ProcessBuilder(java.toString(), "-cp", System.getProperty("java.class.path"),
			ConnectionLockHolder.class.getName(), dir.toString(), origin.toString()).redirectErrorStream(true).start();
		started.add(holder);
		BufferedReader held = new BufferedReader(new InputStreamReader(holder.getInputStream(), StandardCharsets.UTF_8));
		String line;
		while ((line = held.readLine()) != null && !line.equals("LOCKED"))
		{
			// skip anything the JVM printed first
		}
		assertEquals("LOCKED", line);
		Peer busy = new Peer("resume", "--lock-wait=200");
		assertEquals("RESUME UNAVAILABLE", busy.line("RESUME"));
		assertEquals(0, busy.exit());
		holder.getOutputStream().close();
		assertTrue(holder.waitFor(WAIT.toMillis(), TimeUnit.MILLISECONDS));

		Peer failing = new Peer("resume", "--fail=lock");
		assertEquals("RESUME STORAGE IO", failing.line("RESUME"));
		assertEquals(0, failing.exit());

		if (PrivateStorage.isPosix(dir))
		{
			Files.setPosixFilePermissions(lockFile(), PosixFilePermissions.fromString("rw-r--r--"));
			Peer insecure = new Peer("resume");
			assertEquals("RESUME STORAGE INSECURE", insecure.line("RESUME"));
			assertEquals(0, insecure.exit());
			Files.setPosixFilePermissions(lockFile(), PosixFilePermissions.fromString("rw-------"));
		}
		assertTrue("no refresh without the lock", refreshes().isEmpty());
		assertNotNull(saved().refreshToken());

		Peer free = new Peer("resume");
		token(free.line("RESUME"));
		assertEquals(0, free.exit());
		assertEquals(1, refreshes().size());
	}

	// -- log out -------------------------------------------------------------

	@Test
	public void logoutWaitsForAPeersRefreshAndRemovesTheCredentialItRotated() throws Exception
	{
		String original = seed("family-1", 1);
		CountDownLatch release = new CountDownLatch(1);
		AtomicInteger calls = new AtomicInteger();
		server.respond(OkHttpTokenExchange.TOKEN_PATH, request -> {
			Reply reply = server.token(request);
			if (calls.incrementAndGet() == 1)
			{
				reply.hold = release;
			}
			return reply;
		});

		Peer refreshing = new Peer("resume");
		untilRefreshes(1);
		Peer leaving = new Peer("logout", "--lock-wait=" + WAIT.toMillis());
		leaving.line("STARTED");
		release.countDown();
		token(refreshing.line("RESUME"));
		assertEquals(0, refreshing.exit());
		String rotated = server.recoveries.get(original)[1];
		assertEquals("the logout removed the credential the peer rotated", "LOGOUT DONE " + rotated,
			leaving.line("LOGOUT"));
		assertEquals(0, leaving.exit());
		assertNull(saved());
		assertTrue("the tombstone is above every revision so far", tombstone() > 3);
		assertEquals(1, refreshes().size());
	}

	@Test
	public void aPeerObservesALogoutBeforeRefreshingAgain() throws Exception
	{
		seed("family-1", 1);
		Peer staying = new Peer("resume-then-resume");
		token(staying.line("RESUME"));

		Peer leaving = new Peer("logout");
		assertTrue(leaving.line("LOGOUT").startsWith("LOGOUT DONE "));
		assertEquals(0, leaving.exit());
		int sent = refreshes().size();

		staying.proceed();
		assertEquals("SINCE true", staying.line("SINCE"));
		assertEquals("RESUME LOGGED_OUT", staying.line("RESUME"));
		assertEquals(0, staying.exit());
		assertEquals("nothing was refreshed after the logout", sent, refreshes().size());
	}

	@Test
	public void aConnectBegunBeforeALogoutInAnotherProcessInstallsNothing() throws Exception
	{
		seed("family-1", 1);
		String approved = server.newSecret();
		Peer connecting = new Peer("connect", DEVICE_A, approved);
		assertEquals("BASELINE 1", connecting.line("BASELINE"));

		Peer leaving = new Peer("logout");
		leaving.line("LOGOUT");
		assertEquals(0, leaving.exit());
		connecting.proceed();
		assertEquals("SAVE LOGGED_OUT", connecting.line("SAVE"));
		assertEquals(0, connecting.exit());
		assertNull("the stale approval did not recreate the connection", saved());

		// A Connect begun after the logout is installed above the tombstone.
		Long logout = tombstone();
		Peer later = new Peer("connect", DEVICE_A, approved);
		assertEquals("BASELINE " + logout, later.line("BASELINE"));
		later.proceed();
		assertEquals("SAVE DONE", later.line("SAVE"));
		assertEquals(0, later.exit());
		assertEquals(approved, saved().refreshToken());
		assertTrue(saved().revision() > logout);
	}

	@Test
	public void aLogoutKilledBetweenItsTombstoneAndTheRemovalStillEndsTheConnection() throws Exception
	{
		seed("family-1", 1);
		Peer dying = new Peer("logout", "--halt=logout-replaced#1");
		assertEquals(ConnectionPeer.HALTED, dying.exit());
		assertNotNull("the credential was not removed yet", saved());
		assertNotNull(tombstone());

		Peer next = new Peer("resume");
		assertEquals("RESUME LOGGED_OUT", next.line("RESUME"));
		assertEquals(0, next.exit());
		assertNull(saved());
		assertTrue("an ended connection is never refreshed", refreshes().isEmpty());
	}
}
