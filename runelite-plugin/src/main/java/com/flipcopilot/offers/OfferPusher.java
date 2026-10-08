package com.flipcopilot.offers;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.PluginCredential;
import com.flipcopilot.api.TransportException;
import com.google.gson.Gson;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executor;
import java.util.concurrent.TimeUnit;
import java.util.function.LongSupplier;
import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;

/**
 * Sends the durable observation outbox to {@code POST
 * /api/offer-observations}. Offer callbacks only append to the outbox; they
 * never call the server. {@link OfferTracker}'s UTC five-minute boundary is
 * the normal drain trigger, producing one request across every GE slot.
 *
 * Two transports share this queue, and a queued event is delivered by a
 * transport only if that transport can send it exactly as recorded:
 * <ul>
 * <li>The loopback transport (the default, and the only one the running
 * plugin uses today) is unauthenticated and speaks the shipped grammar,
 * which has no Parent origin. It delivers events with no Linked device.</li>
 * <li>The authenticated transport ({@link #useAuthenticatedTransport}) sends
 * the bearer-authorized grammar. It delivers events recorded by its own
 * Linked device that carry a Parent origin: the server keys sequences per
 * (Account, Linked device, Offer), so another device's event, or one with no
 * origin to send, is neither rewritten nor sent -- it stays queued.</li>
 * </ul>
 * Nothing here edits a queued event for delivery. The wire body is a
 * projection of it; the queue file is only appended to or filtered.
 *
 * A successful response removes only explicitly acknowledged event IDs;
 * events the server acknowledged but marked unresolved were retained by it
 * and leave the queue too. A permanent server rejection is first copied,
 * with its complete event and reason, to a durable dead-letter JSONL file.
 * Transport errors (authentication, scope, rate limit, server, refused
 * request), invalid responses, and unnamed events leave the outbox unchanged
 * for the next boundary. Request state is confined to OfferTracker's single write
 * executor. The synchronized outbox also accepts the producer's durability-
 * critical append on the client thread before its callback returns. OkHttp
 * callbacks hop back through the supplied callback executor.
 */
@Slf4j
@Singleton
public class OfferPusher
{
	// Well below the server's 8 MiB guard. Excess events remain in the
	// outbox for later shared batches; none are discarded or coalesced.
	static final int MAX_BATCH_BYTES = 1 << 20;
	static final int OUTBOX_HIGH_WATER_EVENTS = 10_000;

	private final FlipApiClient apiClient;
	private final Gson gson = new Gson();
	private final OfferObservationOutbox outbox = new OfferObservationOutbox();
	Path outboxPath = OfferObservationOutbox.defaultPath();
	Path deadLetterPath = OfferObservationOutbox.defaultDeadLetterPath();
	LongSupplier clock = System::currentTimeMillis;
	private boolean pushInFlight;
	private volatile PluginCredential credential;
	private volatile Runnable onBatchPushed;
	BatchMetrics lastMetrics;

	@Inject
	public OfferPusher(FlipApiClient apiClient)
	{
		this.apiClient = apiClient;
	}

	public void setOnBatchPushed(Runnable listener)
	{
		this.onBatchPushed = listener;
	}

	/**
	 * Switches delivery to the authenticated transport for one Linked device,
	 * or back to the loopback transport with null. The running plugin never
	 * calls this: with a Server address set, Offer evidence is recorded into
	 * partitions that {@link EvidenceDelivery} drains. Queued events are
	 * unaffected either way.
	 */
	public void useAuthenticatedTransport(PluginCredential credential)
	{
		this.credential = credential;
	}

	/**
	 * The Linked device recording right now, or null on the loopback
	 * transport. A producer stamps an event with this once, when it builds the
	 * event, so a later retry of the same event never picks up whichever
	 * device has logged in since.
	 */
	String recordingLinkedDeviceId()
	{
		PluginCredential current = credential;
		return current == null ? null : current.linkedDeviceId();
	}

