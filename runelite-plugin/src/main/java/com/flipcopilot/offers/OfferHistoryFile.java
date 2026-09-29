package com.flipcopilot.offers;

import com.google.gson.Gson;
import com.google.gson.GsonBuilder;
import com.google.gson.JsonSyntaxException;
import com.google.gson.annotations.SerializedName;
import java.io.IOException;
import java.io.Reader;
import java.io.Writer;
import java.nio.channels.FileChannel;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.util.ArrayList;
import java.util.List;
import lombok.extern.slf4j.Slf4j;

/**
 * Reads/writes Flip Copilot's own GE offer-history JSON, in the same
 * {@code trades[]}/{@code h.sO[]} shape the "Flipping Utilities" RuneLite
 * plugin uses -- flip/tradelog/offers.py's parse_plugin_json is reused
 * unchanged against this file, so only the default path changed on the
 * Python side.
 *
 * Writes are atomic (temp file + rename) since a separate process (`flip
 * web`, on startup and on its Refresh button) reads this file concurrently
 * with the plugin writing to it, and durable (fsync of the temp file before
 * the rename, best-effort fsync of the directory after) so an unclean
 * shutdown can't revert this file to a stale version.
 *
 * Mirrors Flipping Utilities' live+backup file pair in shape only --
 * {@link #defaultBackupPath()} exists so the Python importer keeps working
 * unchanged, but nothing populates it yet; no pruning is implemented. This is
 * the compact current/final parent-offer snapshot for FIFO matching, not the
 * append-only fill-timing record. {@link OfferObservationOutbox} owns that
 * independent durability path, so rewriting this file cannot acknowledge or
 * clear a pending observation.
 */
@Slf4j
public class OfferHistoryFile
{
	private static final String DATA_DIR_NAME = "flipcopilot";
	private static final String LIVE_FILE_NAME = "trades.json";
	private static final String BACKUP_FILE_NAME = "trades.backup.json";

	private final Gson gson = new GsonBuilder().setPrettyPrinting().create();

	public static Path defaultLivePath()
	{
		return runeliteDir().resolve(LIVE_FILE_NAME);
	}

	public static Path defaultBackupPath()
	{
		return runeliteDir().resolve(BACKUP_FILE_NAME);
	}

	// Package-private so OfferHistoryWal's trades.wal.jsonl resolves against
	// the same directory instead of hardcoding the ".runelite/flipcopilot"
	// path a second time.
	static Path runeliteDir()
	{
		return Paths.get(System.getProperty("user.home"), ".runelite", DATA_DIR_NAME);
	}

	public PluginJson load(Path path)
	{
		if (!Files.exists(path))
		{
			return new PluginJson();
		}
		try (Reader r = Files.newBufferedReader(path, StandardCharsets.UTF_8))
		{
			PluginJson parsed = gson.fromJson(r, PluginJson.class);
			if (parsed == null)
			{
				return new PluginJson();
			}
			if (!isStructurallyValid(parsed))
			{
				log.warn("Offer history file {} has a missing/null field Gson didn't reject as invalid JSON", path);
				quarantine(path);
				return new PluginJson();
			}
			return parsed;
		}
		catch (IOException | JsonSyntaxException e)
		{
			log.warn("Failed to read offer history file {}: {}", path, e.toString());
			quarantine(path);
			return new PluginJson();
		}
	}

	/**
	 * Gson leaves a field {@code null} instead of raising {@link JsonSyntaxException}
	 * when a key is absent or explicitly {@code null} -- a syntactically valid
	 * file can still carry a structurally broken entry (e.g. {@code "h":null},
	 * or an offer with no {@code uuid}). {@link PluginJson#upsert} assumes
	 * every entry/offer field it touches is non-null and NPEs otherwise, so
	 * this check runs once here, at the boundary that already knows how to
	 * quarantine bad data, instead of defending every call site that reads
	 * the model afterward.
	 */
	private boolean isStructurallyValid(PluginJson model)
	{
		if (model.trades == null)
		{
			return false;
		}
		for (TradeEntry entry : model.trades)
		{
			if (entry == null || entry.h == null || entry.h.offers == null)
			{
				return false;
			}
			for (OfferRecord record : entry.h.offers)
			{
				if (record == null || !record.hasUsableUuid())
				{
					return false;
				}
			}
		}
		return true;
	}

	/**
	 * Moves an unreadable/corrupt file aside instead of leaving it to be
	 * silently overwritten by the next successful write -- {@link #load}
	 * degrades to an empty model on a parse failure, and without this the
	 * corrupt bytes (and every trade recorded before the corruption) would
	 * be gone for good the moment the plugin next persists.
	 */
	private void quarantine(Path path)
	{
		Path quarantined = path.resolveSibling(path.getFileName() + ".corrupt-" + System.currentTimeMillis());
		try
		{
			Files.move(path, quarantined, StandardCopyOption.REPLACE_EXISTING);
			log.warn("Preserved corrupt offer history file at {}", quarantined);
		}
		catch (IOException e)
		{
			log.warn("Failed to preserve corrupt offer history file {}: {}", path, e.toString());
		}
	}

