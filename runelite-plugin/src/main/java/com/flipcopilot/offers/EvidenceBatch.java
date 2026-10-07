package com.flipcopilot.offers;

import com.google.gson.Gson;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * One {@code POST /api/offer-observations} body cut from the front of a
 * partition's queue. The batch is the longest prefix that stays within all
 * three {@link EvidenceDelivery.Limits}; the rest waits for a later batch.
 *
 * Each Offer is sent with one Parent: the one recorded with the last of its
 * events in the batch, unchanged. Observations go out exactly as recorded.
 * Only {@code batch_id} and {@code sent_at_ms} are new on each attempt, and
 * the server uses neither as evidence.
 */
final class EvidenceBatch
{
	private static final Gson GSON = new Gson();

	private final OfferObservation.Batch batch;
	private final List<OfferObservationOutbox.PendingEvent> events;
	private final int bytes;
	private final boolean oversizedHead;

	private EvidenceBatch(OfferObservation.Batch batch, List<OfferObservationOutbox.PendingEvent> events, int bytes,
		boolean oversizedHead)
	{
		this.batch = batch;
		this.events = events;
		this.bytes = bytes;
		this.oversizedHead = oversizedHead;
	}

	/**
	 * The next batch from {@code pending}, in queue order. When even the
	 * first event is over the byte limit alone, the result holds only that
	 * event and {@link #oversizedHead()} is true: it can never be sent.
	 */
	static EvidenceBatch build(List<OfferObservationOutbox.PendingEvent> pending, EvidenceDelivery.Limits limits,
		String batchId, long sentAtMs)
	{
		OfferObservation.Batch envelope = new OfferObservation.Batch();
		envelope.batchId = batchId;
		envelope.sentAtMs = sentAtMs;
		// The empty envelope plus one byte per element and separator is the
		// exact encoded size, so the whole batch is serialized only once.
		long size = utf8(GSON.toJson(envelope));
		Map<String, Integer> parentBytes = new LinkedHashMap<>();
		List<OfferObservationOutbox.PendingEvent> included = new ArrayList<>();
		for (OfferObservationOutbox.PendingEvent event : pending)
		{
			int observation = utf8(GSON.toJson(event.observation));
			int parent = utf8(GSON.toJson(event.parent));
			Integer replaced = parentBytes.get(event.parent.uuid);
			long next = size + observation + (included.isEmpty() ? 0 : 1);
			next += replaced == null ? parent + (parentBytes.isEmpty() ? 0 : 1) : parent - replaced;
			int parents = parentBytes.size() + (replaced == null ? 1 : 0);
			if (included.size() + 1 > limits.maxObservations || parents > limits.maxParents || next > limits.maxBytes)
			{
				if (included.isEmpty())
				{
					populate(envelope, List.of(event));
					return new EvidenceBatch(envelope, List.of(event), (int) Math.min(next, Integer.MAX_VALUE), true);
				}
				break;
			}
			size = next;
			parentBytes.put(event.parent.uuid, parent);
			included.add(event);
		}
		populate(envelope, included);
		int exact = utf8(GSON.toJson(envelope));
		// The sum is exact by construction; this only guards the limit if a
		// serializer change ever made it drift.
		while (exact > limits.maxBytes && included.size() > 1)
		{
			included.remove(included.size() - 1);
			populate(envelope, included);
			exact = utf8(GSON.toJson(envelope));
		}
		return new EvidenceBatch(envelope, included, exact, exact > limits.maxBytes);
	}

	private static void populate(OfferObservation.Batch batch, List<OfferObservationOutbox.PendingEvent> events)
	{
		Map<String, OfferObservation.ParentOffer> parents = new LinkedHashMap<>();
		batch.observations = new ArrayList<>();
		for (OfferObservationOutbox.PendingEvent event : events)
		{
			parents.put(event.parent.uuid, event.parent);
			batch.observations.add(event.observation);
		}
		batch.offers = new ArrayList<>(parents.values());
	}

	private static int utf8(String json)
	{
		return json.getBytes(StandardCharsets.UTF_8).length;
	}

	OfferObservation.Batch batch()
	{
		return batch;
	}

	List<OfferObservationOutbox.PendingEvent> events()
	{
		return events;
	}

	/** The exact encoded size of {@link #batch()}. */
	int bytes()
	{
		return bytes;
	}

	boolean oversizedHead()
	{
		return oversizedHead;
	}
}
