package com.qualityflippingalgorithm.offers;

import static net.runelite.http.api.RuneLiteAPI.GSON;

import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import java.io.IOException;
import java.lang.reflect.Proxy;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.client.util.Filepath;

/**
 * One RuneLite process for {@link CrossProcessOfferEvidenceTest}: a real JVM
 * on the shared evidence directory, started with its root, mode and mode
 * arguments, which waits for the barrier file before it starts. It reports on
 * standard output; a mode that crashes on purpose halts without unwinding.
 */
public final class OfferEvidencePeer
{
	static final String ORIGIN = "https://example.com";
	static final String ACCOUNT = "account-a";
	static final String DEVICE = "device-a";
	static final DetectedCharacter CHARACTER = new DetectedCharacter("character-a", "account:42");

	private OfferEvidencePeer()
	{
	}

	public static void main(String[] args) throws Exception
	{
		Filepath root = Filepath.Unchecked.getRooted(Path.of(args[0]));
		String mode = args[1];
		Path barrier = Path.of(args[2]);
		while (!Files.exists(barrier))
		{
			Thread.sleep(1);
		}
		switch (mode)
		{
			case "record":
				record(root, Integer.parseInt(args[3]), Integer.parseInt(args[4]),
					args.length > 5 ? Path.of(args[5]) : null);
				break;
			case "acknowledge":
				acknowledge(root, Integer.parseInt(args[3]), Path.of(args[4]));
				break;
			case "append-then-crash":
				appendThenCrash(root, args[3], Long.parseLong(args[4]));
				break;
			case "remove-then-crash":
				removeThenCrash(root);
				break;
			case "hold-lease":
				holdLease(Filepath.Unchecked.getRooted(Path.of(args[3])), Path.of(args[4]));
				break;
			case "probe-lease":
				System.exit(probeLease(root) ? 0 : 5);
				break;
			default:
				throw new IllegalArgumentException(mode);
		}
	}

	static PartitionedOfferEvidence.Partition partition(Filepath root) throws IOException
	{
		return PartitionedOfferEvidence.selectAll(GSON, root, ORIGIN, ACCOUNT).get(0);
	}

