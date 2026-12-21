package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;
import static org.junit.Assume.assumeTrue;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.attribute.PosixFilePermissions;
import java.nio.file.attribute.UserPrincipal;
import java.time.Duration;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * The private, locked, atomically replaced saved-connection file: created
 * {@code 0700}/{@code 0600} from the start, refused rather than repaired when
 * anything about it is not private, and replaced only whole.
 */
public class ConnectionStoreTest
{
	static final String REFRESH_A = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
	static final String REFRESH_B = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBA";
	static final String REQUEST = "QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQA";
	private static final Duration WAIT = Duration.ofSeconds(5);

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private Path dir;
	private ServerOrigin origin;

	@Before
	public void setUp()
	{
		dir = temp.getRoot().toPath().resolve("flipcopilot").resolve("connections");
		origin = ServerOrigin.parse("https://flip.example.com");
	}

	private SavedConnection connection(String refresh, long revision, String pending)
	{
		return new SavedConnection(origin.toString(), SessionHarness.DEVICE_A, refresh, revision, pending);
	}

	private void write(ConnectionStore store, SavedConnection next) throws Exception
	{
		store.locked(origin, WAIT, file -> {
			file.write(next);
			return null;
		});
	}

	private SavedConnection read(ConnectionStore store) throws Exception
	{
		return store.locked(origin, WAIT, ConnectionStore.Locked::read);
	}

	private Path savedFile()
	{
		return dir.resolve(ConnectionStore.key(origin) + ".json");
	}

	private Path lockFile()
	{
		return dir.resolve(ConnectionStore.key(origin) + ".lock");
	}

	private static String mode(Path path) throws IOException
	{
		return PosixFilePermissions.toString(Files.getPosixFilePermissions(path, LinkOption.NOFOLLOW_LINKS));
	}

	private void expect(ConnectionStore.Failure failure, ConnectionStore.Work<?> work) throws Exception
	{
		try
		{
			SessionHarness.store(dir).locked(origin, Duration.ofMillis(200), work);
			fail("expected " + failure);
		}
		catch (ConnectionStore.StoreException e)
		{
			assertEquals(failure, e.failure());
			assertFalse("a failure names no path", e.getMessage().contains(temp.getRoot().toString()));
		}
	}

	@Test
	public void writesAreRoundTrippedAndPrivateFromCreation() throws Exception
	{
		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		ConnectionStore store = SessionHarness.store(dir);
		assertNull(read(store));
		assertFalse(store.exists(origin));

		write(store, connection(REFRESH_A, 1, null));
		assertTrue(store.exists(origin));
		SavedConnection saved = read(store);
		assertEquals(REFRESH_A, saved.refreshToken());
		assertEquals(SessionHarness.DEVICE_A, saved.deviceId());
		assertEquals(1, saved.revision());
		assertNull(saved.pendingRequestId());

		assertEquals("rwx------", mode(dir));
		assertEquals("rw-------", mode(savedFile()));
		assertEquals("rw-------", mode(lockFile()));
		write(store, saved.pending(REQUEST));
		assertEquals(REQUEST, read(store).pendingRequestId());
		assertEquals(2, read(store).revision());
		assertEquals("no temporary file is left behind", List.of(savedFile().getFileName().toString(),
			lockFile().getFileName().toString()), names());
	}

	@Test
	public void eachOriginHasItsOwnFile() throws Exception
	{
		ConnectionStore store = SessionHarness.store(dir);
		write(store, connection(REFRESH_A, 1, null));
		ServerOrigin other = ServerOrigin.parse("http://127.0.0.1:8443");
		assertFalse(store.exists(other));
		assertNull(store.locked(other, WAIT, ConnectionStore.Locked::read));
		assertEquals(REFRESH_A, read(store).refreshToken());
	}

