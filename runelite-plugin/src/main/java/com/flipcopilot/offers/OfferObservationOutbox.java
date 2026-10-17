package com.flipcopilot.offers;

import com.google.gson.Gson;
import com.google.gson.JsonSyntaxException;
import com.google.gson.annotations.SerializedName;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.channels.FileChannel;
import java.nio.channels.FileLock;
import java.nio.channels.OverlappingFileLockException;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.locks.ReentrantLock;

/**
 * Durable local queue for irreplaceable offer observations, one file per
 * partition (see {@link PartitionedOfferEvidence}). Every line contains the
 * event and the parent offer needed to commit it in one server transaction.
 *
 * <p>Several RuneLite processes can share one partition directory, so queue
 * appends, reads and rewrites, and the sequence checkpoint and snapshot beside
 * them, hold the partition's file lock ({@link #lock}). The lock lives in its
 * own file that is never replaced or removed: the data files are replaced by
 * atomic renames, and a lock on a replaced file would no longer exclude
 * anything. A recorder holds it across an append and its sequence checkpoint,
 * and a deliverer across reading a batch and across removing acknowledged
 * IDs, so an append from any process lands either before the read or after
 * the removal, never inside a rewrite.
 *
 * <p>The unresolved and dead-letter files are written only by the process
 * holding the partition's delivery lease ({@link #tryDeliveryLease}), which
 * it keeps from reading a batch until its acknowledgement is applied. Their
 * list writes therefore take no partition lock, so many fsyncs never hold up
 * the client thread's next append. A retry after a crash may repeat a record;
 * {@link #unresolvedEventIds} counts each event once.
 */
public class OfferObservationOutbox
{
	private static final String LOCK_FILE = "offer-evidence.lock";
	private static final String DELIVERY_LEASE_FILE = "offer-delivery.lock";
	// A file lock belongs to the whole JVM, so threads of one process queue on
	// this monitor first. A thread already holding a partition re-enters it.
	private static final ConcurrentHashMap<Path, ReentrantLock> PROCESS_LOCKS = new ConcurrentHashMap<>();
	private static final ThreadLocal<Map<Path, PartitionLock>> HELD = ThreadLocal.withInitial(HashMap::new);
	private final Gson gson = new Gson();

	/**
	 * Takes the partition lock of {@code directory}, waiting for another
	 * thread or process that holds it; reentrant on one thread. Every holder
	 * keeps it only for local file work, never across a request.
	 */
	static PartitionLock lock(Path directory) throws IOException
	{
		Files.createDirectories(directory);
		Path key = directory.toRealPath();
		ReentrantLock guard = PROCESS_LOCKS.computeIfAbsent(key, ignored -> new ReentrantLock());
		guard.lock();
		try
		{
			PartitionLock held = HELD.get().get(key);
			if (held != null)
			{
				held.depth++;
				return held;
			}
			FileChannel channel = FileChannel.open(key.resolve(LOCK_FILE), StandardOpenOption.CREATE,
				StandardOpenOption.WRITE);
			try
			{
				held = new PartitionLock(key, guard, channel, channel.lock());
			}
			catch (IOException | RuntimeException e)
			{
				channel.close();
				throw e;
			}
			HELD.get().put(key, held);
			return held;
		}
		catch (IOException | RuntimeException e)
		{
			guard.unlock();
			throw e;
		}
	}

	static final class PartitionLock implements AutoCloseable
	{
		private final Path key;
		private final ReentrantLock guard;
		private final FileChannel channel;
		private final FileLock file;
		private int depth = 1;

		private PartitionLock(Path key, ReentrantLock guard, FileChannel channel, FileLock file)
		{
			this.key = key;
			this.guard = guard;
			this.channel = channel;
			this.file = file;
		}

		@Override
		public void close() throws IOException
		{
			try
			{
				if (--depth == 0)
				{
					HELD.get().remove(key);
					try
					{
						file.release();
					}
					finally
					{
						channel.close();
					}
				}
			}
			finally
			{
				guard.unlock();
			}
		}
	}

	/**
	 * The right to send {@code directory}'s next batch, or null while another
	 * process (or this one) holds it. A process that dies loses it with its
	 * file handles, so a crash never leaves a partition undeliverable.
	 */
	static DeliveryLease tryDeliveryLease(Path directory) throws IOException
	{
		FileChannel channel = FileChannel.open(directory.resolve(DELIVERY_LEASE_FILE), StandardOpenOption.CREATE,
			StandardOpenOption.WRITE);
		try
		{
			FileLock file;
			try
			{
				file = channel.tryLock();
			}
			catch (OverlappingFileLockException e)
			{
				file = null;
			}
			if (file == null)
			{
				channel.close();
				return null;
			}
			return new DeliveryLease(channel, file);
		}
		catch (IOException | RuntimeException e)
		{
			channel.close();
			throw e;
		}
	}

