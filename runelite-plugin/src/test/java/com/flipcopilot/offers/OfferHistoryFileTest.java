package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Verifies OfferHistoryFile's JSON round-trips into the exact
 * trades[]/h.sO[] shape internal/tradelog/offers's Go parser expects
 * (abbreviated keys b/p/sp/t/cQIT/tQIT/s/st/tradeStartedAt), and that writes
 * are readable back losslessly. No live RuneLite client needed.
 */
public class OfferHistoryFileTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	@Test
	public void loadMissingFileReturnsEmptyModel()
	{
		OfferHistoryFile file = new OfferHistoryFile();
		Path path = tmp.getRoot().toPath().resolve("does-not-exist.json");

		OfferHistoryFile.PluginJson model = file.load(path);

		assertTrue(model.trades.isEmpty());
	}

	@Test
	public void loadCorruptFileQuarantinesItInsteadOfDiscarding() throws IOException
	{
		OfferHistoryFile file = new OfferHistoryFile();
		Path path = tmp.getRoot().toPath().resolve("trades.json");
		String garbage = "{not valid json";
		Files.write(path, garbage.getBytes(StandardCharsets.UTF_8));

		OfferHistoryFile.PluginJson model = file.load(path);

		assertTrue("corrupt file should degrade to an empty model, not crash",
			model.trades.isEmpty());
		assertTrue("corrupt file must not be left in place to be silently overwritten",
			Files.notExists(path));

		Path quarantined = findQuarantinedFile();
		assertEquals(garbage, new String(Files.readAllBytes(quarantined), StandardCharsets.UTF_8));
	}

	@Test
	public void loadFileWithNullOffersListQuarantinesItInsteadOfCrashing() throws IOException
	{
		// Syntactically valid JSON -- Gson parses "sO":null without error --
		// but structurally broken: PluginJson#upsert assumes h.offers is a
		// (possibly empty) list, never null, and would NPE on it later.
		OfferHistoryFile file = new OfferHistoryFile();
		Path path = tmp.getRoot().toPath().resolve("trades.json");
		String json = "{\"trades\":[{\"id\":554,\"name\":\"Fire rune\",\"h\":{\"sO\":null}}]}";
		Files.write(path, json.getBytes(StandardCharsets.UTF_8));

		OfferHistoryFile.PluginJson model = file.load(path);

		assertTrue("structurally invalid file should degrade to an empty model, not crash",
			model.trades.isEmpty());
		assertTrue("structurally invalid file must be quarantined, not left in place",
			Files.notExists(path));
		findQuarantinedFile();

		// Confirms the empty model is actually safe to keep using afterward.
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = "new-uuid";
		record.id = 554;
		model.upsert(554, "Fire rune", record);
		assertEquals(1, model.trades.get(0).h.offers.size());
	}

	@Test
	public void loadFileWithOfferMissingUuidQuarantinesItInsteadOfCrashing() throws IOException
	{
		// A stored offer with no uuid can't be matched by PluginJson#upsert's
		// equality check (offers.get(i).uuid.equals(...)) without NPEing.
		OfferHistoryFile file = new OfferHistoryFile();
		Path path = tmp.getRoot().toPath().resolve("trades.json");
		String json = "{\"trades\":[{\"id\":554,\"h\":{\"sO\":[{\"id\":554,\"st\":\"BOUGHT\"}]}}]}";
		Files.write(path, json.getBytes(StandardCharsets.UTF_8));

		OfferHistoryFile.PluginJson model = file.load(path);

		assertTrue(model.trades.isEmpty());
		assertTrue(Files.notExists(path));
		findQuarantinedFile();
	}

	private Path findQuarantinedFile() throws IOException
	{
		try (java.util.stream.Stream<Path> files = Files.list(tmp.getRoot().toPath()))
		{
			return files
				.filter(p -> p.getFileName().toString().contains(".corrupt-"))
				.findFirst()
				.orElseThrow(() -> new AssertionError("expected a quarantined *.corrupt-* file"));
		}
	}

	@Test
	public void writeThenLoadRoundTripsOfferFields() throws IOException
	{
		OfferHistoryFile file = new OfferHistoryFile();
		Path path = tmp.getRoot().toPath().resolve("trades.json");

		OfferHistoryFile.PluginJson model = new OfferHistoryFile.PluginJson();
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = "abc-123";
		record.id = 554;
		record.buy = true;
		record.price = 5;
		record.spent = 3;
		record.qtyFilled = 100;
		record.qtyTotal = 1000;
		record.slot = 0;
		record.state = "BUYING";
		record.tradeStartedAt = 1000L;
		model.upsert(554, "Fire rune", record);

		file.write(path, model);

		String raw = new String(Files.readAllBytes(path), StandardCharsets.UTF_8);
		assertTrue("expected abbreviated key \"b\" in JSON: " + raw, raw.contains("\"b\":"));
		assertTrue("expected abbreviated key \"cQIT\" in JSON: " + raw, raw.contains("\"cQIT\":"));
		assertTrue("expected abbreviated key \"sO\" in JSON: " + raw, raw.contains("\"sO\":"));
		assertTrue("expected abbreviated key \"sp\" in JSON: " + raw, raw.contains("\"sp\":"));

		OfferHistoryFile.PluginJson reloaded = file.load(path);
		assertEquals(1, reloaded.trades.size());
		assertEquals(554, reloaded.trades.get(0).id);
		assertEquals("Fire rune", reloaded.trades.get(0).name);
		OfferHistoryFile.OfferRecord reloadedRecord = reloaded.trades.get(0).h.offers.get(0);
		assertEquals("abc-123", reloadedRecord.uuid);
		assertEquals(true, reloadedRecord.buy);
		assertEquals(5, reloadedRecord.price);
		assertEquals(3, reloadedRecord.spent);
		assertEquals(100, reloadedRecord.qtyFilled);
		assertEquals(1000, reloadedRecord.qtyTotal);
		assertEquals("BUYING", reloadedRecord.state);
		assertEquals(Long.valueOf(1000L), reloadedRecord.tradeStartedAt);
		assertNull(reloadedRecord.completedAtMs);
	}

	@Test
	public void loadFileWithNoSpentKeyDefaultsToZero() throws IOException
	{
		// Pins backward compatibility: a trades.json written by a plugin
		// build before "sp" existed has no such key at all. Gson must not
		// fail to parse it, and the field should read as the Java default
		// (0) -- it's the Go-side parser (internal/tradelog/offers), not
		// this file, that is responsible for distinguishing "no sp key" from
		// "sp is genuinely 0".
		OfferHistoryFile file = new OfferHistoryFile();
		Path path = tmp.getRoot().toPath().resolve("trades.json");
		String withoutSpent = "{\"trades\":[{\"id\":554,\"name\":\"Fire rune\",\"h\":{\"sO\":["
			+ "{\"uuid\":\"abc-123\",\"id\":554,\"b\":true,\"p\":5,\"cQIT\":100,\"tQIT\":1000,\"s\":0,\"st\":\"BUYING\",\"tradeStartedAt\":1000}"
			+ "]}}]}";
		Files.write(path, withoutSpent.getBytes(StandardCharsets.UTF_8));

		OfferHistoryFile.PluginJson model = file.load(path);

		assertEquals(1, model.trades.size());
		OfferHistoryFile.OfferRecord record = model.trades.get(0).h.offers.get(0);
		assertEquals("abc-123", record.uuid);
		assertEquals(0, record.spent);
	}

	@Test
	public void upsertReplacesExistingRecordByUuidInsteadOfDuplicating()
	{
		OfferHistoryFile.PluginJson model = new OfferHistoryFile.PluginJson();

		OfferHistoryFile.OfferRecord posted = new OfferHistoryFile.OfferRecord();
		posted.uuid = "same-uuid";
		posted.id = 554;
		posted.state = "BUYING";
		model.upsert(554, "Fire rune", posted);

		OfferHistoryFile.OfferRecord completed = new OfferHistoryFile.OfferRecord();
		completed.uuid = "same-uuid";
		completed.id = 554;
		completed.state = "BOUGHT";
		completed.completedAtMs = 2000L;
		model.upsert(554, "Fire rune", completed);

		assertEquals(1, model.trades.size());
		assertEquals(1, model.trades.get(0).h.offers.size());
		assertEquals("BOUGHT", model.trades.get(0).h.offers.get(0).state);
	}

	@Test
	public void upsertGroupsDifferentItemsIntoSeparateTradeEntries()
	{
		OfferHistoryFile.PluginJson model = new OfferHistoryFile.PluginJson();

		OfferHistoryFile.OfferRecord fireRune = new OfferHistoryFile.OfferRecord();
		fireRune.uuid = "uuid-1";
		fireRune.id = 554;
		model.upsert(554, "Fire rune", fireRune);

		OfferHistoryFile.OfferRecord waterRune = new OfferHistoryFile.OfferRecord();
		waterRune.uuid = "uuid-2";
		waterRune.id = 555;
		model.upsert(555, "Water rune", waterRune);

		assertEquals(2, model.trades.size());
	}
}
