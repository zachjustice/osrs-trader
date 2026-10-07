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
 * Methods are synchronized because the client thread performs durability-
 * critical appends while the write executor reads and acknowledges batches.
 */
public class OfferObservationOutbox
{
	private static final String OUTBOX_FILE_NAME = "offer-observations.outbox.jsonl";
	private static final String DEAD_LETTER_FILE_NAME = "offer-observations.dead-letter.jsonl";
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
	public synchronized void append(Path path, PendingEvent event) throws IOException
	{
		appendLine(path, gson.toJson(event));
	}

	/** Reads the queue in original observation order, recovering only an incomplete final append. */
	public synchronized List<PendingEvent> readAll(Path path) throws IOException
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
	public synchronized void remove(Path path, Set<String> eventIds) throws IOException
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

	/** Writes the complete rejected event and reason before the caller removes it from the outbox. */
	public synchronized void appendDeadLetter(Path path, PendingEvent event, String reason) throws IOException
	{
		appendLine(path, gson.toJson(new DeadLetter(event, reason)));
	}

	private void appendLine(Path path, String json) throws IOException
	{
		Files.createDirectories(path.getParent());
		byte[] bytes = (json + "\n").getBytes(StandardCharsets.UTF_8);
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
	public synchronized java.util.Map<String, Long> maxSequences(Path path) throws IOException
	{
		java.util.Map<String, Long> result = new java.util.HashMap<>();
		for (PendingEvent pending : readAll(path))
		{
			result.merge(pending.observation.offerUuid, pending.observation.offerSeq, Math::max);
		}
		return result;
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

		DeadLetter(PendingEvent event, String reason)
		{
			this.event = event;
			this.reason = reason;
		}
	}
}
