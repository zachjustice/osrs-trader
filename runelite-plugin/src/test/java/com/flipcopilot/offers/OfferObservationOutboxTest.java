package com.flipcopilot.offers;

import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.StandardOpenOption;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import net.runelite.client.util.Filepath;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/** Pins crash-tail recovery without hiding corruption in a completed JSONL record. */
public class OfferObservationOutboxTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	@Test
	public void unsupportedWindowsDirectorySyncDoesNotFailAnOutboxWrite() throws Exception
	{
		Filepath directory = Filepath.Unchecked.getRooted(tmp.getRoot().toPath());
		OfferObservationOutbox.forceDirectory(directory, true, path ->
		{
			throw new IOException("directory channels are unsupported");
		});
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath path = directory.joinSegment("outbox.jsonl");
		outbox.append(path, pending("after-directory-sync"));
		assertEquals("after-directory-sync", outbox.readAll(path).get(0).observation.eventId);
	}

	@Test
	public void directorySyncFailureStillSurfacesOnSupportedPlatforms() throws Exception
	{
		try
		{
			OfferObservationOutbox.forceDirectory(Filepath.Unchecked.getRooted(tmp.getRoot().toPath()), false, path ->
			{
				throw new IOException("disk failure");
			});
			fail("directory sync failure should remain visible");
		}
		catch (IOException expected)
		{
			assertEquals("disk failure", expected.getMessage());
		}
	}

	@Test
	public void incompleteFinalWriteIsDiscardedWhileTheDurablePrefixRemainsReplayable() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath path = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("outbox.jsonl");
		outbox.append(path, pending("durable-event"));
		Files.writeString(Filepath.Unchecked.getPath(path), "{\"parent\":", StandardCharsets.UTF_8, StandardOpenOption.APPEND);

		List<OfferObservationOutbox.PendingEvent> recovered = outbox.readAll(path);

		assertEquals(1, recovered.size());
		assertEquals("durable-event", recovered.get(0).observation.eventId);
		assertTrue(Files.readString(Filepath.Unchecked.getPath(path)).endsWith("\n"));
		outbox.append(path, pending("later-event"));
		assertEquals(List.of("durable-event", "later-event"), outbox.readAll(path).stream()
			.map(event -> event.observation.eventId).collect(java.util.stream.Collectors.toList()));
	}

	@Test
	public void partitionedEnvelopeSurvivesIncompleteAppendWithItsOwnershipStamp() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath path = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("partition").joinSegment("outbox.jsonl");
		OfferObservationOutbox.PendingEvent first = pending("owned-event");
		first.formatVersion = 1;
		first.origin = "https://example.com";
		first.userId = "account-a";
		first.characterBinding = "local-character-hash";
		outbox.append(path, first);
		Files.writeString(Filepath.Unchecked.getPath(path), "{\"format_version\":1,\"parent\":", StandardCharsets.UTF_8, StandardOpenOption.APPEND);

		OfferObservationOutbox.PendingEvent recovered = new OfferObservationOutbox(GSON).readAll(path).get(0);
		assertEquals(1, recovered.formatVersion.intValue());
		assertEquals("https://example.com", recovered.origin);
		assertEquals("account-a", recovered.userId);
		assertEquals("local-character-hash", recovered.characterBinding);
		assertEquals("owned-event", recovered.observation.eventId);
		assertTrue(Files.readString(Filepath.Unchecked.getPath(path)).endsWith("\n"));
	}

	@Test
	public void completedPartitionedLineWithMissingOwnershipStampBlocksRecovery() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath path = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("outbox.jsonl");
		OfferObservationOutbox.PendingEvent incomplete = pending("incomplete-ownership");
		incomplete.formatVersion = 1;
		incomplete.origin = "https://example.com";
		incomplete.userId = "account-a";
		outbox.append(path, incomplete);
		try
		{
			outbox.readAll(path);
			fail("a completed line must not be accepted without its character binding");
		}
		catch (IOException expected)
		{
			assertTrue(expected.getMessage().contains("partition"));
		}
	}

	@Test
	public void malformedCompletedLineStillBlocksTheQueue() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath path = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("outbox.jsonl");
		outbox.append(path, pending("durable-event"));
		Files.writeString(Filepath.Unchecked.getPath(path), "{\"parent\":}\n", StandardCharsets.UTF_8, StandardOpenOption.APPEND);

		try
		{
			outbox.readAll(path);
			fail("expected completed corruption to remain visible");
		}
		catch (IOException expected)
		{
			assertTrue(expected.getMessage().contains("invalid JSON"));
		}
		assertTrue(Files.readString(Filepath.Unchecked.getPath(path)).contains("{\"parent\":}\n"));
	}

	@Test
	public void queuedEventKeepsParentOriginAndSequenceThroughRestartAndSiblingRemoval() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath path = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("outbox.jsonl");
		OfferObservationOutbox.PendingEvent kept = pending("kept-event");
		kept.parent.origin = "adopted";
		kept.observation.offerSeq = 9;
		outbox.append(path, pending("acknowledged-event"));
		outbox.append(path, kept);

		outbox.remove(path, java.util.Set.of("acknowledged-event"));
		OfferObservationOutbox.PendingEvent reloaded = new OfferObservationOutbox(GSON).readAll(path).get(0);

		assertEquals("kept-event", reloaded.observation.eventId);
		assertEquals("adopted", reloaded.parent.origin);
		assertEquals(9, reloaded.observation.offerSeq);
	}

	@Test
	public void departedObservationWithoutQtyFilledRoundTrips() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath path = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("outbox.jsonl");
		OfferObservationOutbox.PendingEvent departed = pending("departed-event");
		departed.observation.kind = OfferObservation.KIND_DEPARTED;
		departed.observation.qtyFilled = null;
		outbox.append(path, departed);

		OfferObservationOutbox.PendingEvent reloaded = outbox.readAll(path).get(0);

		assertEquals("departed", reloaded.observation.kind);
		assertEquals(null, reloaded.observation.qtyFilled);
		String observationJson = Files.readString(Filepath.Unchecked.getPath(path)).substring(Files.readString(Filepath.Unchecked.getPath(path)).indexOf("\"observation\""));
		assertTrue(!observationJson.contains("qty_filled"));
	}

	@Test
	public void lineQueuedBeforeParentOriginsExistKeepsNoOrigin() throws Exception
	{
		Filepath path = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("outbox.jsonl");
		String legacy = "{\"parent\":{\"uuid\":\"offer-a\",\"item_id\":554,\"item_name\":\"Fire rune\","
			+ "\"buy\":true,\"price\":5,\"qty_total\":10,\"state\":\"BUYING\"},"
			+ "\"observation\":{\"event_id\":\"old\",\"offer_uuid\":\"offer-a\",\"offer_seq\":0,"
			+ "\"observed_at_ms\":1000,\"qty_filled\":0,\"state\":\"BUYING\",\"kind\":\"posted\"}}\n";
		Files.writeString(Filepath.Unchecked.getPath(path), legacy, StandardCharsets.UTF_8);
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);

		OfferObservationOutbox.PendingEvent loaded = outbox.readAll(path).get(0);
		outbox.remove(path, java.util.Set.of("unrelated"));
		outbox.append(path, pending("later"));

		assertEquals(null, loaded.parent.origin);
		// Filtering rewrites the file, but the legacy event must come back unrelabelled.
		OfferObservationOutbox.PendingEvent reloaded = outbox.readAll(path).get(0);
		assertEquals("old", reloaded.observation.eventId);
		assertEquals(null, reloaded.parent.origin);
		assertEquals(2, outbox.readAll(path).size());
	}

	@Test
	public void unresolvedAndDeadLetterListsAreWrittenWhileTheRecorderHoldsThePartitionLock() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Filepath deadLetter = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("partition").joinSegment("dead-letter.jsonl");
		Filepath unresolved = deadLetter.getParent().joinSegment("unresolved.jsonl");
		int count = 500;
		List<OfferObservationOutbox.DeadLetter> letters = new ArrayList<>();
		List<OfferObservationOutbox.UnresolvedRecord> records = new ArrayList<>();
		for (int i = 0; i < count; i++)
		{
			letters.add(new OfferObservationOutbox.DeadLetter(pending("rejected-" + i), "sequence_reused", 2_000));
			records.add(new OfferObservationOutbox.UnresolvedRecord(pending("unresolved-" + i), "unknown_offer", 2_000));
		}

		ExecutorService delivery = Executors.newSingleThreadExecutor();
		try
		{
			try (OfferObservationOutbox.PartitionLock held = OfferObservationOutbox.lock(deadLetter.getParent()))
			{
				Future<?> written = delivery.submit(() -> {
					outbox.appendDeadLetters(deadLetter, letters);
					outbox.appendUnresolved(unresolved, records);
					return null;
				});
				written.get(10, TimeUnit.SECONDS);
			}
		}
		finally
		{
			delivery.shutdownNow();
		}

		assertEquals(count, Files.readAllLines(Filepath.Unchecked.getPath(deadLetter), StandardCharsets.UTF_8).size());
		assertEquals(count, Files.readAllLines(Filepath.Unchecked.getPath(unresolved), StandardCharsets.UTF_8).size());
		assertEquals(count, outbox.unresolvedEventIds(unresolved).size());
	}

	private static OfferObservationOutbox.PendingEvent pending(String eventID)
	{
		OfferObservation.ParentOffer parent = new OfferObservation.ParentOffer();
		parent.uuid = "offer-a";
		parent.itemId = 554;
		parent.itemName = "Fire rune";
		parent.buy = true;
		parent.price = 5;
		parent.qtyTotal = 10;
		parent.state = "BUYING";

		OfferObservation.Event event = new OfferObservation.Event();
		event.eventId = eventID;
		event.offerUuid = parent.uuid;
		event.offerSeq = 0;
		event.observedAtMs = 1_000;
		event.state = "BUYING";
		event.kind = "posted";
		return new OfferObservationOutbox.PendingEvent(parent, event);
	}
}
