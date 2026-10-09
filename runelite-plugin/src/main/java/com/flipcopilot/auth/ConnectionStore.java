package com.flipcopilot.auth;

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
import java.nio.file.OpenOption;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.security.SecureRandom;
import java.time.Duration;
import java.util.Arrays;
import java.util.HashSet;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.Semaphore;
import java.util.concurrent.TimeUnit;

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
 * Failures carry a {@link Failure} and a fixed message: no path, file content
 * or secret ever reaches an exception, a log or a status.
 */
final class ConnectionStore
{
	private static final LinkOption[] NO_FOLLOW = {LinkOption.NOFOLLOW_LINKS};
	private static final int MAX_FILE_BYTES = 16 * 1024;
	private static final long LOCK_POLL_MS = 20;
	private static final Map<Path, Semaphore> IN_PROCESS = new ConcurrentHashMap<>();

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
	 * the lock is still held, and {@code delete}.
	 */
	interface Faults
	{
		Faults NONE = stage -> {
		};

		void at(String stage) throws IOException;
	}

	private final Path directory;
	private final Faults faults;
	private final SecureRandom random = new SecureRandom();
	private PrivateStorage storage;

	ConnectionStore(Path directory)
	{
		this(directory, null, Faults.NONE);
	}

	ConnectionStore(Path directory, PrivateStorage storage, Faults faults)
	{
		this.directory = directory;
		this.storage = storage;
		this.faults = faults;
	}

	/** True when a saved file exists for {@code origin}; reads nothing and takes no lock. */
	boolean exists(ServerOrigin origin)
	{
		return Files.exists(directory.resolve(key(origin) + ".json"), NO_FOLLOW);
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
		long deadline = System.nanoTime() + wait.toNanos();
		PrivateStorage policy = ensureDirectory();
		String key = key(origin);
		Path lockPath = directory.resolve(key + ".lock");
		Semaphore local = IN_PROCESS.computeIfAbsent(lockPath.toAbsolutePath().normalize(), p -> new Semaphore(1));
		try
		{
			if (!local.tryAcquire(Math.max(0, deadline - System.nanoTime()), TimeUnit.NANOSECONDS))
			{
				throw new StoreException(Failure.BUSY);
			}
		}
		catch (InterruptedException e)
		{
			Thread.currentThread().interrupt();
			throw new StoreException(Failure.BUSY);
		}
		try (FileChannel channel = openLock(policy, lockPath))
		{
			// A lock the file system cannot take is a failure, never permission to go on unlocked.
			faults.at("lock");
			FileLock lock = acquire(channel, deadline);
			try
			{
				return work.run(new Locked(policy, origin, directory.resolve(key + ".json"), key));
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
			if (storage == null)
			{
				Path parent = directory.toAbsolutePath().getParent();
				Files.createDirectories(parent);
				storage = PrivateStorage.forFileSystem(parent.getFileSystem());
			}
			if (!Files.exists(directory, NO_FOLLOW))
			{
				try
				{
					Files.createDirectory(directory, storage.directoryAttribute());
				}
				catch (FileAlreadyExistsException raced)
				{
					// Another process made it first; it is checked like any other.
				}
			}
			storage.checkDirectory(directory);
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

	private static FileChannel openLock(PrivateStorage policy, Path lockPath) throws IOException, StoreException
	{
		FileChannel channel = FileChannel.open(lockPath, options(StandardOpenOption.CREATE, StandardOpenOption.READ,
			StandardOpenOption.WRITE), policy.fileAttribute());
		try
		{
			policy.checkFile(lockPath);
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

	private static FileLock acquire(FileChannel channel, long deadline) throws IOException, StoreException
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
			if (System.nanoTime() >= deadline)
			{
				throw new StoreException(Failure.BUSY);
			}
			try
			{
				Thread.sleep(LOCK_POLL_MS);
			}
			catch (InterruptedException e)
			{
				Thread.currentThread().interrupt();
				throw new StoreException(Failure.BUSY);
			}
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

	/** The saved file, available only inside {@link #locked}. */
	final class Locked
	{
		private final PrivateStorage policy;
		private final ServerOrigin origin;
		private final Path file;
		private final String key;

		private Locked(PrivateStorage policy, ServerOrigin origin, Path file, String key)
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
				if (!Files.exists(file, NO_FOLLOW))
				{
					return null;
				}
				policy.checkFile(file);
				ByteBuffer buffer = ByteBuffer.allocate(MAX_FILE_BYTES + 1);
				try (FileChannel channel = FileChannel.open(file, StandardOpenOption.READ, LinkOption.NOFOLLOW_LINKS))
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
				SavedConnection saved = SavedConnection.parse(StandardCharsets.UTF_8.decode(buffer).toString(),
					origin.toString());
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

		/** Durably replaces the saved state with {@code next}. */
		void write(SavedConnection next) throws StoreException
		{
			byte[] bytes = next.toJson().getBytes(StandardCharsets.UTF_8);
			Path temp = directory.resolve(key + "." + Long.toHexString(random.nextLong()) + ".tmp");
			try
			{
				try (FileChannel channel = FileChannel.open(temp, options(StandardOpenOption.CREATE_NEW,
					StandardOpenOption.WRITE), policy.fileAttribute()))
				{
					ByteBuffer buffer = ByteBuffer.wrap(bytes);
					while (buffer.hasRemaining())
					{
						channel.write(buffer);
					}
					faults.at("temp");
					channel.force(true);
				}
				policy.checkFile(temp);
				faults.at("move");
				Files.move(temp, file, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
				syncDirectory();
				faults.at("replaced");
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
				Files.deleteIfExists(file);
				syncDirectory();
			}
			catch (IOException e)
			{
				throw new StoreException(Failure.IO);
			}
		}

		private void discard(Path temp)
		{
			try
			{
				Files.deleteIfExists(temp);
			}
			catch (IOException e)
			{
				// A leftover temporary file is private and is never read.
			}
		}

		/** Flushes the directory entry where the platform allows opening a directory. */
		private void syncDirectory()
		{
			try (FileChannel channel = FileChannel.open(directory, StandardOpenOption.READ))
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
