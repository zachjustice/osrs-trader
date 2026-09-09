package com.flipcopilot.offers;

import com.google.gson.Gson;
import com.google.gson.JsonSyntaxException;
import java.io.BufferedReader;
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

	/** Reads the queue in original observation order. Corruption keeps the whole queue blocked and intact. */
	public synchronized List<PendingEvent> readAll(Path path) throws IOException
	{
		List<PendingEvent> result = new ArrayList<>();
		if (!Files.exists(path))
		{
			return result;
		}
		try (BufferedReader reader = Files.newBufferedReader(path, StandardCharsets.UTF_8))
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
					PendingEvent event = gson.fromJson(line, PendingEvent.class);
					if (event == null || event.parent == null || event.observation == null
						|| event.observation.eventId == null || event.observation.eventId.isEmpty())
					{
						throw new IOException("observation outbox contains an incomplete event");
					}
					result.add(event);
				}
				catch (JsonSyntaxException e)
				{
					throw new IOException("observation outbox contains invalid JSON", e);
				}
			}
		}
		return result;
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

	public static class PendingEvent
	{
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

		DeadLetter(PendingEvent event, String reason)
		{
			this.event = event;
			this.reason = reason;
		}
	}
}