	static final class DeliveryLease implements AutoCloseable
	{
		private final FileChannel channel;
		private final FileLock file;

		private DeliveryLease(FileChannel channel, FileLock file)
		{
			this.channel = channel;
			this.file = file;
		}

		@Override
		public void close() throws IOException
		{
			try
			{
				file.release();
			}
			finally
			{
				channel.close();
			}
		}
	}

	/** Appends and fsyncs an event before any batch can include it. */
	public void append(Path path, PendingEvent event) throws IOException
	{
		try (PartitionLock ignored = lock(path.getParent()))
		{
			appendLine(path, gson.toJson(event));
		}
	}

	/** Reads the queue in original observation order, recovering only an incomplete final append. */
	public List<PendingEvent> readAll(Path path) throws IOException
	{
		try (PartitionLock ignored = lock(path.getParent()))
		{
			List<PendingEvent> result = new ArrayList<>();
			if (!Files.exists(path))
			{
				return result;
			}
			byte[] contents = Files.readAllBytes(path);
			int lineStart = 0;
			for (int i = 0; i < contents.length; i++)
			{
				if (contents[i] != '\n')
				{
					continue;
				}
				readCompleteLine(contents, lineStart, i, result);
				lineStart = i + 1;
			}

			if (lineStart < contents.length)
			{
				// append() writes and fsyncs the terminating newline with every
				// complete event. An unterminated tail is therefore either a complete
				// record whose newline alone was interrupted, or a partial final write.
				// Preserve the former by restoring its newline; discard only the latter.
				PendingEvent tail;
				try
				{
					tail = parseLine(contents, lineStart, contents.length);
				}
				catch (IOException e)
				{
					truncateIncompleteTail(path, lineStart);
					return result;
				}
				if (tail != null)
				{
					result.add(tail);
					appendTerminatingNewline(path);
				}
			}
			return result;
		}
	}

	private void readCompleteLine(byte[] contents, int start, int end, List<PendingEvent> result) throws IOException
	{
		PendingEvent event = parseLine(contents, start, end);
		if (event != null)
		{
			result.add(event);
		}
	}

	private PendingEvent parseLine(byte[] contents, int start, int end) throws IOException
	{
		String line = new String(contents, start, end - start, StandardCharsets.UTF_8);
		if (line.isBlank())
		{
			return null;
		}
		try
		{
			PendingEvent event = gson.fromJson(line, PendingEvent.class);
			if (event == null || event.parent == null || event.observation == null
				|| event.observation.eventId == null || event.observation.eventId.isEmpty())
			{
				throw new IOException("observation outbox contains an incomplete event");
			}
			if (event.formatVersion != null || event.origin != null || event.userId != null
				|| event.deviceId != null || event.characterBinding != null)
			{
				if (event.formatVersion == null || event.formatVersion != 1
					|| event.origin == null || event.origin.isEmpty()
					|| event.userId == null || event.userId.isEmpty()
					|| event.deviceId == null || event.deviceId.isEmpty()
					|| event.characterBinding == null || event.characterBinding.isEmpty())
				{
					throw new IOException("observation outbox contains an incomplete partition stamp");
				}
			}
			return event;
		}
		catch (JsonSyntaxException e)
		{
			throw new IOException("observation outbox contains invalid JSON", e);
		}
	}

	private static void appendTerminatingNewline(Path path) throws IOException
	{
		try (FileChannel channel = FileChannel.open(path, StandardOpenOption.APPEND, StandardOpenOption.WRITE))
		{
			writeFully(channel, ByteBuffer.wrap(new byte[]{'\n'}));
			channel.force(true);
		}
	}

	private static void truncateIncompleteTail(Path path, int start) throws IOException
	{
		try (FileChannel channel = FileChannel.open(path, StandardOpenOption.WRITE))
		{
			channel.truncate(start);
			channel.force(true);
		}
	}

	/** Removes only event IDs named by a committed acknowledgement or durable dead-letter write. */
	public void remove(Path path, Set<String> eventIds) throws IOException
	{
		try (PartitionLock ignored = lock(path.getParent()))
		{
			if (eventIds.isEmpty())
			{
				return;
			}
			List<PendingEvent> remaining = new ArrayList<>();
			for (PendingEvent event : readAll(path))
			{
				if (!eventIds.contains(event.observation.eventId))
				{
					remaining.add(event);
				}
			}
			rewrite(path, remaining);
		}
	}