	/**
	 * Durably queues one event, exactly as built, before the producing client
	 * callback returns.
	 */
	void enqueue(OfferObservationOutbox.PendingEvent event) throws IOException
	{
		outbox.append(outboxPath, event);
	}

	List<OfferObservationOutbox.PendingEvent> pending() throws IOException
	{
		return outbox.readAll(outboxPath);
	}

	Map<String, Long> pendingMaxSequences() throws IOException
	{
		return outbox.maxSequences(outboxPath);
	}

	/** Attempts one bounded, cross-offer batch. No-op while another request is in flight. */
	void drainPending(Executor callbackExecutor)
	{
		drainPending(callbackExecutor, null);
	}

	private void drainPending(Executor callbackExecutor, Runnable finished)
	{
		if (pushInFlight)
		{
			finish(finished);
			return;
		}

		for (;;)
		{
			final List<OfferObservationOutbox.PendingEvent> pending;
			try
			{
				pending = outbox.readAll(outboxPath);
			}
			catch (IOException e)
			{
				log.warn("Failed to read offer observation outbox {}: {}", outboxPath, e.toString());
				finish(finished);
				return;
			}
			if (pending.isEmpty())
			{
				finish(finished);
				return;
			}
			if (pending.size() >= OUTBOX_HIGH_WATER_EVENTS)
			{
				log.warn("Offer observation outbox reached high-water mark: {} events", pending.size());
			}

			final PluginCredential transport = credential;
			List<OfferObservationOutbox.PendingEvent> deliverable = new ArrayList<>();
			for (OfferObservationOutbox.PendingEvent event : pending)
			{
				if (isDeliverable(event, transport))
				{
					deliverable.add(event);
				}
			}
			if (deliverable.isEmpty())
			{
				finish(finished);
				return;
			}

			BuiltBatch built = buildBatch(deliverable, transport == null);
			if (built.oversizedHead)
			{
				if (!deadLetterOversizedHead(built))
				{
					finish(finished);
					return;
				}
				continue;
			}

			pushInFlight = true;
			FlipApiClient.PushOfferObservationsCallback callback = new FlipApiClient.PushOfferObservationsCallback()
			{
				@Override
				public void onSuccess(OfferObservation.BatchResponse response)
				{
					callbackExecutor.execute(() -> handleSuccess(built, response, finished));
				}

				@Override
				public void onFailure(IOException e)
				{
					callbackExecutor.execute(() -> {
						pushInFlight = false;
						lastMetrics = new BatchMetrics(built.events.size(), built.batch.offers.size(), built.bytes,
							remainingOutboxCount());
						log.info("Offer observation batch failed: observations={}, offers={}, bytes={}, remaining_outbox={}, kind={}, error={}",
							lastMetrics.observationCount, lastMetrics.offerCount, lastMetrics.encodedBytes,
							lastMetrics.remainingOutboxCount,
							e instanceof TransportException ? ((TransportException) e).kind() : "NETWORK", e.toString());
						finish(finished);
					});
				}
			};
			if (transport == null)
			{
				apiClient.pushOfferObservations(built.batch, callback);
			}
			else
			{
				apiClient.pushOfferObservations(transport, built.batch, callback);
			}
			return;
		}
	}

	/** True when {@code transport} (null = loopback) can send {@code event} exactly as it was recorded. */
	private static boolean isDeliverable(OfferObservationOutbox.PendingEvent event, PluginCredential transport)
	{
		if (transport == null)
		{
			return event.linkedDeviceId == null;
		}
		return transport.linkedDeviceId().equals(event.linkedDeviceId) && event.parent.origin != null;
	}