	/**
	 * Records {@code count} Offers through the real Offer Tracker: each is
	 * posted in slot 0 and collected, two observations. "RECORDED i" goes out
	 * once both of Offer i's appends have returned, so they are durable.
	 */
	private static void record(Filepath root, int firstItem, int count, Path startRecording) throws Exception
	{
		OfferTracker tracker = new OfferTracker(null, null, GSON);
		tracker.configureAuthenticated(root);
		tracker.connected(ORIGIN, ACCOUNT, DEVICE);
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			OfferObservation.SlotsResponse view = new OfferObservation.SlotsResponse();
			view.slots = new ArrayList<>();
			for (int slot = 0; slot < 8; slot++)
			{
				OfferObservation.SlotOccupancy occupancy = new OfferObservation.SlotOccupancy();
				occupancy.slot = slot;
				occupancy.offers = new ArrayList<>();
				view.slots.add(occupancy);
			}
			listener.onSlots(view);
			return () -> { };
		});
		tracker.characterLogin(CHARACTER);
		if (!tracker.isRecording())
		{
			System.exit(3);
		}
		for (int slot = 0; slot < 8; slot++)
		{
			tracker.handleOfferChange(slot, offer(GrandExchangeOfferState.EMPTY, 0), false);
		}
		if (startRecording != null)
		{
			System.out.println("READY");
			System.out.flush();
			while (!Files.exists(startRecording))
			{
				Thread.sleep(1);
			}
		}
		for (int i = 0; i < count; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, firstItem + i), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0), false);
			if (!tracker.isRecording())
			{
				System.exit(4);
			}
			System.out.println("RECORDED " + (firstItem + i));
			System.out.flush();
		}
	}

	/**
	 * Drains the partition the way a deliverer does, until {@code count}
	 * events are gone: under the delivery lease, reads the queue and covers
	 * its sequences, then (outside the lock, where a request would be in
	 * flight) removes the first few. Each removal is written to {@code out}
	 * before it happens, as "eventId offerUuid seq itemId".
	 */
	private static void acknowledge(Filepath root, int count, Path out) throws Exception
	{
		PartitionedOfferEvidence.Partition partition = partition(root);
		Filepath directory = partition.outbox.getParent();
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		int removed = 0;
		while (removed < count)
		{
			List<OfferObservationOutbox.PendingEvent> batch = List.of();
			try (OfferObservationOutbox.DeliveryLease lease = OfferObservationOutbox.tryDeliveryLease(directory))
			{
				if (lease != null)
				{
					List<OfferObservationOutbox.PendingEvent> pending;
					try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(directory))
					{
						pending = outbox.readAll(partition.outbox);
						if (!pending.isEmpty())
						{
							partition.coverSequences(pending);
						}
					}
					batch = pending.subList(0, Math.min(Math.min(5, count - removed), pending.size()));
					StringBuilder lines = new StringBuilder();
					Set<String> ids = new HashSet<>();
					for (OfferObservationOutbox.PendingEvent event : batch)
					{
						lines.append(event.observation.eventId).append(' ').append(event.observation.offerUuid)
							.append(' ').append(event.observation.offerSeq).append(' ').append(event.parent.itemId)
							.append('\n');
						ids.add(event.observation.eventId);
					}
					Files.writeString(out, lines, StandardCharsets.UTF_8, StandardOpenOption.CREATE,
						StandardOpenOption.APPEND);
					outbox.remove(partition.outbox, ids);
					removed += batch.size();
				}
			}
			if (batch.isEmpty())
			{
				Thread.sleep(2);
			}
		}
	}

	/**
	 * Appends one event for {@code offerUuid} at {@code seq} under the
	 * partition lock exactly as the recorder does, then dies before its
	 * sequence checkpoint is written.
	 */
	private static void appendThenCrash(Filepath root, String offerUuid, long seq) throws Exception
	{
		PartitionedOfferEvidence.Partition partition = partition(root);
		OfferObservationOutbox.PendingEvent event = event(partition.outbox.getParent(), offerUuid, seq);
		try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(partition.outbox.getParent()))
		{
			new OfferObservationOutbox(GSON).append(partition.outbox, event);
			Runtime.getRuntime().halt(9);
		}
	}

	/** Removes every queued event, as an applied acknowledgement would, then dies. */
	private static void removeThenCrash(Filepath root) throws Exception
	{
		PartitionedOfferEvidence.Partition partition = partition(root);
		OfferObservationOutbox outbox = new OfferObservationOutbox(GSON);
		Set<String> ids = new HashSet<>();
		for (OfferObservationOutbox.PendingEvent event : outbox.readAll(partition.outbox))
		{
			ids.add(event.observation.eventId);
		}
		outbox.remove(partition.outbox, ids);
		Runtime.getRuntime().halt(9);
	}

	/** Holds the delivery lease of the partition in {@code directory} until {@code release} exists. */
	private static void holdLease(Filepath directory, Path release) throws Exception
	{
		try (OfferObservationOutbox.DeliveryLease lease = OfferObservationOutbox.tryDeliveryLease(directory))
		{
			if (lease == null)
			{
				System.exit(4);
			}
			System.out.println("HELD");
			System.out.flush();
			while (!Files.exists(release))
			{
				Thread.sleep(1);
			}
		}
	}

	/** True when the lease is held elsewhere, so this process may not send the partition's batch. */
	private static boolean probeLease(Filepath root) throws Exception
	{
		try (OfferObservationOutbox.DeliveryLease lease =
			OfferObservationOutbox.tryDeliveryLease(partition(root).outbox.getParent()))
		{
			return lease == null;
		}
	}

	/** One event stamped for the partition in {@code directory}, as its recorder would write it. */
	static OfferObservationOutbox.PendingEvent event(Filepath directory, String offerUuid, long seq) throws IOException
	{
		JsonObject marker = new Gson().fromJson(Files.readString(Filepath.Unchecked.getPath(directory).resolve("character-binding.json")),
			JsonObject.class);
		OfferObservation.ParentOffer parent = new OfferObservation.ParentOffer();
		parent.uuid = offerUuid;
		parent.origin = "posted";
		parent.itemId = 554;
		parent.slot = 0;
		OfferObservation.Event observation = new OfferObservation.Event();
		observation.eventId = "event-" + offerUuid + "-" + seq;
		observation.offerUuid = offerUuid;
		observation.offerSeq = seq;
		observation.observedAtMs = 1_700_000_000_000L + seq;
		observation.kind = "snapshot";
		OfferObservationOutbox.PendingEvent pending = new OfferObservationOutbox.PendingEvent(parent, observation);
		pending.formatVersion = 1;
		pending.origin = marker.get("origin").getAsString();
		pending.userId = marker.get("user_id").getAsString();
		pending.characterBinding = marker.get("character_binding").getAsString();
		pending.characterId = marker.get("character_id").getAsString();
		return pending;
	}

	private static GrandExchangeOffer offer(GrandExchangeOfferState state, int itemId)
	{
		return (GrandExchangeOffer) Proxy.newProxyInstance(OfferEvidencePeer.class.getClassLoader(),
			new Class<?>[] { GrandExchangeOffer.class }, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "getState": return state;
					case "getItemId": return itemId;
					case "getQuantitySold": return 0;
					case "getTotalQuantity": return state == GrandExchangeOfferState.EMPTY ? 0 : 10;
					case "getPrice": return 5L;
					case "getSpent": return 0L;
					default: return null;
				}
			});
	}
}
