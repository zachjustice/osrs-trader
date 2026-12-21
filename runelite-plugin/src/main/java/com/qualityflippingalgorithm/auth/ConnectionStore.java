package com.qualityflippingalgorithm.auth;

import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.channels.FileChannel;
import java.nio.channels.FileLock;
import java.nio.channels.OverlappingFileLockException;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.FileAlreadyExistsException;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.NoSuchFileException;
import java.nio.file.OpenOption;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.nio.file.attribute.BasicFileAttributes;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.security.SecureRandom;
import java.time.Duration;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.Semaphore;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.locks.LockSupport;
import java.util.function.BooleanSupplier;
import net.runelite.client.util.Filepath;

/**
 * One private file per canonical server origin holding its
 * {@link SavedConnection}, beside a stable lock file that is never replaced
 * or removed. Every read, write and delete happens inside
 * {@link #locked}, which holds an exclusive lock on that sibling for the
 * whole operation: in this process through a semaphore per lock file (a JVM
 * cannot hold two {@link FileLock}s on one file), and across processes
 * through the operating system's file lock.
 *
 * The directory, the lock, every temporary file and the saved file are
 * created private ({@link PrivateStorage}) and checked again before use; a
 * symbolic link, another owner or wider permissions is refused, never
 * repaired. A write goes to a new temporary file that is flushed and then
 * atomically moved over the saved file, after which the directory itself is
 * flushed where the platform allows it. A crash therefore leaves either the
 * previous state or the next, never a mixture. A platform without atomic
 * replacement is unsupported rather than written to unsafely.
 *
 * Beside them is the origin's logout tombstone: a non-secret
 * file holding the revision Log out recorded. It outlives the removed
 * credential, so another process can tell a logout from a missing file, and
 * every later revision is numbered above it. It is written the same private,
 * atomic way, and is the one file {@link #peekLogout} reads without the lock.
 *
 * Failures carry a {@link Failure} and a fixed message: no path, file content
 * or secret ever reaches an exception, a log or a status.
 */
final class ConnectionStore
{
	private static final LinkOption[] NO_FOLLOW = {LinkOption.NOFOLLOW_LINKS};
	private static final int MAX_FILE_BYTES = 16 * 1024;
	private static final long LOCK_POLL_NANOS = TimeUnit.MILLISECONDS.toNanos(20);
	private static final Map<Filepath, Semaphore> IN_PROCESS = new ConcurrentHashMap<>();

	/** Why the store could not do what was asked. */
	enum Failure
	{
		/** Another holder kept the lock past the wait: try later, never unlocked. */
		BUSY("Another RuneLite is using the saved connection. Try again."),
		/** This file system offers no private-permission model or no atomic replacement. */
		UNSUPPORTED("This computer cannot keep the connection private."),
		/** A link, another owner or wider permissions where a private file should be. */
		INSECURE("The connections folder is not private to you. Delete it, then reconnect."),
		/** The saved file is not a connection for this origin. */
		CORRUPT("The saved connection is unreadable. Reconnect to replace it."),
		/** Reading or writing failed. */
		IO("The saved connection could not be read or written.");

		private final String message;

		Failure(String message)
		{
			this.message = message;
		}

		/** Fixed, operator-facing text; never a path or file content. */
		String message()
		{
			return message;
		}
	}

	static final class StoreException extends Exception
	{
		private final Failure failure;

		StoreException(Failure failure)
		{
			super(failure.message, null, false, false);
			this.failure = failure;
		}

		Failure failure()
		{
			return failure;
		}
	}

	/** The operation run under the lock. */
	interface Work<T>
	{
		T run(Locked file) throws StoreException;
	}

	/**
	 * Test seam: throws (or halts the process) at a named stage to simulate a
	 * crash, a full disk or a failed lock: {@code lock} once the lock file is
	 * open and before the operating-system lock is taken, {@code temp} and
	 * {@code move} inside a write, {@code replaced} once a write is durable and
	 * the lock is still held, and {@code delete}. A logout tombstone's write
	 * has the same stages prefixed {@code logout-}.
	 */
	interface Faults
	{
		Faults NONE = stage -> {
		};

		void at(String stage) throws IOException;
	}

	private final Filepath directory;
	private final Faults faults;
	private final SecureRandom random = new SecureRandom();
	private final Map<Filepath, Peeked> peeked = new ConcurrentHashMap<>();
	private PrivateStorage storage;

	ConnectionStore(Filepath directory)
	{
		this(directory, null, Faults.NONE);
	}

	ConnectionStore(Filepath directory, PrivateStorage storage, Faults faults)
	{
		this.directory = directory;
		this.storage = storage;
		this.faults = faults;
	}