	/**
	 * Keeps an acknowledged-but-unresolved event for display before it leaves
	 * the queue. Nothing reads these records back into Offer state.
	 */
	public void appendUnresolved(Path path, PendingEvent event, String reason, long acknowledgedAtMs) throws IOException
	{
		appendUnresolved(path, List.of(new UnresolvedRecord(event, reason, acknowledgedAtMs)));
	}

	/**
	 * Keeps every record with one write and one force, under the caller's
	 * delivery lease. A failure keeps nothing the caller may rely on; it keeps
	 * every event queued and a retry may repeat records, which
	 * {@link #unresolvedEventIds} counts once.
	 */
	public void appendUnresolved(Path path, List<UnresolvedRecord> records) throws IOException
	{
		List<String> lines = new ArrayList<>(records.size());
		for (UnresolvedRecord record : records)
		{
			lines.add(gson.toJson(record));
		}
		appendOutcomeLines(path, lines);
	}

	/**
	 * Writes every complete rejected event, each stamped with when this device gave
	 * up on it, with one write and one force, under the caller's delivery lease.
	 * A failure keeps every event queued.
	 */
	public void appendDeadLetters(Path path, List<DeadLetter> letters) throws IOException
	{
		List<String> lines = new ArrayList<>(letters.size());
		for (DeadLetter letter : letters)
		{
			lines.add(gson.toJson(letter));
		}
		appendOutcomeLines(path, lines);
	}

	/** The distinct event IDs kept as unresolved; a record repeated by a retry after a crash counts once. */
	public Set<String> unresolvedEventIds(Path path) throws IOException
	{
		Set<String> ids = new HashSet<>();
		if (!Files.exists(path))
		{
			return ids;
		}
		for (String line : Files.readAllLines(path, StandardCharsets.UTF_8))
		{
			if (line.isBlank())
			{
				continue;
			}
			try
			{
				UnresolvedRecord record = gson.fromJson(line, UnresolvedRecord.class);
				if (record != null && record.event != null && record.event.observation != null
					&& record.event.observation.eventId != null)
				{
					ids.add(record.event.observation.eventId);
				}
			}
			catch (JsonSyntaxException e)
			{
				// An interrupted append, or one being written now; the complete records still count.
			}
		}
		return ids;
	}

	private void appendLine(Path path, String json) throws IOException
	{
		appendLines(path, List.of(json));
	}

	/**
	 * Appends outcome records after ending any line a crashed writer left
	 * unterminated, so that torn record never swallows the first new one.
	 */
	private void appendOutcomeLines(Path path, List<String> records) throws IOException
	{
		if (records.isEmpty())
		{
			return;
		}
		if (Files.exists(path))
		{
			try (FileChannel channel = FileChannel.open(path, StandardOpenOption.READ))
			{
				ByteBuffer last = ByteBuffer.allocate(1);
				if (channel.size() > 0 && channel.read(last, channel.size() - 1) == 1 && last.get(0) != '\n')
				{
					appendTerminatingNewline(path);
				}
			}
		}
		appendLines(path, records);
	}

	private void appendLines(Path path, List<String> jsonLines) throws IOException
	{
		if (jsonLines.isEmpty())
		{
			return;
		}
		Files.createDirectories(path.getParent());
		StringBuilder text = new StringBuilder();
		for (String json : jsonLines)
		{
			text.append(json).append('\n');
		}
		byte[] bytes = text.toString().getBytes(StandardCharsets.UTF_8);
		try (FileChannel channel = FileChannel.open(path,
			StandardOpenOption.CREATE, StandardOpenOption.APPEND, StandardOpenOption.WRITE))
		{
			writeFully(channel, ByteBuffer.wrap(bytes));
			channel.force(true);
		}
		forceDirectory(path.getParent());
	}

