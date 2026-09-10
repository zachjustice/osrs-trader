package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.api.FlipApiClient;
import com.google.gson.Gson;
import java.io.IOException;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.TimeUnit;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/** Pins durable acknowledgement semantics independently of OfferTracker's state machine. */
public class OfferPusherTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	private StubApiClient client;
	private OfferPusher pusher;

	@Before
	public void setUp()
	{
		client = new StubApiClient();
		pusher = new OfferPusher(client);
		pusher.outboxPath = tmp.getRoot().toPath().resolve("outbox.jsonl");
		pusher.deadLetterPath = tmp.getRoot().toPath().resolve("dead-letter.jsonl");
		pusher.clock = () -> 5_000L;
	}

	@Test
	public void nothingQueued_doesNotCallTheClient()
	{
		pusher.drainPending(Runnable::run);
		assertEquals(0, client.callCount);
	}

	@Test
	public void oneSharedBatchContainsObservationsAndParentsFromSeveralSlots() throws Exception
	{
		pusher.enqueue(pending("event-a", "offer-a", 0, 0));
		pusher.enqueue(pending("event-b", "offer-b", 0, 7));
		client.response = response("", List.of("event-a", "event-b"), Collections.emptyList());

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.callCount);
		assertEquals(2, client.lastBatch.observations.size());
		assertEquals(2, client.lastBatch.offers.size());
		assertEquals(0, pusher.pending().size());
	}

	@Test
	public void partialAcknowledgementRemovesOnlyNamedEventIds() throws Exception
	{
		pusher.enqueue(pending("event-a", "offer-a", 0, 0));
		pusher.enqueue(pending("event-b", "offer-b", 0, 1));
		client.response = response("", List.of("event-a"), Collections.emptyList());

		pusher.drainPending(Runnable::run);

		List<OfferObservationOutbox.PendingEvent> remaining = pusher.pending();
		assertEquals(1, remaining.size());
		assertEquals("event-b", remaining.get(0).observation.eventId);
	}

	@Test
	public void transportFailureLeavesDurableOutboxForRetryWithSameIds() throws Exception
	{
		pusher.enqueue(pending("stable-event", "offer-a", 4, 0));
		client.failure = new IOException("offline");

		pusher.drainPending(Runnable::run);
		assertEquals("stable-event", pusher.pending().get(0).observation.eventId);

		client.failure = null;
		client.response = response("", List.of("stable-event"), Collections.emptyList());
		OfferPusher restarted = new OfferPusher(client);
		restarted.outboxPath = pusher.outboxPath;
		restarted.deadLetterPath = pusher.deadLetterPath;
		restarted.drainPending(Runnable::run);

		assertEquals(0, restarted.pending().size());
		assertEquals("stable-event", client.lastBatch.observations.get(0).eventId);
	}

	@Test
	public void permanentRejectionIsDeadLetteredBeforeItStopsRetrying() throws Exception
	{
		pusher.enqueue(pending("bad-event", "offer-a", 0, 0));
		OfferObservation.RejectedEvent rejected = new OfferObservation.RejectedEvent();
		rejected.eventId = "bad-event";
		rejected.reason = "invalid cumulative quantity";
		client.response = response("", Collections.emptyList(), List.of(rejected));

		pusher.drainPending(Runnable::run);

		assertEquals(0, pusher.pending().size());
		assertTrue(Files.exists(pusher.deadLetterPath));
		String deadLetter = Files.readString(pusher.deadLetterPath);
		assertTrue(deadLetter.contains("bad-event"));
		assertTrue(deadLetter.contains("invalid cumulative quantity"));
		pusher.drainPending(Runnable::run);
		assertEquals(1, client.callCount);
	}

	@Test
	public void responseFailureNeverDeadLettersAnEvent() throws Exception
	{
		pusher.enqueue(pending("event-a", "offer-a", 0, 0));
		client.failure = new IOException("unreadable acknowledgement");

		pusher.drainPending(Runnable::run);

		assertEquals(1, pusher.pending().size());
		assertFalse(Files.exists(pusher.deadLetterPath));
	}

	@Test
	public void eventAppendedWhileBatchIsInFlightWaitsForNextBatch() throws Exception
	{
		pusher.enqueue(pending("event-a", "offer-a", 0, 0));
		client.defer = true;
		pusher.drainPending(Runnable::run);
		pusher.enqueue(pending("event-b", "offer-b", 0, 1));
		pusher.drainPending(Runnable::run);
		assertEquals(1, client.callCount);

		client.fire(response(client.lastBatch.batchId, List.of("event-a"), Collections.emptyList()));
		client.defer = false;
		client.response = response("", List.of("event-b"), Collections.emptyList());
		pusher.drainPending(Runnable::run);

		assertEquals(2, client.callCount);
		assertEquals(1, client.lastBatch.observations.size());
		assertEquals("event-b", client.lastBatch.observations.get(0).eventId);
	}

	@Test
	public void failureMetricsIncludeEventsAppendedWhileTheRequestWasInFlight() throws Exception
	{
		pusher.enqueue(pending("event-a", "offer-a", 0, 0));
		client.defer = true;
		pusher.drainPending(Runnable::run);
		pusher.enqueue(pending("event-b", "offer-b", 0, 1));

		client.fireFailure(new IOException("offline"));

		assertEquals(2, pusher.lastMetrics.remainingOutboxCount);
	}

	@Test
	public void batchMetricsDoNotChangePayload() throws Exception
	{
		pusher.enqueue(pending("event-a", "offer-a", 0, 0));
		client.response = response("", List.of("event-a"), Collections.emptyList());

		pusher.drainPending(Runnable::run);

		assertEquals(1, pusher.lastMetrics.observationCount);
		assertEquals(1, pusher.lastMetrics.offerCount);
		assertEquals(0, pusher.lastMetrics.remainingOutboxCount);
		assertEquals(client.lastPayload.getBytes(java.nio.charset.StandardCharsets.UTF_8).length,
			pusher.lastMetrics.encodedBytes);
		assertTrue(client.lastPayload.contains("\"observations\""));
		assertTrue(client.lastPayload.contains("\"offers\""));
		assertEquals("event-a", client.lastBatch.observations.get(0).eventId);
	}

	@Test
	public void requestSizeBoundCarriesExcessEventsIntoLaterBatch() throws Exception
	{
		OfferObservationOutbox.PendingEvent first = pending("event-a", "offer-a", 0, 0);
		OfferObservationOutbox.PendingEvent second = pending("event-b", "offer-b", 0, 1);
		first.parent.itemName = "x".repeat(600_000);
		second.parent.itemName = "y".repeat(600_000);
		pusher.enqueue(first);
		pusher.enqueue(second);
		client.response = response("", List.of("event-a"), Collections.emptyList());

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.lastBatch.observations.size());
		assertTrue(pusher.lastMetrics.encodedBytes <= OfferPusher.MAX_BATCH_BYTES);
		assertEquals("excess remains durable for the next shared batch", 1, pusher.pending().size());
	}

	@Test
	public void oversizedHeadIsDeadLetteredAndDoesNotStallFollowingEvents() throws Exception
	{
		OfferObservationOutbox.PendingEvent oversized = pending("oversized-event", "offer-a", 0, 0);
		oversized.parent.itemName = "x".repeat(OfferPusher.MAX_BATCH_BYTES + 1);
		pusher.enqueue(oversized);
		pusher.enqueue(pending("normal-event", "offer-b", 0, 1));
		client.response = response("", List.of("normal-event"), Collections.emptyList());

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.callCount);
		assertEquals("normal-event", client.lastBatch.observations.get(0).eventId);
		assertTrue(client.lastPayload.getBytes(java.nio.charset.StandardCharsets.UTF_8).length
			<= OfferPusher.MAX_BATCH_BYTES);
		assertEquals(0, pusher.pending().size());
		String deadLetter = Files.readString(pusher.deadLetterPath);
		assertTrue(deadLetter.contains("oversized-event"));
		assertTrue(deadLetter.contains("local " + OfferPusher.MAX_BATCH_BYTES + "-byte batch limit"));
	}

	@Test
	public void shutdownFailureLeavesBatchInOutbox() throws Exception
	{
		pusher.enqueue(pending("event-a", "offer-a", 0, 0));
		client.failure = new IOException("offline");

		pusher.flushAndAwait(Runnable::run, 1, TimeUnit.SECONDS);

		assertEquals(1, client.callCount);
		assertEquals(1, pusher.pending().size());
	}

	private static OfferObservationOutbox.PendingEvent pending(String eventId, String offerUuid, long seq, int slot)
	{
		OfferObservation.ParentOffer parent = new OfferObservation.ParentOffer();
		parent.uuid = offerUuid;
		parent.itemId = 554 + slot;
		parent.itemName = "Rune";
		parent.buy = true;
		parent.price = 5;
		parent.qtyFilled = 1;
		parent.qtyTotal = 10;
		parent.slot = slot;
		parent.state = "BUYING";

		OfferObservation.Event event = new OfferObservation.Event();
		event.eventId = eventId;
		event.offerUuid = offerUuid;
		event.offerSeq = seq;
		event.observedAtMs = 1_000 + seq;
		event.qtyFilled = 1;
		event.spent = 5L;
		event.state = "BUYING";
		event.kind = "fill_change";
		return new OfferObservationOutbox.PendingEvent(parent, event);
	}

	private static OfferObservation.BatchResponse response(String batchId, List<String> acknowledged,
		List<OfferObservation.RejectedEvent> rejected)
	{
		OfferObservation.BatchResponse response = new OfferObservation.BatchResponse();
		response.batchId = batchId;
		response.acknowledgedEventIds = new ArrayList<>(acknowledged);
		response.rejectedEvents = new ArrayList<>(rejected);
		return response;
	}

	private static class StubApiClient extends FlipApiClient
	{
		int callCount;
		OfferObservation.Batch lastBatch;
		String lastPayload;
		OfferObservation.BatchResponse response;
		IOException failure;
		boolean defer;
		PushOfferObservationsCallback pendingCallback;

		StubApiClient()
		{
			super(null, null, null);
		}

		@Override
		public void pushOfferObservations(OfferObservation.Batch batch, PushOfferObservationsCallback callback)
		{
			callCount++;
			lastBatch = batch;
			lastPayload = new Gson().toJson(batch);
			if (defer)
			{
				pendingCallback = callback;
				return;
			}
			if (failure != null)
			{
				callback.onFailure(failure);
				return;
			}
			OfferObservation.BatchResponse result = response;
			result.batchId = batch.batchId;
			callback.onSuccess(result);
		}

		void fire(OfferObservation.BatchResponse result)
		{
			pendingCallback.onSuccess(result);
		}

		void fireFailure(IOException error)
		{
			pendingCallback.onFailure(error);
		}
	}
}
