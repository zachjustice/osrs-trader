package com.qualityflippingalgorithm.offers;

import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import com.google.gson.JsonArray;
import com.google.gson.JsonObject;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import org.junit.Test;

/**
 * The batch builder at the server's real limits: 1 MiB, 1,000 Parents and
 * 5,000 Observations. A batch is a prefix of the queue, every observation's
 * Parent rides with it, and nothing queued is rewritten on the way out.
 */
public class EvidenceBatchTest
{
	@Test
	public void aThousandAndFirstParentWaitsForTheNextBatch()
	{
		List<OfferObservationOutbox.PendingEvent> pending = new ArrayList<>();
		for (int i = 0; i < 1_001; i++)
		{
			pending.add(event("offer-" + i, 0, "x"));
		}

		EvidenceBatch built = EvidenceBatch.build(GSON, pending, EvidenceDelivery.Limits.SERVER, "batch-1", 5_000);

		assertFalse(built.oversizedHead());
		assertEquals(1_000, built.batch().offers.size());
		assertEquals(1_000, built.batch().observations.size());
		assertEquals(pending.subList(0, 1_000), built.events());
	}

	@Test
	public void aFiveThousandAndFirstObservationWaitsForTheNextBatch()
	{
		List<OfferObservationOutbox.PendingEvent> pending = new ArrayList<>();
		for (int i = 0; i < 5_001; i++)
		{
			pending.add(event("offer-" + (i % 7), i / 7, "x"));
		}

		EvidenceBatch built = EvidenceBatch.build(GSON, pending, EvidenceDelivery.Limits.SERVER, "batch-1", 5_000);

		assertEquals(5_000, built.batch().observations.size());
		assertEquals(7, built.batch().offers.size());
		assertEquals(pending.subList(0, 5_000), built.events());
	}

	@Test
	public void aBatchStaysWithinOneMebibyteAndReportsItsExactSize()
	{
		List<OfferObservationOutbox.PendingEvent> pending = new ArrayList<>();
		String name = "n".repeat(2_000);
		for (int i = 0; i < 600; i++)
		{
			pending.add(event("offer-" + i, 0, name));
		}

		EvidenceBatch built = EvidenceBatch.build(GSON, pending, EvidenceDelivery.Limits.SERVER, "batch-1", 5_000);

		int exact = GSON.toJson(built.batch()).getBytes(StandardCharsets.UTF_8).length;
		assertEquals(exact, built.bytes());
		assertTrue(exact <= 1 << 20);
		assertTrue("the batch is not cut early", built.events().size() < pending.size());
		List<OfferObservationOutbox.PendingEvent> oneMore = new ArrayList<>(built.events());
		oneMore.add(pending.get(built.events().size()));
		EvidenceBatch bigger = EvidenceBatch.build(GSON, oneMore, new EvidenceDelivery.Limits(Integer.MAX_VALUE, 1_000, 5_000),
			"batch-1", 5_000);
		assertTrue(bigger.bytes() > 1 << 20);
	}

