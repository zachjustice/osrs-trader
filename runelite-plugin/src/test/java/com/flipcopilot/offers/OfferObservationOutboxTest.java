package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;
import java.util.List;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/** Pins crash-tail recovery without hiding corruption in a completed JSONL record. */
public class OfferObservationOutboxTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	@Test
	public void incompleteFinalWriteIsDiscardedWhileTheDurablePrefixRemainsReplayable() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox();
		Path path = tmp.getRoot().toPath().resolve("outbox.jsonl");
		outbox.append(path, pending("durable-event"));
		Files.writeString(path, "{\"parent\":", StandardCharsets.UTF_8, StandardOpenOption.APPEND);

		List<OfferObservationOutbox.PendingEvent> recovered = outbox.readAll(path);

		assertEquals(1, recovered.size());
		assertEquals("durable-event", recovered.get(0).observation.eventId);
		assertTrue(Files.readString(path).endsWith("\n"));
		outbox.append(path, pending("later-event"));
		assertEquals(List.of("durable-event", "later-event"), outbox.readAll(path).stream()
			.map(event -> event.observation.eventId).collect(java.util.stream.Collectors.toList()));
	}

	@Test
	public void malformedCompletedLineStillBlocksTheQueue() throws Exception
	{
		OfferObservationOutbox outbox = new OfferObservationOutbox();
		Path path = tmp.getRoot().toPath().resolve("outbox.jsonl");
		outbox.append(path, pending("durable-event"));
		Files.writeString(path, "{\"parent\":}\n", StandardCharsets.UTF_8, StandardOpenOption.APPEND);

		try
		{
			outbox.readAll(path);
			fail("expected completed corruption to remain visible");
		}
		catch (IOException expected)
		{
			assertTrue(expected.getMessage().contains("invalid JSON"));
		}
		assertTrue(Files.readString(path).contains("{\"parent\":}\n"));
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