	@Test
	public void deleteRemovesTheFileButNeverTheLock() throws Exception
	{
		ConnectionStore store = SessionHarness.store(dir);
		write(store, connection(REFRESH_A, 1, null));
		store.locked(origin, WAIT, file -> {
			file.delete();
			return null;
		});
		assertFalse(Files.exists(savedFile()));
		assertTrue(Files.exists(lockFile()));
	}

	@Test
	public void aFailedWriteLeavesThePreviousStateWhole() throws Exception
	{
		write(SessionHarness.store(dir), connection(REFRESH_A, 1, null));
		for (String stage : List.of("temp", "move"))
		{
			ConnectionStore failing = new ConnectionStore(SessionHarness.pluginPath(dir), null, at -> {
				if (at.equals(stage))
				{
					throw new IOException("disk full at " + stage);
				}
			});
			try
			{
				write(failing, connection(REFRESH_B, 2, null));
				fail("the injected failure at " + stage + " was swallowed");
			}
			catch (ConnectionStore.StoreException e)
			{
				assertEquals(ConnectionStore.Failure.IO, e.failure());
			}
			assertEquals(REFRESH_A, read(SessionHarness.store(dir)).refreshToken());
			assertEquals("the temporary file is discarded", 2, names().size());
		}
	}

	@Test
	public void aWiderDirectoryOrFileIsRefusedNotRepaired() throws Exception
	{
		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		write(SessionHarness.store(dir), connection(REFRESH_A, 1, null));

		Files.setPosixFilePermissions(dir, PosixFilePermissions.fromString("rwxr-xr-x"));
		expect(ConnectionStore.Failure.INSECURE, ConnectionStore.Locked::read);
		assertEquals("rwxr-xr-x", mode(dir));
		Files.setPosixFilePermissions(dir, PosixFilePermissions.fromString("rwx------"));

		Files.setPosixFilePermissions(savedFile(), PosixFilePermissions.fromString("rw-r--r--"));
		expect(ConnectionStore.Failure.INSECURE, ConnectionStore.Locked::read);
		Files.setPosixFilePermissions(savedFile(), PosixFilePermissions.fromString("rw-------"));

		Files.setPosixFilePermissions(lockFile(), PosixFilePermissions.fromString("rw-rw-rw-"));
		expect(ConnectionStore.Failure.INSECURE, ConnectionStore.Locked::read);
	}

	@Test
	public void aLinkedPluginRootCannotExposeAnOldInstallation() throws Exception
	{
		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		Path legacy = temp.newFolder("legacy").toPath();
		ConnectionStore old = SessionHarness.store(legacy.resolve("connections"));
		write(old, connection(REFRESH_A, 1, null));
		Files.createSymbolicLink(dir.getParent(), legacy);

		assertFalse(SessionHarness.store(dir).exists(origin));
		expect(ConnectionStore.Failure.INSECURE, file -> {
			file.delete();
			return null;
		});
		assertEquals(REFRESH_A, read(old).refreshToken());
	}

	@Test
	public void symbolicLinksAreRefused() throws Exception
	{
		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		Path elsewhere = temp.newFolder("elsewhere").toPath();
		Files.setPosixFilePermissions(elsewhere, PosixFilePermissions.fromString("rwx------"));
		write(SessionHarness.store(elsewhere), connection(REFRESH_A, 1, null));

		// The saved file itself is a link to a private file elsewhere.
		write(SessionHarness.store(dir), connection(REFRESH_B, 1, null));
		Files.delete(savedFile());
		Files.createSymbolicLink(savedFile(), elsewhere.resolve(ConnectionStore.key(origin) + ".json"));
		expect(ConnectionStore.Failure.INSECURE, ConnectionStore.Locked::read);

		// The whole directory is a link.
		Path linked = temp.getRoot().toPath().resolve("linked");
		Files.createSymbolicLink(linked, elsewhere);
		try
		{
			SessionHarness.store(linked).locked(origin, WAIT, ConnectionStore.Locked::read);
			fail("a linked directory was used");
		}
		catch (ConnectionStore.StoreException e)
		{
			assertEquals(ConnectionStore.Failure.INSECURE, e.failure());
		}
	}

