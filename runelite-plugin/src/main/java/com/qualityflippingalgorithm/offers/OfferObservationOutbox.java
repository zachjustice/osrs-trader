package com.qualityflippingalgorithm.offers;

import com.google.gson.Gson;
import com.google.gson.JsonSyntaxException;
import com.google.gson.annotations.SerializedName;
import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStream;
import java.nio.ByteBuffer;
import java.nio.channels.FileChannel;
import java.nio.channels.FileLock;
import java.nio.channels.OverlappingFileLockException;
import java.nio.charset.StandardCharsets;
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
import net.runelite.client.util.Filepath;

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
 * the recording worker's next append. A retry after a crash may repeat a record;
 * {@link #unresolvedEventIds} counts each event once.
 */
public class OfferObservationOutbox
{
	private static final String LOCK_FILE = "offer-evidence.lock";
	private static final String DELIVERY_LEASE_FILE = "offer-delivery.lock";
	// A file lock belongs to the whole JVM, so threads of one process queue on
	// this monitor first. A thread already holding a partition re-enters it.
	private static final ConcurrentHashMap<Filepath, ReentrantLock> PROCESS_LOCKS = new ConcurrentHashMap<>();
	private static final ThreadLocal<Map<Filepath, PartitionLock>> HELD = ThreadLocal.withInitial(HashMap::new);
	private final Gson gson;

	public OfferObservationOutbox(Gson gson)
	{
		this.gson = gson;
	}

	/**
	 * Takes the partition lock of {@code directory}, waiting for another
	 * thread or process that holds it; reentrant on one thread. Every holder
	 * keeps it only for local file work, never across a request.
	 */
	static PartitionLock lock(Filepath directory) throws IOException
	{
		directory.createDirectories();
		ReentrantLock guard = PROCESS_LOCKS.computeIfAbsent(directory, ignored -> new ReentrantLock());
		guard.lock();
		try
		{
			PartitionLock held = HELD.get().get(directory);
			if (held != null)
			{
				held.depth++;
				return held;
			}
			FileChannel channel = directory.joinSegment(LOCK_FILE).openFileChannel(StandardOpenOption.CREATE,
				StandardOpenOption.WRITE);
			try
			{
				held = new PartitionLock(directory, guard, channel, channel.lock());
			}
			catch (IOException | RuntimeException e)
			{
				channel.close();
				throw e;
			}
			HELD.get().put(directory, held);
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
		private final Filepath key;
		private final ReentrantLock guard;
		private final FileChannel channel;
		private final FileLock file;
		private int depth = 1;

		private PartitionLock(Filepath key, ReentrantLock guard, FileChannel channel, FileLock file)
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
	static DeliveryLease tryDeliveryLease(Filepath directory) throws IOException
	{
		FileChannel channel = directory.joinSegment(DELIVERY_LEASE_FILE).openFileChannel(StandardOpenOption.CREATE,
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
	public void append(Filepath path, PendingEvent event) throws IOException
	{
		try (PartitionLock ignored = lock(path.getParent()))
		{
			appendLine(path, gson.toJson(event));
		}
	}

	/** Reads the queue in original observation order, recovering only an incomplete final append. */
	public List<PendingEvent> readAll(Filepath path) throws IOException
	{
		try (PartitionLock ignored = lock(path.getParent()))
		{
			List<PendingEvent> result = new ArrayList<>();
			if (!path.exists())
			{
				return result;
			}
			byte[] contents;
			try (InputStream input = path.openInputStream())
			{
				contents = input.readAllBytes();
			}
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
				|| event.characterBinding != null)
			{
				if (event.formatVersion == null || event.formatVersion != 1
					|| event.origin == null || event.origin.isEmpty()
					|| event.userId == null || event.userId.isEmpty()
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

	private static void appendTerminatingNewline(Filepath path) throws IOException
	{
		try (FileChannel channel = path.openFileChannel(StandardOpenOption.APPEND, StandardOpenOption.WRITE))
		{
			writeFully(channel, ByteBuffer.wrap(new byte[]{'\n'}));
			channel.force(true);
		}
	}

	private static void truncateIncompleteTail(Filepath path, int start) throws IOException
	{
		try (FileChannel channel = path.openFileChannel(StandardOpenOption.WRITE))
		{
			channel.truncate(start);
			channel.force(true);
		}
	}

	/** Removes only event IDs named by a committed acknowledgement or durable dead-letter write. */
	public void remove(Filepath path, Set<String> eventIds) throws IOException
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
	public void appendUnresolved(Filepath path, PendingEvent event, String reason, long acknowledgedAtMs) throws IOException
	{
		appendUnresolved(path, List.of(new UnresolvedRecord(event, reason, acknowledgedAtMs)));
	}

	/**
	 * Keeps every record with one write and one force, under the caller's
	 * delivery lease. A failure keeps nothing the caller may rely on; it keeps
	 * every event queued and a retry may repeat records, which
	 * {@link #unresolvedEventIds} counts once.
	 */
	public void appendUnresolved(Filepath path, List<UnresolvedRecord> records) throws IOException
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
	public void appendDeadLetters(Filepath path, List<DeadLetter> letters) throws IOException
	{
		List<String> lines = new ArrayList<>(letters.size());
		for (DeadLetter letter : letters)
		{
			lines.add(gson.toJson(letter));
		}
		appendOutcomeLines(path, lines);
	}

	/** The distinct event IDs kept as unresolved; a record repeated by a retry after a crash counts once. */
	public Set<String> unresolvedEventIds(Filepath path) throws IOException
	{
		Set<String> ids = new HashSet<>();
		if (!path.exists())
		{
			return ids;
		}
		try (BufferedReader reader = path.openBufferedReader())
		{
			String line;
			while ((line = reader.readLine()) != null)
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
		}
		return ids;
	}

	private void appendLine(Filepath path, String json) throws IOException
	{
		appendLines(path, List.of(json));
	}

	/**
	 * Appends outcome records after ending any line a crashed writer left
	 * unterminated, so that torn record never swallows the first new one.
	 */
	private void appendOutcomeLines(Filepath path, List<String> records) throws IOException
	{
		if (records.isEmpty())
		{
			return;
		}
		if (path.exists())
		{
			try (FileChannel channel = path.openFileChannel(StandardOpenOption.READ))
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

	private void appendLines(Filepath path, List<String> jsonLines) throws IOException
	{
		if (jsonLines.isEmpty())
		{
			return;
		}
		path.getParent().createDirectories();
		StringBuilder text = new StringBuilder();
		for (String json : jsonLines)
		{
			text.append(json).append('\n');
		}
		byte[] bytes = text.toString().getBytes(StandardCharsets.UTF_8);
		try (FileChannel channel = path.openFileChannel(StandardOpenOption.CREATE, StandardOpenOption.APPEND, StandardOpenOption.WRITE))
		{
			writeFully(channel, ByteBuffer.wrap(bytes));
			channel.force(true);
		}
		forceDirectory(path.getParent());
	}

	private void rewrite(Filepath path, List<PendingEvent> remaining) throws IOException
	{
		if (remaining.isEmpty())
		{
			path.deleteIfExists();
			forceDirectory(path.getParent());
			return;
		}
		path.getParent().createDirectories();
		Filepath tmp = path.getParent().createTempFile("offer-observations", ".jsonl.tmp");
		try
		{
			try (FileChannel channel = tmp.openFileChannel(StandardOpenOption.WRITE))
			{
				for (PendingEvent event : remaining)
				{
					writeFully(channel, ByteBuffer.wrap((gson.toJson(event) + "\n").getBytes(StandardCharsets.UTF_8)));
				}
				channel.force(true);
			}
			tmp.moveTo(path, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
			forceDirectory(path.getParent());
		}
		finally
		{
			tmp.deleteIfExists();
		}
	}

	private static void writeFully(FileChannel channel, ByteBuffer buffer) throws IOException
	{
		while (buffer.hasRemaining())
		{
			channel.write(buffer);
		}
	}

	static void forceDirectory(Filepath directory) throws IOException
	{
		forceDirectory(directory, System.getProperty("os.name", "").toLowerCase(Locale.ROOT).startsWith("windows"),
			OfferObservationOutbox::forceDirectoryChannel);
	}

	@FunctionalInterface
	interface DirectorySync
	{
		void force(Filepath directory) throws IOException;
	}

	/** Windows cannot open directories as FileChannels; file contents are still fsynced by callers. */
	static void forceDirectory(Filepath directory, boolean windows, DirectorySync sync) throws IOException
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

	private static void forceDirectoryChannel(Filepath directory) throws IOException
	{
		try (FileChannel channel = directory.openFileChannel(StandardOpenOption.READ))
		{
			channel.force(true);
		}
	}

	/** Returns the largest pending sequence per offer, used to recover safely after a crash. */
	public java.util.Map<String, Long> maxSequences(Filepath path) throws IOException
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
	 * One queued event exactly as it was recorded: its Parent (with origin) and
	 * its observation (event ID, {@code offer_seq}). Delivery never rewrites
	 * any of these: a transport sends the event unchanged or leaves it queued,
	 * and the queue file is only ever appended to or filtered, never edited in
	 * place. The server takes the uploading device from the credential, so
	 * whichever Linked device drains the queue owns the upload.
	 */
	public static class PendingEvent
	{
		@SerializedName("format_version")
		public Integer formatVersion;
		public String origin;
		@SerializedName("user_id")
		public String userId;
		@SerializedName("character_binding")
		public String characterBinding;
		@SerializedName("character_id")
		public String characterId;
		public OfferObservation.ParentOffer parent;
		public OfferObservation.Event observation;

		public PendingEvent()
		{
		}

		public PendingEvent(OfferObservation.ParentOffer parent, OfferObservation.Event observation)
		{
			this.parent = parent;
			this.observation = observation;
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
