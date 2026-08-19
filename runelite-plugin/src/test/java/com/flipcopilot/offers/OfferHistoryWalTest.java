package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Verifies the append-only WAL round-trips entries in append order and
 * tolerates a corrupt/truncated last line (the crash-mid-append case) rather
 * than failing the whole read -- the same recovery philosophy
 * OfferHistoryFileTest exercises for a corrupt full snapshot.
 */
public class OfferHistoryWalTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	private final OfferHistoryWal wal = new OfferHistoryWal();

	@Test
	public void readAllOnMissingFileReturnsEmptyList() throws IOException
	{
		Path path = tmp.getRoot().toPath().resolve("does-not-exist.wal.jsonl");

		assertTrue(wal.readAll(path).isEmpty());
	}

	@Test
	public void appendThenReadAllRoundTripsEntriesInOrder() throws IOException
	{
		Path path = tmp.getRoot().toPath().resolve("trades.wal.jsonl");

		wal.append(path, entry("u1", 554, "Fire rune"));
		wal.append(path, entry("u2", 555, "Water rune"));

		List<OfferHistoryWal.Entry> entries = wal.readAll(path);
		assertEquals(2, entries.size());
		assertEquals("u1", entries.get(0).offer.uuid);
		assertEquals(554, entries.get(0).id);
		assertEquals("u2", entries.get(1).offer.uuid);
		assertEquals(555, entries.get(1).id);
	}

	@Test
	public void corruptLastLineIsSkippedNotFatal() throws IOException
	{
		Path path = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		wal.append(path, entry("good", 554, "Fire rune"));
		// Simulate a crash mid-append: a torn, non-JSON final line.
		Files.write(path, "{not valid json\n".getBytes(StandardCharsets.UTF_8),
			java.nio.file.StandardOpenOption.APPEND);

		List<OfferHistoryWal.Entry> entries = wal.readAll(path);

		assertEquals(1, entries.size());
		assertEquals("good", entries.get(0).offer.uuid);
	}

	@Test
	public void lineMissingOfferObjectIsSkippedNotFatal() throws IOException
	{
		// Syntactically valid JSON -- missing "offer" is not a JSON syntax
		// error, just an absent key Gson leaves null -- but replaying it
		// through PluginJson#upsert would NPE.
		Path path = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		Files.write(path, "{\"id\":554,\"name\":\"Fire rune\"}\n".getBytes(StandardCharsets.UTF_8));
		wal.append(path, entry("good", 555, "Water rune"));

		List<OfferHistoryWal.Entry> entries = wal.readAll(path);

		assertEquals(1, entries.size());
		assertEquals("good", entries.get(0).offer.uuid);
	}

	@Test
	public void lineWithOfferMissingUuidIsSkippedNotFatal() throws IOException
	{
		Path path = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		Files.write(path, "{\"id\":554,\"name\":\"Fire rune\",\"offer\":{\"id\":554,\"st\":\"BOUGHT\"}}\n"
			.getBytes(StandardCharsets.UTF_8));
		wal.append(path, entry("good", 555, "Water rune"));

		List<OfferHistoryWal.Entry> entries = wal.readAll(path);

		assertEquals(1, entries.size());
		assertEquals("good", entries.get(0).offer.uuid);
	}

	@Test
	public void clearRemovesTheFile() throws IOException
	{
		Path path = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		wal.append(path, entry("u1", 554, "Fire rune"));

		wal.clear(path);

		assertFalse(Files.exists(path));
	}

	@Test
	public void clearOnMissingFileDoesNotThrow() throws IOException
	{
		wal.clear(tmp.getRoot().toPath().resolve("does-not-exist.wal.jsonl"));
	}

	private static OfferHistoryWal.Entry entry(String uuid, int itemId, String itemName)
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = uuid;
		record.id = itemId;
		record.buy = true;
		record.state = "BUYING";
		return new OfferHistoryWal.Entry(itemId, itemName, record);
	}
}