	/**
	 * The logout revision recorded for {@code origin}, read without the lock:
	 * the tombstone is replaced atomically and holds no secret, so this sees one
	 * whole version or none. A personal request asks it before starting, from
	 * any thread, so it checks metadata and rereads the file only when
	 * that changed. Null only when there is no tombstone. A present but
	 * unreadable tombstone is a storage failure, never permission for personal work.
	 */
	Long peekLogout(ServerOrigin origin) throws StoreException
	{
		checkDirectories();
		Filepath file = directory.joinSegment(key(origin) + LOGOUT_SUFFIX);
		try
		{
			BasicFileAttributes attributes = Files.readAttributes(path(file), BasicFileAttributes.class, NO_FOLLOW);
			if (!attributes.isRegularFile() || attributes.size() > MAX_FILE_BYTES)
			{
				throw new StoreException(Failure.CORRUPT);
			}
			List<Object> version = Arrays.asList(attributes.fileKey(), attributes.lastModifiedTime(),
				attributes.size(), origin);
			Peeked last = peeked.get(file);
			if (last != null && last.version.equals(version))
			{
				return last.revision;
			}
			Long revision = parseLogout(readText(file), origin.toString());
			if (revision == null)
			{
				throw new StoreException(Failure.CORRUPT);
			}
			peeked.put(file, new Peeked(version, revision));
			return revision;
		}
		catch (NoSuchFileException e)
		{
			return null;
		}
		catch (IOException | RuntimeException e)
		{
			throw new StoreException(Failure.IO);
		}
	}

	/** One tombstone version {@link #peekLogout} has read, by its file attributes. */
	private static final class Peeked
	{
		final List<Object> version;
		final Long revision;

		Peeked(List<Object> version, Long revision)
		{
			this.version = version;
			this.revision = revision;
		}
	}

	/** True when a saved file exists for {@code origin}; reads nothing and takes no lock. */
	boolean exists(ServerOrigin origin)
	{
		return !linkedDirectory() && Files.exists(path(directory.joinSegment(key(origin) + ".json")), NO_FOLLOW);
	}

	// Hub manual review: Filepath lacks creation attributes, owner/ACL and NOFOLLOW metadata.
	private static Path path(Filepath file)
	{
		return Filepath.Unchecked.getPath(file);
	}

	private boolean linkedDirectory()
	{
		return Files.isSymbolicLink(path(directory.getParent())) || Files.isSymbolicLink(path(directory));
	}

	private void checkDirectories() throws StoreException
	{
		if (linkedDirectory())
		{
			throw new StoreException(Failure.INSECURE);
		}
	}

	/**
	 * Runs {@code work} holding {@code origin}'s exclusive lock, waiting at most
	 * {@code wait} for it.
	 *
	 * @throws StoreException {@link Failure#BUSY} when the lock was not free in
	 *                        time; anything {@code work} or the checks threw
	 */
	<T> T locked(ServerOrigin origin, Duration wait, Work<T> work) throws StoreException
	{
		return locked(origin, wait, () -> true, work);
	}

	/** A superseded operation stops waiting at either lock. Once work starts, finish the durable operation. */
	<T> T locked(ServerOrigin origin, Duration wait, BooleanSupplier current, Work<T> work) throws StoreException
	{
		long deadline = System.nanoTime() + wait.toNanos();
		checkCurrent(current);
		PrivateStorage policy = ensureDirectory();
		String key = key(origin);
		Filepath lockPath = directory.joinSegment(key + ".lock");
		Semaphore local = IN_PROCESS.computeIfAbsent(lockPath, p -> new Semaphore(1));
		while (!local.tryAcquire())
		{
			awaitRetry(deadline, current);
		}
		try (FileChannel channel = openLock(policy, lockPath))
		{
			// A lock the file system cannot take is a failure, never permission to go on unlocked.
			faults.at("lock");
			FileLock lock = acquire(channel, deadline, current);
			try
			{
				checkCurrent(current);
				return work.run(new Locked(policy, origin, directory.joinSegment(key + ".json"), key));
			}
			finally
			{
				release(lock);
			}
		}
		catch (IOException e)
		{
			throw new StoreException(Failure.IO);
		}
		finally
		{
			local.release();
		}
	}

	private synchronized PrivateStorage ensureDirectory() throws StoreException
	{
		try
		{
			checkDirectories();
			if (storage == null)
			{
				Filepath parent = directory.getParent();
				parent.createDirectories();
				storage = PrivateStorage.forFileSystem(path(parent).getFileSystem());
			}
			if (!Files.exists(path(directory), NO_FOLLOW))
			{
				try
				{
					Files.createDirectory(path(directory), storage.directoryAttribute());
				}
				catch (FileAlreadyExistsException raced)
				{
					// Another process made it first; it is checked like any other.
				}
			}
			storage.checkDirectory(path(directory));
			return storage;
		}
		catch (UnsupportedOperationException e)
		{
			throw new StoreException(Failure.UNSUPPORTED);
		}
		catch (IOException e)
		{
			throw new StoreException(Failure.IO);
		}
	}

