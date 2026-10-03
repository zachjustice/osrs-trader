package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.PluginCredential;
import com.flipcopilot.api.TransportException;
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

	// -- Authenticated transport ----------------------------------------------

	private static PluginCredential credential(String device)
	{
		return new PluginCredential("https://flip.example", "token", device);
	}

	private static OfferObservationOutbox.PendingEvent originated(String eventId, String offerUuid, long seq, int slot,
		String origin)
	{
		OfferObservationOutbox.PendingEvent event = pending(eventId, offerUuid, seq, slot);
		event.parent.origin = origin;
		return event;
	}

	private static OfferObservation.UnresolvedEvent unresolved(String eventId, String reason)
	{
		OfferObservation.UnresolvedEvent event = new OfferObservation.UnresolvedEvent();
		event.eventId = eventId;
		event.reason = reason;
		return event;
	}

	@Test
	public void authenticatedTransportSendsTheQueuedEventExactlyAsRecorded() throws Exception
	{
		pusher.useAuthenticatedTransport(credential("device-1"));
		pusher.enqueue(recorded(originated("event-a", "offer-a", 7, 3, "adopted")));
		String queued = Files.readString(pusher.outboxPath);
		client.response = response("", List.of("event-a"), Collections.emptyList());
		client.response.unresolvedEvents = new ArrayList<>();

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.authenticatedCalls);
		assertEquals(0, client.callCount);
		assertEquals("device-1", client.lastCredential.linkedDeviceId());
		OfferObservation.Event sent = client.lastBatch.observations.get(0);
		assertEquals("event-a", sent.eventId);
		assertEquals(7, sent.offerSeq);
		assertEquals("adopted", client.lastBatch.offers.get(0).origin);
		assertTrue(queued.contains("\"linked_device_id\":\"device-1\""));
		assertTrue(queued.contains("\"origin\":\"adopted\""));
		assertEquals(0, pusher.pending().size());
	}

	@Test
	public void authenticatedTransportLeavesOtherDevicesLegacyAndOriginlessEventsQueuedUntouched() throws Exception
	{
		// Queued under the loopback workflow: no Linked device, no origin.
		pusher.enqueue(pending("legacy", "offer-legacy", 0, 0));
		pusher.useAuthenticatedTransport(credential("device-2"));
		pusher.enqueue(recorded(originated("mine", "offer-mine", 0, 1, "posted")));
		// Recorded by a different Linked device.
		OfferObservationOutbox.PendingEvent foreign = originated("foreign", "offer-foreign", 0, 2, "posted");
		foreign.linkedDeviceId = "device-1";
		pusher.enqueue(foreign);
		// Stamped with this device but with no origin to send.
		OfferObservationOutbox.PendingEvent originless = pending("originless", "offer-originless", 0, 3);
		originless.linkedDeviceId = "device-2";
		pusher.enqueue(originless);
		client.response = response("", List.of("mine"), Collections.emptyList());
		client.response.unresolvedEvents = new ArrayList<>();

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.lastBatch.observations.size());
		assertEquals("mine", client.lastBatch.observations.get(0).eventId);
		List<OfferObservationOutbox.PendingEvent> remaining = pusher.pending();
		assertEquals(List.of("legacy", "foreign", "originless"),
			remaining.stream().map(event -> event.observation.eventId).collect(java.util.stream.Collectors.toList()));
		assertEquals(null, remaining.get(0).linkedDeviceId);
		assertEquals(null, remaining.get(0).parent.origin);
		assertEquals("device-1", remaining.get(1).linkedDeviceId);
		assertFalse(Files.exists(pusher.deadLetterPath));
	}

	@Test
	public void enqueueNeverStampsAnEventWithTheDeviceThatLoggedInSinceItWasBuilt() throws Exception
	{
		// Built under the loopback workflow, first append failed, retried after login.
		OfferObservationOutbox.PendingEvent recordedBeforeLogin = recorded(originated("event-a", "offer-a", 0, 0, "posted"));
		pusher.useAuthenticatedTransport(credential("device-1"));

		pusher.enqueue(recordedBeforeLogin);

		assertEquals(null, recordedBeforeLogin.linkedDeviceId);
		assertEquals(null, pusher.pending().get(0).linkedDeviceId);
	}

	@Test
	public void authenticatedTransportWithNothingDeliverableDoesNotCallAnyTransport() throws Exception
	{
		pusher.enqueue(pending("legacy", "offer-legacy", 0, 0));
		pusher.useAuthenticatedTransport(credential("device-1"));

		pusher.drainPending(Runnable::run);

		assertEquals(0, client.callCount);
		assertEquals(0, client.authenticatedCalls);
		assertEquals(1, pusher.pending().size());
	}

	@Test
	public void loopbackTransportSendsNoOriginYetKeepsItQueuedAndSkipsDeviceStampedEvents() throws Exception
	{
		pusher.enqueue(originated("local", "offer-local", 0, 0, "posted"));
		pusher.useAuthenticatedTransport(credential("device-1"));
		pusher.enqueue(recorded(originated("device-event", "offer-device", 0, 1, "posted")));
		pusher.useAuthenticatedTransport(null);
		client.response = response("", Collections.emptyList(), Collections.emptyList());

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.callCount);
		assertEquals(0, client.authenticatedCalls);
		assertEquals(1, client.lastBatch.observations.size());
		assertEquals("local", client.lastBatch.observations.get(0).eventId);
		assertFalse(client.lastPayload.contains("origin"));
		// The loopback server named nothing: both events are still queued, origin intact.
		List<OfferObservationOutbox.PendingEvent> remaining = pusher.pending();
		assertEquals(2, remaining.size());
		assertEquals("posted", remaining.get(0).parent.origin);
	}

	@Test
	public void unresolvedEventsAreAcknowledgedAndLeaveTheQueueWithoutDeadLettering() throws Exception
	{
		pusher.useAuthenticatedTransport(credential("device-1"));
		pusher.enqueue(recorded(originated("event-a", "offer-a", 0, 0, "posted")));
		pusher.enqueue(recorded(originated("event-b", "offer-b", 0, 1, "adopted")));
		client.response = response("", List.of("event-a", "event-b"), Collections.emptyList());
		client.response.unresolvedEvents = new ArrayList<>(List.of(unresolved("event-b", "identity_mismatch")));

		pusher.drainPending(Runnable::run);

		assertEquals(0, pusher.pending().size());
		assertFalse(Files.exists(pusher.deadLetterPath));
		assertEquals(1, pusher.lastMetrics.unresolvedCount);
	}

	@Test
	public void authenticatedRejectionIsDeadLetteredWithItsParentSequenceAndDevice() throws Exception
	{
		pusher.useAuthenticatedTransport(credential("device-1"));
		pusher.enqueue(recorded(originated("event-a", "offer-a", 0, 0, "posted")));
		pusher.enqueue(recorded(originated("bad-event", "offer-b", 4, 1, "imported")));
		OfferObservation.RejectedEvent rejected = new OfferObservation.RejectedEvent();
		rejected.eventId = "bad-event";
		rejected.reason = "event_id_reused";
		client.response = response("", List.of("event-a"), List.of(rejected));
		client.response.unresolvedEvents = new ArrayList<>();

		pusher.drainPending(Runnable::run);

		assertEquals(0, pusher.pending().size());
		String deadLetter = Files.readString(pusher.deadLetterPath);
		assertTrue(deadLetter.contains("bad-event"));
		assertTrue(deadLetter.contains("event_id_reused"));
		assertTrue(deadLetter.contains("\"origin\":\"imported\""));
		assertTrue(deadLetter.contains("\"offer_seq\":4"));
		assertTrue(deadLetter.contains("\"linked_device_id\":\"device-1\""));
	}

	@Test
	public void everyRetryableTransportFailureKeepsWorkUnchangedAndUndeadLettered() throws Exception
	{
		pusher.useAuthenticatedTransport(credential("device-1"));
		pusher.enqueue(recorded(originated("event-a", "offer-a", 2, 0, "posted")));
		String before = Files.readString(pusher.outboxPath);

		for (TransportException.Kind kind : TransportException.Kind.values())
		{
			client.failure = new TransportException(kind, 500, 30, kind.name());
			pusher.drainPending(Runnable::run);
			assertEquals(kind.name(), before, Files.readString(pusher.outboxPath));
			assertFalse(Files.exists(pusher.deadLetterPath));
		}
		client.failure = new IOException("offline");
		pusher.drainPending(Runnable::run);
		assertEquals(before, Files.readString(pusher.outboxPath));

		// A restarted plugin with the same device delivers the identical event.
		client.failure = null;
		client.response = response("", List.of("event-a"), Collections.emptyList());
		client.response.unresolvedEvents = new ArrayList<>();
		OfferPusher restarted = new OfferPusher(client);
		restarted.outboxPath = pusher.outboxPath;
		restarted.deadLetterPath = pusher.deadLetterPath;
		restarted.useAuthenticatedTransport(credential("device-1"));
		restarted.drainPending(Runnable::run);

		assertEquals(0, restarted.pending().size());
		assertEquals("event-a", client.lastBatch.observations.get(0).eventId);
		assertEquals(2, client.lastBatch.observations.get(0).offerSeq);
		assertEquals("posted", client.lastBatch.offers.get(0).origin);
	}

	/** Stamps an event as the producer does when it builds one. */
	private OfferObservationOutbox.PendingEvent recorded(OfferObservationOutbox.PendingEvent event)
	{
		event.linkedDeviceId = pusher.recordingLinkedDeviceId();
		return event;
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
		return new OfferObservationOutbox.PendingEvent(parent, event, null);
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
		int authenticatedCalls;
		PluginCredential lastCredential;

		StubApiClient()
		{
			super(null, null, null);
		}

		@Override
		public void pushOfferObservations(PluginCredential credential, OfferObservation.Batch batch,
			PushOfferObservationsCallback callback)
		{
			authenticatedCalls++;
			lastCredential = credential;
			lastBatch = batch;
			lastPayload = new Gson().toJson(batch);
			if (failure != null)
			{
				callback.onFailure(failure);
				return;
			}
			response.batchId = batch.batchId;
			callback.onSuccess(response);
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