	private void rewrite(Path path, List<PendingEvent> remaining) throws IOException
	{
		if (remaining.isEmpty())
		{
			Files.deleteIfExists(path);
			forceDirectory(path.getParent());
			return;
		}
		Files.createDirectories(path.getParent());
		Path tmp = Files.createTempFile(path.getParent(), "offer-observations", ".jsonl.tmp");
		try
		{
			try (FileChannel channel = FileChannel.open(tmp, StandardOpenOption.WRITE))
			{
				for (PendingEvent event : remaining)
				{
					writeFully(channel, ByteBuffer.wrap((gson.toJson(event) + "\n").getBytes(StandardCharsets.UTF_8)));
				}
				channel.force(true);
			}
			try
			{
				Files.move(tmp, path, StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE);
			}
			catch (AtomicMoveNotSupportedException e)
			{
				Files.move(tmp, path, StandardCopyOption.REPLACE_EXISTING);
			}
			forceDirectory(path.getParent());
		}
		finally
		{
			Files.deleteIfExists(tmp);
		}
	}

	private static void writeFully(FileChannel channel, ByteBuffer buffer) throws IOException
	{
		while (buffer.hasRemaining())
		{
			channel.write(buffer);
		}
	}

	static void forceDirectory(Path directory) throws IOException
	{
		forceDirectory(directory, System.getProperty("os.name", "").toLowerCase(Locale.ROOT).startsWith("windows"),
			OfferObservationOutbox::forceDirectoryChannel);
	}

	@FunctionalInterface
	interface DirectorySync
	{
		void force(Path directory) throws IOException;
	}

	/** Windows cannot open directories as FileChannels; file contents are still fsynced by callers. */
	static void forceDirectory(Path directory, boolean windows, DirectorySync sync) throws IOException
	{
		try
		{
			sync.force(directory);
		}
		catch (IOException | UnsupportedOperationException e)
		{
			if (!windows)
			{
				throw e;
			}
		}
	}

	private static void forceDirectoryChannel(Path directory) throws IOException
	{
		try (FileChannel channel = FileChannel.open(directory, StandardOpenOption.READ))
		{
			channel.force(true);
		}
	}

	/** Returns the largest pending sequence per offer, used to recover safely after a crash. */
	public java.util.Map<String, Long> maxSequences(Path path) throws IOException
	{
		try (PartitionLock ignored = lock(path.getParent()))
		{
			java.util.Map<String, Long> result = new java.util.HashMap<>();
			for (PendingEvent pending : readAll(path))
			{
				result.merge(pending.observation.offerUuid, pending.observation.offerSeq, Math::max);
			}
			return result;
		}
	}

	/**
	 * One queued event exactly as it was recorded: its Parent (with origin),
	 * its observation (event ID, device-local {@code offer_seq}) and the Linked
	 * device that recorded it. Delivery never rewrites any of these: a
	 * transport sends the event unchanged or leaves it queued, and the queue
	 * file is only ever appended to or filtered, never edited in place.
	 *
	 * {@code linkedDeviceId} may be null on a line written by an older build.
	 * Such a line still loads and keeps its null; it is not relabelled with
	 * whichever device logs in next.
	 */
	public static class PendingEvent
	{
		@SerializedName("format_version")
		public Integer formatVersion;
		public String origin;
		@SerializedName("user_id")
		public String userId;
		@SerializedName("device_id")
		public String deviceId;
		@SerializedName("character_binding")
		public String characterBinding;
		@SerializedName("character_id")
		public String characterId;
		public OfferObservation.ParentOffer parent;
		public OfferObservation.Event observation;
		@SerializedName("linked_device_id")
		public String linkedDeviceId;

		public PendingEvent()
		{
		}

		public PendingEvent(OfferObservation.ParentOffer parent, OfferObservation.Event observation,
			String linkedDeviceId)
		{
			this.parent = parent;
			this.observation = observation;
			this.linkedDeviceId = linkedDeviceId;
		}
	}

	public static class DeadLetter
	{
		public PendingEvent event;
		public String reason;
		@SerializedName("dead_lettered_at_ms")
		public Long deadLetteredAtMs;

		DeadLetter(PendingEvent event, String reason, long deadLetteredAtMs)
		{
			this.event = event;
			this.reason = reason;
			this.deadLetteredAtMs = deadLetteredAtMs;
		}
	}

	/**
	 * An event the server acknowledged and keeps, but does not count: it is
	 * in no Flip total and changes no Offer. Kept only so the Sidebar can say
	 * so.
	 */
	public static class UnresolvedRecord
	{
		public static final String STATUS = "retained_not_counted";

		public String status;
		public PendingEvent event;
		public String reason;
		@SerializedName("acknowledged_at_ms")
		public long acknowledgedAtMs;

		UnresolvedRecord(PendingEvent event, String reason, long acknowledgedAtMs)
		{
			this.status = STATUS;
			this.event = event;
			this.reason = reason;
			this.acknowledgedAtMs = acknowledgedAtMs;
		}
	}
}