	private boolean deadLetterOversizedHead(BuiltBatch built)
	{
		OfferObservationOutbox.PendingEvent event = built.events.get(0);
		String reason = "observation exceeds local " + MAX_BATCH_BYTES + "-byte batch limit (encoded " + built.bytes + " bytes)";
		try
		{
			outbox.appendDeadLetter(deadLetterPath, event, reason);
			outbox.remove(outboxPath, Set.of(event.observation.eventId));
			lastMetrics = new BatchMetrics(1, 1, built.bytes, remainingOutboxCount());
			log.warn("Offer observation {} was dead-lettered: {}; remaining_outbox={}",
				event.observation.eventId, reason, lastMetrics.remainingOutboxCount);
			return true;
		}
		catch (IOException e)
		{
			log.warn("Failed to dead-letter oversized offer observation {}; it remains pending: {}",
				event.observation.eventId, e.toString());
			return false;
		}
	}

	private int remainingOutboxCount()
	{
		try
		{
			return outbox.readAll(outboxPath).size();
		}
		catch (IOException e)
		{
			log.warn("Failed to count offer observation outbox {}: {}", outboxPath, e.toString());
			return -1;
		}
	}

	private void handleSuccess(BuiltBatch built, OfferObservation.BatchResponse response, Runnable finished)
	{
		Set<String> sentIds = new HashSet<>();
		Map<String, OfferObservationOutbox.PendingEvent> sentById = new LinkedHashMap<>();
		for (OfferObservationOutbox.PendingEvent event : built.events)
		{
			sentIds.add(event.observation.eventId);
			sentById.put(event.observation.eventId, event);
		}

		Set<String> remove = new HashSet<>();
		for (String eventId : response.acknowledgedEventIds)
		{
			if (sentIds.contains(eventId))
			{
				remove.add(eventId);
			}
		}
		for (OfferObservation.RejectedEvent rejected : response.rejectedEvents)
		{
			OfferObservationOutbox.PendingEvent event = sentById.get(rejected.eventId);
			if (event == null || remove.contains(rejected.eventId))
			{
				continue;
			}
			try
			{
				outbox.appendDeadLetter(deadLetterPath, event, rejected.reason);
				remove.add(rejected.eventId);
				log.warn("Offer observation {} permanently rejected: {}", rejected.eventId, rejected.reason);
			}
			catch (IOException e)
			{
				log.warn("Failed to dead-letter rejected offer observation {}; it remains pending: {}",
					rejected.eventId, e.toString());
			}
		}

		// An unresolved event is an acknowledged one (the client verified the
		// subset): the server retained it but does not count it, and resending
		// the same event cannot change that, so it leaves the queue with the
		// rest. Surface it so the operator-visible log shows what was not trusted.
		int unresolvedCount = 0;
		if (response.unresolvedEvents != null)
		{
			for (OfferObservation.UnresolvedEvent unresolved : response.unresolvedEvents)
			{
				if (remove.contains(unresolved.eventId))
				{
					unresolvedCount++;
					log.warn("Offer observation {} was retained by the server but is unresolved: {}",
						unresolved.eventId, unresolved.reason);
				}
			}
		}

		int remaining = -1;
		try
		{
			outbox.remove(outboxPath, remove);
			remaining = outbox.readAll(outboxPath).size();
		}
		catch (IOException e)
		{
			log.warn("Failed to apply offer observation acknowledgements; events remain retryable: {}", e.toString());
			try
			{
				remaining = outbox.readAll(outboxPath).size();
			}
			catch (IOException ignored)
			{
				// Keep -1: the metric reports that the durable queue was unreadable.
			}
		}
		pushInFlight = false;
		lastMetrics = new BatchMetrics(built.events.size(), built.batch.offers.size(), built.bytes, remaining,
			unresolvedCount);
		log.info("Offer observation batch complete: observations={}, offers={}, bytes={}, remaining_outbox={}, unresolved={}",
			lastMetrics.observationCount, lastMetrics.offerCount, lastMetrics.encodedBytes,
			lastMetrics.remainingOutboxCount, lastMetrics.unresolvedCount);
		if (!built.batch.offers.isEmpty())
		{
			Runnable listener = onBatchPushed;
			if (listener != null)
			{
				listener.run();
			}
		}
		finish(finished);
	}