	@Test
	public void everyObservationTravelsWithItsLatestRecordedParentUnchanged()
	{
		List<OfferObservationOutbox.PendingEvent> pending = List.of(
			event("offer-a", 0, "a"), event("offer-b", 0, "b"), event("offer-a", 1, "a"), event("offer-a", 2, "a"));
		List<String> before = new ArrayList<>();
		for (OfferObservationOutbox.PendingEvent event : pending)
		{
			before.add(GSON.toJson(event));
		}

		EvidenceBatch built = EvidenceBatch.build(GSON, pending, EvidenceDelivery.Limits.SERVER, "batch-1", 5_000);

		String text = GSON.toJson(built.batch());
		String offersText = "\"offers\":[" + GSON.toJson(pending.get(3).parent) + "," + GSON.toJson(pending.get(1).parent) + "]";
		assertTrue(text, text.contains(offersText));
		StringBuilder observationsText = new StringBuilder("\"observations\":[");
		for (int i = 0; i < pending.size(); i++)
		{
			observationsText.append(i == 0 ? "" : ",").append(GSON.toJson(pending.get(i).observation));
		}
		assertTrue(text, text.contains(observationsText.append("]")));
		JsonObject wire = GSON.fromJson(text, JsonObject.class);
		assertEquals("batch-1", wire.get("batch_id").getAsString());
		assertEquals(5_000, wire.get("sent_at_ms").getAsLong());
		JsonArray offers = wire.getAsJsonArray("offers");
		assertEquals(2, offers.size());
		JsonArray observations = wire.getAsJsonArray("observations");
		Set<String> parents = new HashSet<>();
		offers.forEach(offer -> parents.add(offer.getAsJsonObject().get("uuid").getAsString()));
		for (int i = 0; i < pending.size(); i++)
		{
			assertTrue(parents.contains(observations.get(i).getAsJsonObject().get("offer_uuid").getAsString()));
		}
		for (int i = 0; i < pending.size(); i++)
		{
			assertEquals("the queued event is not rewritten", before.get(i), GSON.toJson(pending.get(i)));
		}
	}

	@Test
	public void aHeadTooLargeToSendAloneIsReportedOnItsOwn()
	{
		List<OfferObservationOutbox.PendingEvent> pending = List.of(
			event("offer-a", 0, "a".repeat(1 << 20)), event("offer-b", 0, "b"));

		EvidenceBatch built = EvidenceBatch.build(GSON, pending, EvidenceDelivery.Limits.SERVER, "batch-1", 5_000);

		assertTrue(built.oversizedHead());
		assertEquals(List.of(pending.get(0)), built.events());
		assertTrue(built.bytes() > 1 << 20);
	}

	@Test
	public void aHeadThatFitsAloneIsNeverReportedOversized()
	{
		Gson transport = GSON.newBuilder().disableHtmlEscaping().create();
		List<OfferObservationOutbox.PendingEvent> pending = List.of(event("offer-a", 0, "A & B"));
		OfferObservation.Batch body = new OfferObservation.Batch();
		body.batchId = "batch-1";
		body.sentAtMs = 5_000;
		body.offers.add(pending.get(0).parent);
		body.observations.add(pending.get(0).observation);
		int bytes = transport.toJson(body).getBytes(StandardCharsets.UTF_8).length;

		EvidenceBatch tight = EvidenceBatch.build(transport, pending, new EvidenceDelivery.Limits(bytes, 1, 1),
			"batch-1", 5_000);

		assertFalse(tight.oversizedHead());
		assertEquals(1, tight.events().size());
	}

	static OfferObservationOutbox.PendingEvent event(String uuid, long seq, String itemName)
	{
		OfferObservation.ParentOffer parent = new OfferObservation.ParentOffer();
		parent.uuid = uuid;
		parent.origin = OfferObservation.ORIGIN_POSTED;
		parent.itemId = 554;
		parent.itemName = itemName;
		parent.buy = true;
		parent.price = 5;
		parent.qtyFilled = (int) seq;
		parent.qtyTotal = 100;
		parent.slot = 0;
		parent.state = "BUYING";
		parent.postedAtMs = 1_000L;
		parent.spent = seq * 5;
		OfferObservation.Event observation = new OfferObservation.Event();
		observation.eventId = uuid + "-event-" + seq;
		observation.offerUuid = uuid;
		observation.offerSeq = seq;
		observation.observedAtMs = 1_000 + seq;
		observation.kind = seq == 0 ? "posted" : "fill_change";
		observation.qtyFilled = (int) seq;
		observation.spent = seq * 5;
		observation.state = "BUYING";
		OfferObservationOutbox.PendingEvent event = new OfferObservationOutbox.PendingEvent(parent, observation);
		event.formatVersion = 1;
		event.origin = "https://example.com";
		event.userId = "account-a";
		event.characterBinding = "character";
		return event;
	}
}