	private static FileChannel openLock(PrivateStorage policy, Filepath lockPath) throws IOException, StoreException
	{
		FileChannel channel = FileChannel.open(path(lockPath), options(StandardOpenOption.CREATE, StandardOpenOption.READ,
			StandardOpenOption.WRITE), policy.fileAttribute());
		try
		{
			policy.checkFile(path(lockPath));
			return channel;
		}
		catch (IOException | StoreException | RuntimeException e)
		{
			channel.close();
			throw e;
		}
	}

	/** {@code standard} plus never following a symbolic link at the final path element. */
	private static Set<OpenOption> options(StandardOpenOption... standard)
	{
		Set<OpenOption> options = new HashSet<>(Arrays.asList(standard));
		options.add(LinkOption.NOFOLLOW_LINKS);
		return options;
	}

	private static FileLock acquire(FileChannel channel, long deadline, BooleanSupplier current)
		throws IOException, StoreException
	{
		while (true)
		{
			FileLock lock;
			try
			{
				lock = channel.tryLock();
			}
			catch (OverlappingFileLockException e)
			{
				lock = null;
			}
			if (lock != null)
			{
				return lock;
			}
			awaitRetry(deadline, current);
		}
	}

	private static void checkCurrent(BooleanSupplier current) throws StoreException
	{
		if (Thread.currentThread().isInterrupted() || !current.getAsBoolean())
		{
			throw new StoreException(Failure.BUSY);
		}
	}

	private static void awaitRetry(long deadline, BooleanSupplier current) throws StoreException
	{
		checkCurrent(current);
		long remaining = deadline - System.nanoTime();
		if (remaining <= 0)
		{
			throw new StoreException(Failure.BUSY);
		}
		LockSupport.parkNanos(Math.min(remaining, LOCK_POLL_NANOS));
		checkCurrent(current);
		if (deadline - System.nanoTime() <= 0)
		{
			throw new StoreException(Failure.BUSY);
		}
	}

	private static void release(FileLock lock)
	{
		try
		{
			lock.release();
		}
		catch (IOException e)
		{
			// Closing the channel releases it anyway.
		}
	}

	private static final String LOGOUT_SUFFIX = ".logout.json";

	static String logoutJson(String origin, long revision)
	{
		JsonObject object = new JsonObject();
		object.addProperty("format", SavedConnection.FORMAT);
		object.addProperty("origin", origin);
		object.addProperty("logout_revision", revision);
		return object.toString();
	}

	/** The tombstone's revision, or null when {@code json} is not exactly a tombstone for {@code expectedOrigin}. */
	static Long parseLogout(String json, String expectedOrigin)
	{
		try
		{
			JsonObject object = new JsonParser().parse(json).getAsJsonObject();
			JsonElement format = object.get("format");
			JsonElement origin = object.get("origin");
			JsonElement revision = object.get("logout_revision");
			if (format == null || !format.isJsonPrimitive() || format.getAsInt() != SavedConnection.FORMAT
				|| origin == null || !origin.isJsonPrimitive() || !expectedOrigin.equals(origin.getAsString())
				|| revision == null || !revision.isJsonPrimitive() || !revision.getAsJsonPrimitive().isNumber())
			{
				return null;
			}
			long value = revision.getAsLong();
			return value < 0 || value != revision.getAsDouble() ? null : value;
		}
		catch (RuntimeException e)
		{
			return null;
		}
	}

	/** A filename-safe key per origin: the origin itself may hold characters a filename cannot. */
	static String key(ServerOrigin origin)
	{
		try
		{
			byte[] digest = MessageDigest.getInstance("SHA-256")
				.digest(origin.toString().getBytes(StandardCharsets.UTF_8));
			StringBuilder hex = new StringBuilder("connection-");
			for (int i = 0; i < 16; i++)
			{
				hex.append(String.format("%02x", digest[i]));
			}
			return hex.toString();
		}
		catch (NoSuchAlgorithmException e)
		{
			throw new IllegalStateException(e);
		}
	}

