package com.flipcopilot.offers;

import com.google.gson.Gson;
import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.TypeAdapter;
import com.google.gson.TypeAdapterFactory;
import com.google.gson.annotations.JsonAdapter;
import com.google.gson.annotations.SerializedName;
import com.google.gson.reflect.TypeToken;
import com.google.gson.stream.JsonReader;
import com.google.gson.stream.JsonWriter;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;

/**
 * Wire types for the append-only RuneLite observation ledger. An observation
 * is a cumulative value the client saw at {@code observedAtMs}; it is not a
 * claim that one game-server fill happened at that exact time.
 *
 * Two grammars share these types. The authenticated contract (POST
 * /api/offers, POST /api/offer-observations, GET /api/slots) is the target:
 * every Parent carries {@code origin}. The shipped loopback grammar has no
 * {@code origin}; {@link ParentOffer#withoutOrigin()} is how the pusher
 * projects a queued Parent onto it without touching the queued copy.
 */
public final class OfferObservation
{
	private OfferObservation()
	{
	}

	/** The Parent origins the authenticated contract accepts. */
	public static final String ORIGIN_POSTED = "posted";
	public static final String ORIGIN_ADOPTED = "adopted";
	public static final String ORIGIN_IMPORTED = "imported";

	/** Observation kinds. {@code departed} is a permanent fact that the Offer left its slot; it may omit qty_filled. */
	public static final String KIND_DEPARTED = "departed";

	/**
	 * One normalized parent row accepted by POST /api/offers and POST
	 * /api/offer-observations. Serialized through {@link ParentWireFormat},
	 * because the authenticated grammar requires slot, completed_at_ms and
	 * posted_at_ms as explicit nulls rather than absent keys.
	 */
	@JsonAdapter(ParentWireFormat.class)
	public static class ParentOffer
	{
		public String uuid;
		/**
		 * How the plugin first came to know the Offer: posted, adopted or
		 * imported. Null only on a Parent queued before this field existed
		 * (or one built for the loopback grammar); the authenticated route
		 * requires it and never has it invented for an old queued event.
		 */
		public String origin;
		@SerializedName("item_id")
		public int itemId;
		@SerializedName("item_name")
		public String itemName;
		@SerializedName("is_buy")
		public boolean buy;
		public long price;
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

		static ParentOffer fromRecord(String itemName, OfferHistoryFile.OfferRecord record, String origin)
		{
			ParentOffer parent = new ParentOffer();
			parent.uuid = record.uuid;
			parent.origin = origin;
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
			parent.spent = record.spent;
			return parent;
		}

		/** A copy for the loopback grammar, which has no origin. The receiver is not changed. */
		public ParentOffer withoutOrigin()
		{
			ParentOffer copy = new ParentOffer();
			copy.uuid = uuid;
			copy.itemId = itemId;
			copy.itemName = itemName;
			copy.buy = buy;
			copy.price = price;
			copy.qtyFilled = qtyFilled;
			copy.qtyTotal = qtyTotal;
			copy.slot = slot;
			copy.state = state;
			copy.completedAtMs = completedAtMs;
			copy.postedAtMs = postedAtMs;
			copy.spent = spent;
			return copy;
		}
	}

	/**
	 * Writes a Parent with its three nullable members always present (null
	 * when unknown), and with {@code origin} and {@code spent} omitted when
	 * null: the loopback grammar has no origin, and spent is optional in both.
	 * Reading is the plain reflective mapping.
	 */
	static final class ParentWireFormat implements TypeAdapterFactory
	{
		@Override
		@SuppressWarnings("unchecked")
		public <T> TypeAdapter<T> create(Gson gson, TypeToken<T> type)
		{
			TypeAdapter<ParentOffer> delegate = (TypeAdapter<ParentOffer>) gson.getDelegateAdapter(this, type);
			TypeAdapter<JsonElement> elements = gson.getAdapter(JsonElement.class);
			return (TypeAdapter<T>) new TypeAdapter<ParentOffer>()
			{
				@Override
				public void write(JsonWriter out, ParentOffer value) throws IOException
				{
					if (value == null)
					{
						out.nullValue();
						return;
					}
					// toJsonTree keeps null members; the writer's own setting would drop them.
					JsonObject tree = delegate.toJsonTree(value).getAsJsonObject();
					for (String name : new String[]{"origin", "spent"})
					{
						JsonElement member = tree.get(name);
						if (member != null && member.isJsonNull())
						{
							tree.remove(name);
						}
					}
					boolean serializeNulls = out.getSerializeNulls();
					out.setSerializeNulls(true);
					try
					{
						elements.write(out, tree);
					}
					finally
					{
						out.setSerializeNulls(serializeNulls);
					}
				}

				@Override
				public ParentOffer read(JsonReader in) throws IOException
				{
					return delegate.read(in);
				}
			};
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
		/** Null (omitted) only for a {@code departed} observation, which is never progress. */
		@SerializedName("qty_filled")
		public Integer qtyFilled;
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

	/**
	 * Durable acknowledgement returned only after the server commits.
	 * {@code unresolvedEvents} is null on the loopback grammar's response;
	 * on the authenticated one it repeats the acknowledged events the server
	 * retained but does not count, each with its reason.
	 */
	public static class BatchResponse
	{
		@SerializedName("batch_id")
		public String batchId;
		@SerializedName("acknowledged_event_ids")
		public List<String> acknowledgedEventIds;
		@SerializedName("unresolved_events")
		public List<UnresolvedEvent> unresolvedEvents;
		@SerializedName("rejected_events")
		public List<RejectedEvent> rejectedEvents;
	}

	/** A permanent per-event rejection: the event was not stored and must not be retried. */
	public static class RejectedEvent
	{
		@SerializedName("event_id")
		public String eventId;
		public String reason;
	}

	/** An acknowledged event the server kept but does not trust (identity_mismatch, inconsistent_progress, ambiguous_duplicate). */
	public static class UnresolvedEvent
	{
		@SerializedName("event_id")
		public String eventId;
		public String reason;
	}

	/** Exact request body of POST /api/offers. */
	public static class OfferUpload
	{
		public List<ParentOffer> offers = new ArrayList<>();
	}

	/** Exact 200 body of POST /api/offers. */
	public static class OfferUploadResponse
	{
		public Integer accepted;
		public Integer unresolved;
	}

	/** Exact 200 body of GET /api/slots: eight entries, slot 0 through 7. */
	public static class SlotsResponse
	{
		public List<SlotOccupancy> slots;
	}

	/** The Offers the server believes occupy one slot; more than one marks missing departure evidence. */
	public static class SlotOccupancy
	{
		public Integer slot;
		public List<ParentOffer> offers;
	}
}