	@Test
	public void anotherOwnerIsRefused() throws Exception
	{
		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		UserPrincipal someoneElse = temp.getRoot().toPath().getFileSystem().getUserPrincipalLookupService()
			.lookupPrincipalByName("root");
		assumeTrue(!someoneElse.getName().equals(System.getProperty("user.name")));
		PrivateStorage.Posix policy = new PrivateStorage.Posix(someoneElse);
		write(SessionHarness.store(dir), connection(REFRESH_A, 1, null));
		try
		{
			new ConnectionStore(SessionHarness.pluginPath(dir), policy, ConnectionStore.Faults.NONE).locked(origin, WAIT, ConnectionStore.Locked::read);
			fail("a directory owned by someone else was used");
		}
		catch (ConnectionStore.StoreException e)
		{
			assertEquals(ConnectionStore.Failure.INSECURE, e.failure());
		}
	}

	@Test
	public void anUnreadableFileIsCorruptAndForeignOriginsDoNotParse() throws Exception
	{
		write(SessionHarness.store(dir), connection(REFRESH_A, 1, null));
		String json = new String(Files.readAllBytes(savedFile()), StandardCharsets.UTF_8);
		for (String broken : List.of("not json", json.replace(origin.toString(), "https://other.example.com"),
			json.replace(REFRESH_A, "short"), json.replace("\"revision\":1", "\"revision\":-1"), "{}"))
		{
			Files.write(savedFile(), broken.getBytes(StandardCharsets.UTF_8));
			expect(ConnectionStore.Failure.CORRUPT, ConnectionStore.Locked::read);
		}
	}

	@Test
	public void theLockExcludesAnotherHolderInThisProcess() throws Exception
	{
		ConnectionStore store = SessionHarness.store(dir);
		CountDownLatch held = new CountDownLatch(1);
		CountDownLatch release = new CountDownLatch(1);
		AtomicReference<Throwable> problem = new AtomicReference<>();
		Thread holder = new Thread(() -> {
			try
			{
				store.locked(origin, WAIT, file -> {
					held.countDown();
					try
					{
						release.await(10, TimeUnit.SECONDS);
					}
					catch (InterruptedException e)
					{
						Thread.currentThread().interrupt();
					}
					return null;
				});
			}
			catch (Throwable t)
			{
				problem.set(t);
			}
		});
		holder.start();
		assertTrue(held.await(5, TimeUnit.SECONDS));
		expect(ConnectionStore.Failure.BUSY, ConnectionStore.Locked::read);
		release.countDown();
		holder.join();
		assertNull(problem.get());
		assertNull("free again once released", read(store));
	}

	@Test
	public void theLockExcludesAnotherProcess() throws Exception
	{
		SessionHarness.store(dir).locked(origin, WAIT, ConnectionStore.Locked::read);
		Path java = Paths.get(System.getProperty("java.home"), "bin", "java");
		Process other = new ProcessBuilder(java.toString(), "-cp", System.getProperty("java.class.path"),
			ConnectionLockHolder.class.getName(), dir.toString(), origin.toString())
			.redirectErrorStream(true).start();
		try
		{
			BufferedReader output = new BufferedReader(new InputStreamReader(other.getInputStream(), StandardCharsets.UTF_8));
			String line;
			while ((line = output.readLine()) != null && !line.equals("LOCKED"))
			{
				// skip anything the JVM printed first
			}
			assertEquals("LOCKED", line);
			expect(ConnectionStore.Failure.BUSY, ConnectionStore.Locked::read);
			other.getOutputStream().close();
			assertTrue(other.waitFor(10, TimeUnit.SECONDS));
			assertNull("free once the other process released it", read(SessionHarness.store(dir)));
		}
		finally
		{
			other.destroyForcibly();
		}
	}