	private static String readText(Filepath file) throws IOException, StoreException
	{
		ByteBuffer buffer = ByteBuffer.allocate(MAX_FILE_BYTES + 1);
		try (FileChannel channel = file.openFileChannel(StandardOpenOption.READ, LinkOption.NOFOLLOW_LINKS))
		{
			while (buffer.hasRemaining() && channel.read(buffer) >= 0)
			{
				// keep reading
			}
		}
		if (!buffer.hasRemaining())
		{
			throw new StoreException(Failure.CORRUPT);
		}
		buffer.flip();
		return StandardCharsets.UTF_8.decode(buffer).toString();
	}

	/** The saved file, available only inside {@link #locked}. */
	final class Locked
	{
		private final PrivateStorage policy;
		private final ServerOrigin origin;
		private final Filepath file;
		private final String key;

		private Locked(PrivateStorage policy, ServerOrigin origin, Filepath file, String key)
		{
			this.policy = policy;
			this.origin = origin;
			this.file = file;
			this.key = key;
		}

		/** The saved state, or null when there is none. */
		SavedConnection read() throws StoreException
		{
			try
			{
				if (!Files.exists(path(file), NO_FOLLOW))
				{
					return null;
				}
				policy.checkFile(path(file));
				SavedConnection saved = SavedConnection.parse(readText(file), origin.toString());
				if (saved == null)
				{
					throw new StoreException(Failure.CORRUPT);
				}
				return saved;
			}
			catch (IOException e)
			{
				throw new StoreException(Failure.IO);
			}
		}

		/**
		 * The revision Log out recorded, or null when there is none. A present
		 * malformed tombstone fails closed. A link or wider permissions is refused.
		 */
		Long logoutRevision() throws StoreException
		{
			Filepath tombstone = directory.joinSegment(key + LOGOUT_SUFFIX);
			try
			{
				try
				{
					Files.readAttributes(path(tombstone), BasicFileAttributes.class, NO_FOLLOW);
				}
				catch (NoSuchFileException e)
				{
					return null;
				}
				policy.checkFile(path(tombstone));
				Long revision = parseLogout(readText(tombstone), origin.toString());
				if (revision == null)
				{
					throw new StoreException(Failure.CORRUPT);
				}
				return revision;
			}
			catch (IOException e)
			{
				throw new StoreException(Failure.IO);
			}
		}

		/** Durably records {@code revision} as the logout tombstone; the saved state is untouched. */
		void writeLogout(long revision) throws StoreException
		{
			replace(directory.joinSegment(key + LOGOUT_SUFFIX),
				logoutJson(origin.toString(), revision).getBytes(StandardCharsets.UTF_8), "logout-");
		}

		/** Durably replaces the saved state with {@code next}. */
		void write(SavedConnection next) throws StoreException
		{
			replace(file, next.toJson().getBytes(StandardCharsets.UTF_8), "");
		}

		private void replace(Filepath target, byte[] bytes, String stages) throws StoreException
		{
			Filepath temp = directory.joinSegment(key + "." + Long.toHexString(random.nextLong()) + ".tmp");
			try
			{
				try (FileChannel channel = FileChannel.open(path(temp), options(StandardOpenOption.CREATE_NEW,
					StandardOpenOption.WRITE), policy.fileAttribute()))
				{
					ByteBuffer buffer = ByteBuffer.wrap(bytes);
					while (buffer.hasRemaining())
					{
						channel.write(buffer);
					}
					faults.at(stages + "temp");
					channel.force(true);
				}
				policy.checkFile(path(temp));
				faults.at(stages + "move");
				temp.moveTo(target, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
				syncDirectory();
				faults.at(stages + "replaced");
			}
			catch (AtomicMoveNotSupportedException e)
			{
				discard(temp);
				throw new StoreException(Failure.UNSUPPORTED);
			}
			catch (IOException e)
			{
				discard(temp);
				throw new StoreException(Failure.IO);
			}
			catch (StoreException e)
			{
				discard(temp);
				throw e;
			}
		}

		/** Removes the saved state; the lock file stays. */
		void delete() throws StoreException
		{
			try
			{
				faults.at("delete");
				file.deleteIfExists();
				syncDirectory();
			}
			catch (IOException e)
			{
				throw new StoreException(Failure.IO);
			}
		}

		private void discard(Filepath temp)
		{
			try
			{
				temp.deleteIfExists();
			}
			catch (IOException e)
			{
				// A leftover temporary file is private and is never read.
			}
		}

		/** Flushes the directory entry where the platform allows opening a directory. */
		private void syncDirectory()
		{
			try (FileChannel channel = directory.openFileChannel(StandardOpenOption.READ))
			{
				channel.force(true);
			}
			catch (IOException | UnsupportedOperationException e)
			{
				// Windows cannot open a directory; the replacement itself is still atomic.
			}
		}
	}

	@Override
	public String toString()
	{
		return "ConnectionStore";
	}
}