	/** Serializes off the caller's model reference so a slow write can be handed to another thread without racing further mutation of a live model. */
	public String toJson(PluginJson model)
	{
		return gson.toJson(model);
	}

	public void write(Path path, PluginJson model) throws IOException
	{
		writeJson(path, toJson(model));
	}

	public void writeJson(Path path, String json) throws IOException
	{
		Files.createDirectories(path.getParent());
		Path tmp = Files.createTempFile(path.getParent(), "trades", ".json.tmp");
		try
		{
			try (Writer w = Files.newBufferedWriter(tmp, StandardCharsets.UTF_8))
			{
				w.write(json);
			}
			// Atomicity (the move below) only guarantees a reader never
			// sees a torn file -- it says nothing about durability. Without
			// fsyncing the temp file's data first, an unclean shutdown can
			// leave the rename durable in the filesystem journal while the
			// data it points at isn't, reverting this file to a stale
			// version on reboot.
			try (FileChannel ch = FileChannel.open(tmp, StandardOpenOption.WRITE))
			{
				ch.force(true);
			}
			try
			{
				Files.move(tmp, path, StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE);
			}
			catch (AtomicMoveNotSupportedException e)
			{
				Files.move(tmp, path, StandardCopyOption.REPLACE_EXISTING);
			}
			fsyncDirectoryBestEffort(path.getParent());
		}
		finally
		{
			// No-op if the move above succeeded (tmp no longer exists at
			// this path); cleans up the temp file on any failure instead of
			// leaking it into the data directory.
			Files.deleteIfExists(tmp);
		}
	}

	/**
	 * The rename itself needs its own fsync (of the containing directory)
	 * to be durable across a crash on most POSIX filesystems -- best-effort
	 * because directory fsync isn't supported on Windows (throws
	 * IOException there), and losing that half of the durability guarantee
	 * on Windows is an acceptable degrade, not a reason to fail the write.
	 */
	private void fsyncDirectoryBestEffort(Path dir)
	{
		try (FileChannel ch = FileChannel.open(dir, StandardOpenOption.READ))
		{
			ch.force(true);
		}
		catch (IOException e)
		{
			log.debug("Directory fsync unsupported or failed for {}: {}", dir, e.toString());
		}
	}

	/** Top-level {@code {"trades": [...]}} shape. */
	public static class PluginJson
	{
		public List<TradeEntry> trades = new ArrayList<>();

		/** Upsert by {@code record.uuid} within the item's offer list, creating the item's entry if needed. */
		public void upsert(int itemId, String itemName, OfferRecord record)
		{
			TradeEntry entry = null;
			for (TradeEntry candidate : trades)
			{
				if (candidate.id == itemId)
				{
					entry = candidate;
					break;
				}
			}
			if (entry == null)
			{
				entry = new TradeEntry();
				entry.id = itemId;
				entry.name = itemName;
				trades.add(entry);
			}
			else if (itemName != null && !itemName.isEmpty())
			{
				entry.name = itemName;
			}

			List<OfferRecord> offers = entry.h.offers;
			for (int i = 0; i < offers.size(); i++)
			{
				if (offers.get(i).uuid.equals(record.uuid))
				{
					offers.set(i, record);
					return;
				}
			}
			offers.add(record);
		}
	}

	public static class TradeEntry
	{
		public int id;
		public String name;
		public History h = new History();
	}

	public static class History
	{
		@SerializedName("sO")
		public List<OfferRecord> offers = new ArrayList<>();
	}

	/** One offer record; field names mirror flip/tradelog/offers.py:parse_plugin_json's expected keys. */
	public static class OfferRecord
	{
		public String uuid;
		public int id;
		@SerializedName("b")
		public boolean buy;
		@SerializedName("p")
		public long price;
		// The gold GrandExchangeOffer.getSpent() reports as actually moved,
		// distinct from `price` (the operator's typed offer price) -- the GE
		// fills a buy at `price` or below and refunds the difference, so the
		// real cost can be lower. internal/tradelog/offers's Go parser treats
		// this key as optional/nullable, since every record written before
		// this field existed has no "sp" key at all.
		@SerializedName("sp")
		public long spent;
		@SerializedName("t")
		public Long completedAtMs;
		@SerializedName("cQIT")
		public int qtyFilled;
		@SerializedName("tQIT")
		public int qtyTotal;
		@SerializedName("s")
		public int slot;
		@SerializedName("st")
		public String state;
		public Long tradeStartedAt;

		/** {@code uuid} is the primary key {@link PluginJson#upsert} matches on -- unusable without one. */
		boolean hasUsableUuid()
		{
			return uuid != null && !uuid.isEmpty();
		}
	}
}
