package com.flipcopilot.offers;

import com.google.gson.annotations.SerializedName;
import java.util.ArrayList;
import java.util.List;

/**
 * Wire types for the append-only RuneLite observation ledger. An observation
 * is a cumulative value the client saw at {@code observedAtMs}; it is not a
 * claim that one game-server fill happened at that exact time.
 */
public final class OfferObservation
{
	private OfferObservation()
	{
	}

	/** One normalized parent row accepted by POST /api/offer-observations. */
	public static class ParentOffer
	{
		public String uuid;
		@SerializedName("item_id")
		public int itemId;
		@SerializedName("item_name")
		public String itemName;
		@SerializedName("is_buy")
		public boolean buy;
		public int price;
		@SerializedName("qty_filled")
		public int qtyFilled;
		@SerializedName("qty_total")
		public int qtyTotal;
		public Integer slot;
		public String state;
		@SerializedName("completed_at_ms")
		public Long completedAtMs;
		@SerializedName("posted_at_ms")
		public Long postedAtMs;
		public Long spent;

		static ParentOffer fromRecord(String itemName, OfferHistoryFile.OfferRecord record)
		{
			ParentOffer parent = new ParentOffer();
			parent.uuid = record.uuid;
			parent.itemId = record.id;
			parent.itemName = itemName == null ? "" : itemName;
			parent.buy = record.buy;
			parent.price = record.price;
			parent.qtyFilled = record.qtyFilled;
			parent.qtyTotal = record.qtyTotal;
			parent.slot = record.slot;
			parent.state = record.state;
			parent.completedAtMs = record.completedAtMs;
			parent.postedAtMs = record.tradeStartedAt;
			parent.spent = (long) record.spent;
			return parent;
		}
	}

	/** One immutable, cumulative observation. */
	public static class Event
	{
		@SerializedName("event_id")
		public String eventId;
		@SerializedName("offer_uuid")
		public String offerUuid;
		@SerializedName("offer_seq")
		public long offerSeq;
		@SerializedName("observed_at_ms")
		public long observedAtMs;
		@SerializedName("qty_filled")
		public int qtyFilled;
		public Long spent;
		public String state;
		public String kind;
	}

	/** Complete request envelope for one cross-offer shared batch. */
	public static class Batch
	{
		@SerializedName("batch_id")
		public String batchId;
		@SerializedName("sent_at_ms")
		public long sentAtMs;
		public List<ParentOffer> offers = new ArrayList<>();
		public List<Event> observations = new ArrayList<>();
	}

	/** Durable acknowledgement returned only after the server commits. */
	public static class BatchResponse
	{
		@SerializedName("batch_id")
		public String batchId;
		@SerializedName("acknowledged_event_ids")
		public List<String> acknowledgedEventIds;
		@SerializedName("rejected_events")
		public List<RejectedEvent> rejectedEvents;
	}

	public static class RejectedEvent
	{
		@SerializedName("event_id")
		public String eventId;
		public String reason;
	}
}
