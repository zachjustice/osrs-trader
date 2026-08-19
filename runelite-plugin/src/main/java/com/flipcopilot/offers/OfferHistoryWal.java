package com.flipcopilot.offers;

import com.google.gson.Gson;
import com.google.gson.JsonSyntaxException;
import java.io.BufferedReader;
import java.io.IOException;
import java.nio.channels.FileChannel;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;
import java.util.ArrayList;
import java.util.List;
import lombok.extern.slf4j.Slf4j;

/**
 * A small append-only write-ahead log for individual offer events, sitting
 * in front of {@link OfferHistoryFile}'s full-snapshot {@code trades.json}.
 *
 * {@link OfferTracker} used to serialize and rewrite the *entire* account
 * history on every single offer event -- O(total history) work per event,
 * forever. This class exists so the per-event write can instead be O(1): one
 * compact JSON line, appended and fsynced. The full snapshot is then only
 * rewritten periodically (see {@code OfferTracker.COMPACT_EVERY_N_EVENTS}),
 * with any WAL entries not yet folded into a snapshot replayed back into the
 * in-memory model on startup ({@code OfferTracker.register}) for crash
 * recovery. `trades.json` itself is unaffected in shape or location -- this
 * file (`trades.wal.jsonl`) is a purely internal Java-side buffer that
 * `flip/tradelog/offers.py` never reads.
 */
@Slf4j
public class OfferHistoryWal
{
	private static final String WAL_FILE_NAME = "trades.wal.jsonl";

	/** Compact (non-pretty) so each entry serializes to exactly one line. */
	private final Gson gson = new Gson();

	public static Path defaultPath()
	{
		return OfferHistoryFile.runeliteDir().resolve(WAL_FILE_NAME);
	}

	/** Appends one entry and fsyncs it -- the durability-critical write for a single offer event. */
	public void append(Path path, Entry entry) throws IOException
	{
		Files.createDirectories(path.getParent());
		String line = gson.toJson(entry) + "\n";
		try (FileChannel ch = FileChannel.open(path, StandardOpenOption.CREATE, StandardOpenOption.APPEND, StandardOpenOption.WRITE))
		{
			ch.write(java.nio.ByteBuffer.wrap(line.getBytes(StandardCharsets.UTF_8)));
			ch.force(true);
		}
	}

	/**
	 * Reads every entry currently in the WAL, in append order. A corrupt or
	 * truncated last line (e.g. a crash mid-append) is skipped and logged
	 * rather than failing the whole read -- the same tolerance
	 * {@link OfferHistoryFile#load} already applies to a corrupt snapshot.
	 * A structurally incomplete but syntactically valid line (e.g. missing
	 * the {@code offer} object, or an offer with no {@code uuid}) is skipped
	 * the same way -- {@code OfferHistoryFile.PluginJson#upsert} assumes
	 * every field it touches is non-null and NPEs otherwise, and this is the
	 * one place with per-line granularity to drop just the bad entry instead
	 * of the whole recovery.
	 */
	public List<Entry> readAll(Path path) throws IOException
	{
		List<Entry> out = new ArrayList<>();
		if (!Files.exists(path))
		{
			return out;
		}
		try (BufferedReader r = Files.newBufferedReader(path, StandardCharsets.UTF_8))
		{
			String line;
			while ((line = r.readLine()) != null)
			{
				if (line.isBlank())
				{
					continue;
				}
				try
				{
					Entry entry = gson.fromJson(line, Entry.class);
					if (entry == null)
					{
						continue;
					}
					if (entry.offer == null || !entry.offer.hasUsableUuid())
					{
						log.warn("Skipping offer history WAL line with a missing/null offer or uuid");
						continue;
					}
					out.add(entry);
				}
				catch (JsonSyntaxException e)
				{
					log.warn("Skipping corrupt offer history WAL line: {}", e.toString());
				}
			}
		}
		return out;
	}

	/** Called after a successful compaction -- the WAL's entries are now folded into the snapshot. */
	public void clear(Path path) throws IOException
	{
		Files.deleteIfExists(path);
	}

	/** One WAL record: the same {@code (itemId, itemName, OfferRecord)} triple {@link OfferHistoryFile.PluginJson#upsert} consumes. */
	public static class Entry
	{
		public int id;
		public String name;
		public OfferHistoryFile.OfferRecord offer;

		public Entry()
		{
		}

		public Entry(int id, String name, OfferHistoryFile.OfferRecord offer)
		{
			this.id = id;
			this.name = name;
			this.offer = offer;
		}
	}
}
