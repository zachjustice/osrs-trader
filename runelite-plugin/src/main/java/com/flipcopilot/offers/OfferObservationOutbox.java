package com.flipcopilot.offers;

import com.google.gson.Gson;
import com.google.gson.JsonSyntaxException;
import com.google.gson.annotations.SerializedName;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.channels.FileChannel;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.Set;

/**
 * Durable local queue for irreplaceable offer observations. It is separate
 * from both {@code trades.json} and {@code trades.wal.jsonl}: ordinary offer
 * snapshot compaction cannot clear observations that the server has not
 * acknowledged. Every line contains the event and the parent offer needed to
 * commit it in one server transaction.
 *
 * Every file operation holds {@link #LOCK}, shared by all instances: the
 * client thread performs durability-critical appends while a delivery thread,
 * through its own instance, reads batches and rewrites the queue without the
 * acknowledged events. An append can never land between that read and rewrite.
 * The one exception is the unresolved and dead-letter files, which only a
 * delivery thread writes: their list writes ({@link #appendUnresolved(Path,
 * List)}, {@link #appendDeadLetters(Path, List)}) take no lock, so many fsyncs
 * never hold up the recorder.
 */
public class OfferObservationOutbox
{
	private static final String OUTBOX_FILE_NAME = "offer-observations.outbox.jsonl";
	private static final String DEAD_LETTER_FILE_NAME = "offer-observations.dead-letter.jsonl";
	/** Held by every queue file operation, and by a recorder across an append and its sequence checkpoint. */
	static final Object LOCK = new Object();
	private final Gson gson = new Gson();

	public static Path defaultPath()
	{
		return OfferHistoryFile.runeliteDir().resolve(OUTBOX_FILE_NAME);
	}

	public static Path defaultDeadLetterPath()
	{
		return OfferHistoryFile.runeliteDir().resolve(DEAD_LETTER_FILE_NAME);
	}

	/** Appends and fsyncs an event before any batch can include it. */
	public void append(Path path, PendingEvent event) throws IOException
	{
		synchronized (LOCK)
		{
			appendLine(path, gson.toJson(event));
		}
	}

	/** Reads the queue in original observation order, recovering only an incomplete final append. */
	public List<PendingEvent> readAll(Path path) throws IOException
	{
		synchronized (LOCK)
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
		synchronized (LOCK)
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

	/** Writes the complete rejected event and reason before the caller removes it from the outbox. */
	public void appendDeadLetter(Path path, PendingEvent event, String reason) throws IOException
	{
		synchronized (LOCK)
		{
			appendLine(path, gson.toJson(new DeadLetter(event, reason)));
		}
	}

	/** The same complete record, stamped with when this device gave up on the event, for audit. */
	public void appendDeadLetter(Path path, PendingEvent event, String reason, long deadLetteredAtMs) throws IOException
	{
		DeadLetter letter = new DeadLetter(event, reason);
		letter.deadLetteredAtMs = deadLetteredAtMs;
		synchronized (LOCK)
		{
			appendLine(path, gson.toJson(letter));
		}
	}

	/**
	 * Keeps an acknowledged-but-unresolved event for display before it leaves
	 * the queue. Nothing reads these records back into Offer state.
	 */
	public void appendUnresolved(Path path, PendingEvent event, String reason, long acknowledgedAtMs) throws IOException
	{
		synchronized (LOCK)
		{
			appendLine(path, gson.toJson(new UnresolvedRecord(event, reason, acknowledgedAtMs)));
		}
	}

	/**
	 * Keeps every record with one write and one force. Takes no {@link #LOCK}: the
	 * unresolved file is written only by its partition's delivery thread, never by
	 * the recorder, so a long list never holds up an append on the client thread.
	 * A failure keeps nothing the caller may rely on; it keeps every event queued
	 * and a retry may repeat records, which {@link #unresolvedEventIds} counts once.
	 */
	public void appendUnresolved(Path path, List<UnresolvedRecord> records) throws IOException
	{
		List<String> lines = new ArrayList<>(records.size());
		for (UnresolvedRecord record : records)
		{
			lines.add(gson.toJson(record));
		}
		appendLines(path, lines);
	}

	/**
	 * Writes every complete rejected event, each stamped with when this device gave
	 * up on it, with one write and one force. Takes no {@link #LOCK}, for the same
	 * reason as {@link #appendUnresolved(Path, List)}: only the delivery thread
	 * writes the dead letter. A failure keeps every event queued.
	 */
	public void appendDeadLetters(Path path, List<DeadLetter> letters) throws IOException
	{
		List<String> lines = new ArrayList<>(letters.size());
		for (DeadLetter letter : letters)
		{
			lines.add(gson.toJson(letter));
		}
		appendLines(path, lines);
	}

	/** The distinct event IDs kept as unresolved; a record repeated by a retry after a crash counts once. */
	public Set<String> unresolvedEventIds(Path path) throws IOException
	{
		synchronized (LOCK)
		{
			Set<String> ids = new java.util.HashSet<>();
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
					// An interrupted final append; the complete records still count.
				}
			}
			return ids;
		}
	}

	private void appendLine(Path path, String json) throws IOException
	{
		appendLines(path, List.of(json));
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
		synchronized (LOCK)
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
	 * {@code linkedDeviceId} is null for an event queued before the plugin had
	 * a Linked device (the loopback workflow). Such a line still loads and
	 * keeps its null; it is not relabelled with whichever device logs in next.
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

		DeadLetter(PendingEvent event, String reason)
		{
			this.event = event;
			this.reason = reason;
		}

		DeadLetter(PendingEvent event, String reason, long deadLetteredAtMs)
		{
			this(event, reason);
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