	/** Best-effort final shared flush for normal shutdown. A failure never clears the outbox. */
	void flushAndAwait(Executor executor, long timeout, TimeUnit unit)
	{
		CountDownLatch done = new CountDownLatch(1);
		executor.execute(() -> drainPending(executor, done::countDown));
		try
		{
			done.await(timeout, unit);
		}
		catch (InterruptedException e)
		{
			Thread.currentThread().interrupt();
		}
	}

	private BuiltBatch buildBatch(List<OfferObservationOutbox.PendingEvent> pending, boolean loopback)
	{
		OfferObservation.Batch batch = new OfferObservation.Batch();
		batch.batchId = UUID.randomUUID().toString();
		batch.sentAtMs = clock.getAsLong();
		List<OfferObservationOutbox.PendingEvent> included = new ArrayList<>();
		int estimatedBytes = 256;
		for (OfferObservationOutbox.PendingEvent candidate : pending)
		{
			// Count each parent even when several events share it. This is a
			// cheap conservative estimate; populate() deduplicates parents in
			// the real payload. Avoid repeatedly serializing the growing whole
			// batch, which would make a large outage backlog O(n^2).
			int candidateBytes = gson.toJson(candidate).getBytes(StandardCharsets.UTF_8).length + 2;
			if (estimatedBytes + candidateBytes > MAX_BATCH_BYTES && !included.isEmpty())
			{
				break;
			}
			included.add(candidate);
			estimatedBytes += candidateBytes;
		}
		populate(batch, included, loopback);
		int bytes = gson.toJson(batch).getBytes(StandardCharsets.UTF_8).length;
		while (bytes > MAX_BATCH_BYTES && included.size() > 1)
		{
			included.remove(included.size() - 1);
			populate(batch, included, loopback);
			bytes = gson.toJson(batch).getBytes(StandardCharsets.UTF_8).length;
		}
		return new BuiltBatch(batch, included, bytes, bytes > MAX_BATCH_BYTES);
	}

	private static void populate(OfferObservation.Batch batch, List<OfferObservationOutbox.PendingEvent> events,
		boolean loopback)
	{
		Map<String, OfferObservation.ParentOffer> parents = new LinkedHashMap<>();
		batch.observations.clear();
		for (OfferObservationOutbox.PendingEvent event : events)
		{
			// The loopback grammar has no origin: send a projection and leave
			// the queued Parent untouched.
			parents.put(event.parent.uuid, loopback ? event.parent.withoutOrigin() : event.parent);
			batch.observations.add(event.observation);
		}
		batch.offers = new ArrayList<>(parents.values());
	}

	private static void finish(Runnable finished)
	{
		if (finished != null)
		{
			finished.run();
		}
	}

	static class BatchMetrics
	{
		final int observationCount;
		final int offerCount;
		final int encodedBytes;
		final int remainingOutboxCount;
		final int unresolvedCount;

		BatchMetrics(int observationCount, int offerCount, int encodedBytes, int remainingOutboxCount)
		{
			this(observationCount, offerCount, encodedBytes, remainingOutboxCount, 0);
		}

		BatchMetrics(int observationCount, int offerCount, int encodedBytes, int remainingOutboxCount,
			int unresolvedCount)
		{
			this.observationCount = observationCount;
			this.offerCount = offerCount;
			this.encodedBytes = encodedBytes;
			this.remainingOutboxCount = remainingOutboxCount;
			this.unresolvedCount = unresolvedCount;
		}
	}

	private static class BuiltBatch
	{
		final OfferObservation.Batch batch;
		final List<OfferObservationOutbox.PendingEvent> events;
		final int bytes;
		final boolean oversizedHead;

		BuiltBatch(OfferObservation.Batch batch, List<OfferObservationOutbox.PendingEvent> events, int bytes,
			boolean oversizedHead)
		{
			this.batch = batch;
			this.events = new ArrayList<>(events);
			this.bytes = bytes;
			this.oversizedHead = oversizedHead;
		}
	}
}