	@Test
	public void secretsNeverReachToStringOrFailures() throws Exception
	{
		SavedConnection saved = connection(REFRESH_A, 3, REQUEST);
		assertFalse(saved.toString().contains(REFRESH_A));
		assertFalse(saved.toString().contains(REQUEST));
		for (ConnectionStore.Failure failure : ConnectionStore.Failure.values())
		{
			String message = new ConnectionStore.StoreException(failure).getMessage();
			assertFalse(message.contains(REFRESH_A));
			assertEquals(failure.message(), message);
		}
	}

	private List<String> names() throws IOException
	{
		try (Stream<Path> files = Files.list(dir))
		{
			return files.map(p -> p.getFileName().toString()).sorted().collect(Collectors.toList());
		}
	}

	// -- logout tombstone ----------------------------------------------------

	private Path tombstoneFile()
	{
		return dir.resolve(ConnectionStore.key(origin) + ".logout.json");
	}

	@Test
	public void theLogoutTombstoneIsPrivateOutlivesTheCredentialAndHoldsNoSecret() throws Exception
	{
		ConnectionStore store = SessionHarness.store(dir);
		write(store, connection(REFRESH_A, 7, REQUEST));
		assertNull(store.peekLogout(origin));
		store.locked(origin, WAIT, file -> {
			assertNull(file.logoutRevision());
			file.writeLogout(8);
			file.delete();
			return null;
		});

		assertNull(read(store));
		assertEquals(Long.valueOf(8), store.locked(origin, WAIT, ConnectionStore.Locked::logoutRevision));
		assertEquals("read without the lock as well", Long.valueOf(8), store.peekLogout(origin));
		assertEquals("a fresh reader agrees", Long.valueOf(8), SessionHarness.store(dir).peekLogout(origin));
		String text = new String(Files.readAllBytes(tombstoneFile()), StandardCharsets.UTF_8);
		assertFalse(text.contains(REFRESH_A));
		assertFalse(text.contains(REQUEST));
		if (PrivateStorage.isPosix(temp.getRoot().toPath()))
		{
			assertEquals("rw-------", mode(tombstoneFile()));
		}
		assertNull("another origin has its own", store.peekLogout(ServerOrigin.parse("http://127.0.0.1:8443")));

		store.locked(origin, WAIT, file -> {
			file.writeLogout(12);
			return null;
		});
		assertEquals("a replaced tombstone is read again", Long.valueOf(12), store.peekLogout(origin));
		assertTrue(Files.exists(lockFile()));
	}

	@Test
	public void anUnreadableTombstoneFailsClosedAndAWiderOneIsRefused() throws Exception
	{
		ConnectionStore store = SessionHarness.store(dir);
		store.locked(origin, WAIT, file -> {
			file.writeLogout(3);
			return null;
		});
		Files.write(tombstoneFile(), "{\"format\":1,\"origin\":\"https://other.example\",\"logout_revision\":3}"
			.getBytes(StandardCharsets.UTF_8));
		expect(ConnectionStore.Failure.CORRUPT, ConnectionStore.Locked::logoutRevision);
		try
		{
			store.peekLogout(origin);
			fail("expected corrupt tombstone");
		}
		catch (ConnectionStore.StoreException e)
		{
			assertEquals(ConnectionStore.Failure.CORRUPT, e.failure());
		}
		Files.write(tombstoneFile(), "not json".getBytes(StandardCharsets.UTF_8));
		expect(ConnectionStore.Failure.CORRUPT, ConnectionStore.Locked::logoutRevision);

		assumeTrue(PrivateStorage.isPosix(temp.getRoot().toPath()));
		Files.setPosixFilePermissions(tombstoneFile(), PosixFilePermissions.fromString("rw-r--r--"));
		expect(ConnectionStore.Failure.INSECURE, ConnectionStore.Locked::logoutRevision);
	}
}
