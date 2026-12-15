package com.flipcopilot.offers;

import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.auth.ServerOrigin;
import com.google.gson.Gson;
import com.google.gson.annotations.SerializedName;
import java.io.IOException;
import java.nio.channels.FileChannel;
import java.nio.channels.FileLock;
import java.nio.channels.OverlappingFileLockException;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.HashMap;
import java.util.HashSet;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.function.IntFunction;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;

/**
 * Client-thread-only authenticated evidence. The complete partition key is
 * chosen before opening a personal file. The JSONL event is the durable source
 * of each Offer's latest cumulative state and departure; sequence checkpoints
 * are recovered from those events after an interrupted write.
 *
 * <p>A login records nothing until {@link SlotReconciliation} reconciles
 * each slot ({@link #reconcile}): the game shows what is there, the server
 * lists what it believes is there, and this installation knows the Offers it
 * recorded there. A slot records live evidence only once reconciled. EMPTY is
 * slot evidence only when a live offer callback delivers it while logged in:
 * the client clears its slots while logging in or hopping and resends them
 * over the next ticks, so an EMPTY login or polled slot says nothing.
 *
 * <p>A partition is one app Character ID within its canonical origin and
 * Account, so several Characters record side by side on one installation and
 * every event carries the Character it was recorded for. A Character's
 * history carries across re-links, so what the operator still holds survives
 * a new Linked device; the server takes the uploading device from the
 * credential. A partition holds only what this installation recorded or was
 * told by the server. Recording opens
 * a partition only from the Character detection resolved for this login
 * ({@link #login}); its marker also keeps a digest of the local recording
 * key ({@code account:<hash>}), and a detection that pairs that directory
 * with another key is refused rather than merged.
 *
 * <p>{@link #selectAll} and {@link Partition} are the exception to the client
 * thread: {@link EvidenceDelivery} uses them on its own thread to find and
 * drain every partition of the connected Account. Every queue,
 * checkpoint and snapshot operation holds the partition's file lock
 * ({@link OfferObservationOutbox#lock}), which also serializes RuneLite
 * processes sharing the directory.
 * Recording and delivery triggers are separate: every observation is durable,
 * but only terminal and departed observations advance {@link #promptDeliveryChanges()}.
 * Posting, continuing fills and ordinary snapshots wait for scheduled batching;
 * reconciliation uses {@link #recordedChanges()} to deliver discovered history promptly.
 *
 * <p>An Offer posted live at zero filled gets one placement check: the first
 * unchanged observation at least {@link #PLACEMENT_CHECK_MS} after posting
 * records a zero-fill {@code snapshot}, because unchanged polls are otherwise
 * skipped and a later fill would be the first evidence that it rested. Any
 * other observation of that Offer ends the check. The check is in memory
 * only, so a login, partition change or {@link #interruptPlacementChecks}
 * (a hop or lost connection) never vouches for a wait it did not watch.
 *
 * <p>An active Offer also records a {@code snapshot} on the first unchanged
 * observation in each new five-minute UTC period ({@link #PERIOD_MS}) after
 * its latest recorded one, so the fill audit can tell a watched wait,
 * including after a partial fill, from a gap in coverage. Any observation
 * recorded in that period stands in for it, and a terminal Offer records none.
 * The periods are in memory too, started at login by each slot's
 * reconciliation snapshot. A hop or lost connection keeps them: the first
 * observation afterwards in a later period records the state then, never a
 * boundary missed meanwhile, so the audit sees the unwatched buckets as a gap.
 * That first observation is current because the client clears its slots on
 * a hop and a polled EMPTY records nothing (see above).
 *
 * <p>Both owed snapshots are one {@link Watch} per active Offer, replaced on
 * each recorded observation.
 */
final class PartitionedOfferEvidence
{
	private static final int FORMAT_VERSION = 1;
	private static final String MARKER_FILE = "character-binding.json";
	private static final String MARKER_LOCK_FILE = "account-character-binding.lock";
	private static final String SNAPSHOT_FILE = "offers.json";
	private static final String OUTBOX_FILE = "offer-observations.outbox.jsonl";
	private static final String SEQUENCES_FILE = "offer-observation-sequences.json";
	private static final String DEAD_LETTER_FILE = "offer-observations.dead-letter.jsonl";
	private static final String UNRESOLVED_FILE = "offer-observations.unresolved.jsonl";
	private static final Gson GSON = new Gson();
	// The server's fill audit reads an unfilled observation this long after
	// posting as resting evidence (calibrate restingEvidenceMillis).
	static final long PLACEMENT_CHECK_MS = 3_000;
	// The fill audit's fixed UTC grid (calibrate observationBucketMillis).
	static final long PERIOD_MS = 300_000;
	private final OfferObservationOutbox outbox = new OfferObservationOutbox();
	private final Path root;
	private final IntFunction<String> itemName;
	private Binding binding;
	private String characterBinding;
	private String characterId;
	private Path outboxPath;
	private long recordedChanges;
	long recordedChanges() { return recordedChanges; }
	private long promptDeliveryChanges;
	long promptDeliveryChanges() { return promptDeliveryChanges; }
	private Path sequencePath;
	private Path snapshotPath;
	private final Map<Integer, KnownOffer> slots = new HashMap<>();
	private final Map<String, KnownOffer> allOffers = new HashMap<>();
	private final Map<String, Long> highWater = new HashMap<>();
	private final Set<Integer> seenEmpty = new HashSet<>();
	private final Set<Integer> reconciledSlots = new HashSet<>();
	// Active Offer UUID -> its Watch. Client-thread-only.
	private final Map<String, Watch> watches = new HashMap<>();

	/**
	 * The snapshots an unchanged observation of one active Offer still owes,
	 * as of its latest recorded observation: one in any later five-minute
	 * period, and its placement check once due.
	 */
	private static final class Watch
	{
		final long period;
		// Null once the check is done or interrupted, or if none was owed.
		final Long checkDueAtMs;

		Watch(long period, Long checkDueAtMs)
		{
			this.period = period;
			this.checkDueAtMs = checkDueAtMs;
		}

		boolean snapshotDue(long atMs)
		{
			return period(atMs) > period || (checkDueAtMs != null && atMs >= checkDueAtMs);
		}

		/** The Watch after recording {@code kind} at {@code atMs}: only an early boundary snapshot keeps the check. */
		Watch after(String kind, long atMs)
		{
			boolean keepCheck = "snapshot".equals(kind) && checkDueAtMs != null && atMs < checkDueAtMs;
			return new Watch(period(atMs), keepCheck ? checkDueAtMs : null);
		}
	}

	/** Another RuneLite process is creating a partition marker for this Account; retry later. */
	static final class BindingBusyException extends IOException
	{
	}

	PartitionedOfferEvidence(Path root, IntFunction<String> itemName)
	{
		this.root = root;
		this.itemName = itemName;
	}

	void connected(String origin, String userId)
	{
		Binding next = new Binding(ServerOrigin.parse(origin).toString(), userId);
		if (!next.equals(binding))
		{
			binding = next;
			logout();
		}
	}

	/**
	 * Opens the partition of the Character detection resolved for this login.
	 * False while no identity is connected. A marker that pairs the Character
	 * with another recording key, and any unreadable file, is an IOException
	 * and opens nothing.
	 */
	boolean login(DetectedCharacter character) throws IOException
	{
		logout();
		if (binding == null || character == null)
		{
			return false;
		}
		// The recording key is local identity only. Neither it nor its digest
		// is placed on an HTTP request by this recorder.
		String key = digest(character.recordingKey().trim().toLowerCase(Locale.ROOT));
		String id = character.characterId();
		Path directory = accountDirectory(root, binding).resolve(id);
		bind(directory, key, id);
		Path selectedOutbox = directory.resolve(OUTBOX_FILE);
		Path selectedSequences = directory.resolve(SEQUENCES_FILE);
		Path selectedSnapshot = directory.resolve(SNAPSHOT_FILE);
		try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(directory))
		{
			characterBinding = key;
			characterId = id;
			Map<String, Long> loadedSequences = readSequenceCheckpoint(selectedSequences, binding, key, id, false);
			if (Files.exists(selectedSnapshot))
			{
				OfferSnapshot saved;
				try
				{
					saved = GSON.fromJson(Files.readString(selectedSnapshot), OfferSnapshot.class);
				}
				catch (RuntimeException e)
				{
					throw new IOException("invalid authenticated Offer snapshot", e);
				}
				if (saved == null || saved.formatVersion != FORMAT_VERSION || !binding.matches(saved)
					|| !key.equals(saved.characterBinding) || !id.equals(saved.characterId) || saved.offers == null)
				{
					throw new IOException("authenticated Offer snapshot has a different partition stamp");
				}
				for (KnownOffer known : saved.offers)
				{
					if (known == null || known.parent == null || known.parent.slot == null)
					{
						throw new IOException("invalid authenticated Offer snapshot row");
					}
					allOffers.put(known.parent.uuid, known);
					loadedSequences.merge(known.parent.uuid, known.offerSeq, Math::max);
				}
				if (saved.slotOccupants == null)
				{
					throw new IOException("invalid authenticated Offer snapshot occupants");
				}
				// Occupancy is reconciled afresh at every login; the saved
				// occupants are only checked against the Offers they name.
				for (Map.Entry<Integer, String> occupant : saved.slotOccupants.entrySet())
				{
					KnownOffer known = allOffers.get(occupant.getValue());
					if (known == null || known.departed || !occupant.getKey().equals(known.parent.slot))
					{
						throw new IOException("invalid authenticated Offer snapshot occupant");
					}
				}
			}
			List<OfferObservationOutbox.PendingEvent> pending = outbox.readAll(selectedOutbox);
			for (OfferObservationOutbox.PendingEvent event : pending)
			{
				if (event.formatVersion == null || event.formatVersion != FORMAT_VERSION
					|| !binding.matches(event) || !key.equals(event.characterBinding) || !id.equals(event.characterId)
					|| event.parent.uuid == null || !event.parent.uuid.equals(event.observation.offerUuid))
				{
					throw new IOException("authenticated offer evidence has a different partition stamp");
				}
				loadedSequences.merge(event.observation.offerUuid, event.observation.offerSeq, Math::max);
				KnownOffer known = allOffers.get(event.parent.uuid);
				if (event.parent.slot != null && (known == null || known.offerSeq < event.observation.offerSeq))
				{
					allOffers.put(event.parent.uuid, new KnownOffer(event.parent,
						OfferObservation.KIND_DEPARTED.equals(event.observation.kind), event.observation.offerSeq));
				}
			}
			highWater.putAll(loadedSequences);
			// Keep a recovered high-water mark even if every event later leaves the
			// outbox. An interrupted sequence rename is repaired before recording.
			writeSequenceCheckpoint(selectedSequences);
			outboxPath = selectedOutbox;
			sequencePath = selectedSequences;
			snapshotPath = selectedSnapshot;
			writeSnapshot();
			return true;
		}
	}

	/**
	 * Makes sure {@code directory}'s marker names this Character and key. The
	 * first publication of a marker takes the Account's lock, so two RuneLite
	 * processes cannot both create it; another process holding it is a
	 * {@link BindingBusyException}, never a wait on the client thread.
	 */
	private void bind(Path directory, String key, String id) throws IOException
	{
		Path marker = directory.resolve(MARKER_FILE);
		if (!Files.exists(marker))
		{
			Path account = accountDirectory(root, binding);
			createDirectoryDurably(account);
			try (FileChannel channel = FileChannel.open(account.resolve(MARKER_LOCK_FILE),
				StandardOpenOption.CREATE, StandardOpenOption.WRITE))
			{
				FileLock lock;
				try
				{
					lock = channel.tryLock();
				}
				catch (OverlappingFileLockException e)
				{
					lock = null;
				}
				if (lock == null)
				{
					throw new BindingBusyException();
				}
				try (FileLock ignored = lock)
				{
					if (!Files.exists(marker))
					{
						createDirectoryDurably(directory);
						writeMarker(marker, new Marker(binding, key, id));
					}
				}
			}
		}
		Marker saved = readMarker(marker);
		if (saved == null || saved.formatVersion != FORMAT_VERSION || !binding.matches(saved)
			|| !key.equals(saved.characterBinding) || !id.equals(saved.characterId))
		{
			throw new IOException("character-binding metadata has a different partition stamp");
		}
	}

	void logout()
	{
		characterBinding = null;
		characterId = null;
		outboxPath = null;
		sequencePath = null;
		snapshotPath = null;
		slots.clear();
		allOffers.clear();
		highWater.clear();
		seenEmpty.clear();
		reconciledSlots.clear();
		watches.clear();
	}

	/** The game left the logged-in session (a hop, login or lost connection): no pending wait was watched through it. */
	void interruptPlacementChecks()
	{
		watches.replaceAll((uuid, watch) -> new Watch(watch.period, null));
	}

	Path outboxPath()
	{
		return outboxPath;
	}

	/** Every Offer this partition has recorded, for the Sidebar's held-buy price. */
	List<Holdings.Fill> fills()
	{
		List<Holdings.Fill> fills = new ArrayList<>(allOffers.size());
		for (KnownOffer known : allOffers.values())
		{
			fills.add(known.fill());
		}
		return fills;
	}

	/** True once {@code slot} has been reconciled since the login; only then does it record live evidence. */
	boolean reconciled(int slot)
	{
		return reconciledSlots.contains(slot);
	}

	/**
	 * Reconciles one initialized slot at login and returns whether it is
	 * done. {@code listed} is the server's occupants of the slot, or null when
	 * the slot read has not succeeded.
	 *
	 * <p>An occupied slot continues, in order of precedence: the compatible
	 * listed Offer with the furthest progress; otherwise this device's own
	 * non-departed compatible Offer with the furthest progress; otherwise a
	 * new UUID with {@code origin=adopted}. Either way a {@code snapshot}
	 * records what the game shows, in this device's own sequence for that
	 * Offer, keeping the candidate's origin, posted time and completion time;
	 * a completion nobody saw gets no time. Every listed or local Offer in the
	 * slot that was not continued gets a {@code departed} observation with no
	 * cumulative fields, so an empty slot departs all of them; an Offer this
	 * device already recorded departing is neither continued nor departed
	 * again. Without {@code listed}, only a local continuation (and the
	 * departure of the slot's other local Offers) happens; anything else
	 * returns false and records nothing.
	 */
	boolean reconcile(int slot, GrandExchangeOffer game, List<OfferObservation.ParentOffer> listed, long atMs)
		throws IOException
	{
		if (outboxPath == null || reconciledSlots.contains(slot))
		{
			return reconciledSlots.contains(slot);
		}
		GrandExchangeOfferState state = game.getState();
		boolean occupied = state != GrandExchangeOfferState.EMPTY && activeOrTerminal(state);
		List<OfferObservation.ParentOffer> listedHere = new ArrayList<>();
		Set<String> listedUuids = new HashSet<>();
		if (listed != null)
		{
			for (OfferObservation.ParentOffer parent : listed)
			{
				KnownOffer known = allOffers.get(parent.uuid);
				if (listedUuids.add(parent.uuid) && (known == null || !known.departed))
				{
					listedHere.add(parent);
				}
			}
		}
		List<OfferObservation.ParentOffer> local = new ArrayList<>();
		for (KnownOffer known : allOffers.values())
		{
			if (!known.departed && known.parent.slot != null && known.parent.slot == slot
				&& !listedUuids.contains(known.parent.uuid))
			{
				local.add(known.parent);
			}
		}
		local.sort(java.util.Comparator.comparing(parent -> parent.uuid));
		OfferObservation.ParentOffer continued = null;
		if (occupied)
		{
			continued = SlotReconciliation.furthestCompatible(slot, game, listedHere);
			if (continued == null)
			{
				continued = SlotReconciliation.furthestCompatible(slot, game, local);
			}
		}
		if (continued == null && listed == null)
		{
			return false;
		}
		List<OfferObservation.ParentOffer> gone = new ArrayList<>(listedHere);
		gone.addAll(local);
		for (OfferObservation.ParentOffer parent : gone)
		{
			if (continued == null || !continued.uuid.equals(parent.uuid))
			{
				record(parent, OfferObservation.KIND_DEPARTED, atMs, false);
				KnownOffer known = allOffers.get(parent.uuid);
				allOffers.put(parent.uuid, new KnownOffer(known == null ? parent : known.parent, true,
					highWater.get(parent.uuid)));
			}
		}
		KnownOffer previous = slots.remove(slot);
		if (previous != null)
		{
			watches.remove(previous.parent.uuid);
		}
		if (occupied)
		{
			OfferObservation.ParentOffer parent = continued != null
				? parent(continued.uuid, continued.origin, continued.postedAtMs, slot, game, state, atMs)
				: parent(UUID.randomUUID().toString(), OfferObservation.ORIGIN_ADOPTED, null, slot, game, state, atMs);
			parent.completedAtMs = continued != null ? continued.completedAtMs : null;
			record(parent, "snapshot", atMs, true);
			KnownOffer occupant = new KnownOffer(parent, false, highWater.get(parent.uuid));
			slots.put(slot, occupant);
			allOffers.put(parent.uuid, occupant);
		}
		else
		{
			seenEmpty.add(slot);
		}
		reconciledSlots.add(slot);
		writeSnapshot();
		return true;
	}

	/** Finish a failed read's local continuation without changing its UUID or replaying its snapshot. */
	void departListedExceptCurrent(int slot, List<OfferObservation.ParentOffer> listed, long atMs)
		throws IOException
	{
		KnownOffer current = slots.get(slot);
		String continuedUuid = current == null ? null : current.parent.uuid;
		Set<String> seen = new HashSet<>();
		for (OfferObservation.ParentOffer parent : listed)
		{
			KnownOffer known = allOffers.get(parent.uuid);
			if (!seen.add(parent.uuid) || parent.uuid.equals(continuedUuid)
				|| (known != null && known.departed))
			{
				continue;
			}
			record(parent, OfferObservation.KIND_DEPARTED, atMs, false);
			allOffers.put(parent.uuid, new KnownOffer(known == null ? parent : known.parent, true,
				highWater.get(parent.uuid)));
		}
		writeSnapshot();
	}

	void observe(int slot, GrandExchangeOffer offer, boolean adopted, long atMs) throws IOException
	{
		if (outboxPath == null || offer == null || !reconciledSlots.contains(slot))
		{
			return;
		}
		GrandExchangeOfferState state = offer.getState();
		if (state != GrandExchangeOfferState.EMPTY && !activeOrTerminal(state))
		{
			return;
		}
		KnownOffer old = slots.get(slot);
		if (state == GrandExchangeOfferState.EMPTY)
		{
			if (old != null && !old.departed)
			{
				// Collection seen live: the departure carries the final
				// cumulative state.
				record(old.parent, OfferObservation.KIND_DEPARTED, atMs, true);
				old.departed = true;
				old.offerSeq = highWater.get(old.parent.uuid);
				allOffers.put(old.parent.uuid, old);
				slots.remove(slot);
				writeSnapshot();
			}
			seenEmpty.add(slot);
			return;
		}
		boolean terminal = terminal(state);
		boolean replacement = old != null && !old.departed && !old.continuedBy(offer, state);
		if (replacement)
		{
			record(old.parent, OfferObservation.KIND_DEPARTED, atMs, true);
			old.departed = true;
			old.offerSeq = highWater.get(old.parent.uuid);
			allOffers.put(old.parent.uuid, old);
		}
		if (old == null || old.departed)
		{
			boolean posted = !adopted && !replacement && seenEmpty.remove(slot);
			OfferObservation.ParentOffer parent = parent(UUID.randomUUID().toString(),
				posted ? OfferObservation.ORIGIN_POSTED : OfferObservation.ORIGIN_ADOPTED,
				posted ? atMs : null, slot, offer, state, atMs);
			if (posted && terminal)
			{
				GrandExchangeOfferState openState = buy(state)
					? GrandExchangeOfferState.BUYING : GrandExchangeOfferState.SELLING;
				record(parent(parent.uuid, parent.origin, parent.postedAtMs, slot, offer, openState, atMs),
					"posted", atMs, true);
			}
			else
			{
				record(parent, posted ? "posted" : terminal ? "terminal" : "snapshot", atMs, true);
			}
			if (posted && terminal)
			{
				record(parent, "terminal", atMs, true);
			}
			KnownOffer fresh = new KnownOffer(parent, false, highWater.get(parent.uuid));
			slots.put(slot, fresh);
			allOffers.put(parent.uuid, fresh);
			writeSnapshot();
			return;
		}
		boolean unchanged = old.sameCumulative(offer, state);
		Watch watch = watches.get(old.parent.uuid);
		if (unchanged && (watch == null || !watch.snapshotDue(atMs)))
		{
			return;
		}
		OfferObservation.ParentOffer parent = parent(old.parent.uuid, old.parent.origin,
			old.parent.postedAtMs, slot, offer, state, atMs);
		record(parent, unchanged ? "snapshot" : terminal ? "terminal" : "fill_change", atMs, true);
		KnownOffer updated = new KnownOffer(parent, false, highWater.get(parent.uuid));
		slots.put(slot, updated);
		allOffers.put(parent.uuid, updated);
		writeSnapshot();
	}

	private static long period(long atMs)
	{
		return Math.floorDiv(atMs, PERIOD_MS);
	}

	/**
	 * Appends one observation of {@code parent}. Without {@code cumulative}
	 * (a departure inferred from absence) it carries no fill or spend.
	 */
	private void record(OfferObservation.ParentOffer parent, String kind, long atMs, boolean cumulative)
		throws IOException
	{
		OfferObservation.Event event = new OfferObservation.Event();
		event.eventId = UUID.randomUUID().toString();
		event.offerUuid = parent.uuid;
		event.observedAtMs = atMs;
		event.kind = kind;
		event.qtyFilled = cumulative ? parent.qtyFilled : null;
		event.spent = cumulative ? parent.spent : null;
		event.state = parent.state;
		OfferObservationOutbox.PendingEvent pending = new OfferObservationOutbox.PendingEvent(parent, event);
		pending.formatVersion = FORMAT_VERSION;
		pending.origin = binding.origin;
		pending.userId = binding.userId;
		pending.characterBinding = characterBinding;
		pending.characterId = characterId;
		// A delivery reads the queue under the same lock, so it never sees an
		// event whose sequence is not yet in the checkpoint: an acknowledged
		// event leaving the queue cannot take the only copy of its sequence.
		// The checkpoint is merged from disk first, so a write never drops a
		// high-water mark another process (or a delivery repair) saved.
		try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(outboxPath.getParent()))
		{
			readSequenceCheckpoint(sequencePath, binding, characterBinding, characterId, false)
				.forEach((uuid, seq) -> highWater.merge(uuid, seq, Math::max));
			event.offerSeq = highWater.getOrDefault(parent.uuid, -1L) + 1;
			outbox.append(outboxPath, pending);
			highWater.put(parent.uuid, event.offerSeq);
			writeSequenceCheckpoint(sequencePath);
			recordedChanges++;
			if ("terminal".equals(kind) || OfferObservation.KIND_DEPARTED.equals(kind))
			{
				promptDeliveryChanges++;
			}
		}
		Watch watch = watches.remove(parent.uuid);
		if (!cumulative || OfferObservation.KIND_DEPARTED.equals(kind) || terminal(parent.state))
		{
			return;
		}
		if ("posted".equals(kind))
		{
			watches.put(parent.uuid, new Watch(period(atMs), parent.qtyFilled == 0 ? atMs + PLACEMENT_CHECK_MS : null));
		}
		else
		{
			watches.put(parent.uuid, watch == null ? new Watch(period(atMs), null) : watch.after(kind, atMs));
		}
	}

	/**
	 * A login may start from an unreadable checkpoint, because it merges the
	 * pending events and Offer snapshot back in; {@code strict} callers have
	 * only the queue and so must not replace one.
	 */
	private static Map<String, Long> readSequenceCheckpoint(Path path, Binding binding, String selectedCharacter,
		String selectedId, boolean strict) throws IOException
	{
		if (!Files.exists(path))
		{
			return new HashMap<>();
		}
		SequenceCheckpoint saved;
		try
		{
			saved = GSON.fromJson(Files.readString(path), SequenceCheckpoint.class);
		}
		catch (RuntimeException e)
		{
			if (strict)
			{
				throw new IOException("unreadable sequence checkpoint", e);
			}
			// The pending events and Offer snapshot still carry high-water
			// marks if a checkpoint was interrupted or corrupted.
			return new HashMap<>();
		}
		if (saved == null)
		{
			if (strict)
			{
				throw new IOException("empty sequence checkpoint");
			}
			return new HashMap<>();
		}
		if (saved.formatVersion != FORMAT_VERSION || !binding.matches(saved)
			|| !selectedCharacter.equals(saved.characterBinding) || !selectedId.equals(saved.characterId))
		{
			throw new IOException("authenticated sequence checkpoint has a different partition stamp");
		}
		return saved.sequences == null ? new HashMap<>() : new HashMap<>(saved.sequences);
	}

	private void writeSequenceCheckpoint(Path path) throws IOException
	{
		writeAtomic(path, GSON.toJson(new SequenceCheckpoint(binding, characterBinding, characterId, highWater)));
	}

	private static Path accountDirectory(Path root, Binding binding)
	{
		return root.resolve(digest(binding.origin + "\n" + binding.userId));
	}

	private static Marker readMarker(Path marker) throws IOException
	{
		try
		{
			return GSON.fromJson(Files.readString(marker), Marker.class);
		}
		catch (RuntimeException e)
		{
			throw new IOException("invalid character-binding metadata", e);
		}
	}

	/**
	 * Every Character partition of one verified Account, in Character ID
	 * order. A directory without a readable marker for exactly this identity
	 * is skipped, never read or delivered.
	 */
	static List<Partition> selectAll(Path root, String origin, String userId) throws IOException
	{
		Binding binding = new Binding(ServerOrigin.parse(origin).toString(), userId);
		Path account = accountDirectory(root, binding);
		List<Partition> result = new ArrayList<>();
		if (!Files.isDirectory(account))
		{
			return result;
		}
		try (java.util.stream.Stream<Path> children = Files.list(account))
		{
			for (Path directory : (Iterable<Path>) children::iterator)
			{
				Path marker = directory.resolve(MARKER_FILE);
				if (!Files.isRegularFile(marker))
				{
					continue;
				}
				Marker saved;
				try
				{
					saved = readMarker(marker);
				}
				catch (IOException e)
				{
					continue;
				}
				if (saved == null || saved.formatVersion != FORMAT_VERSION || !binding.matches(saved)
					|| saved.characterId == null || !saved.characterId.equals(directory.getFileName().toString())
					|| saved.characterBinding == null || !saved.characterBinding.matches("[0-9a-f]{64}"))
				{
					continue;
				}
				result.add(new Partition(binding, saved.characterBinding, saved.characterId, directory));
			}
		}
		result.sort(java.util.Comparator.comparing(partition -> partition.characterId));
		return result;
	}

	/** One Character partition's delivery files. Queue and checkpoint operations hold its file lock. */
	static final class Partition
	{
		private final Binding binding;
		private final String characterBinding;
		final String characterId;
		final Path outbox;
		final Path deadLetter;
		final Path unresolved;
		private final Path sequences;

		private Partition(Binding binding, String characterBinding, String characterId, Path directory)
		{
			this.binding = binding;
			this.characterBinding = characterBinding;
			this.characterId = characterId;
			this.outbox = directory.resolve(OUTBOX_FILE);
			this.sequences = directory.resolve(SEQUENCES_FILE);
			this.deadLetter = directory.resolve(DEAD_LETTER_FILE);
			this.unresolved = directory.resolve(UNRESOLVED_FILE);
		}

		/** True when {@code event} was recorded in exactly this partition. */
		boolean owns(OfferObservationOutbox.PendingEvent event)
		{
			return event.formatVersion != null && event.formatVersion == FORMAT_VERSION && binding.matches(event)
				&& characterBinding.equals(event.characterBinding) && characterId.equals(event.characterId)
				&& event.parent != null
				&& event.parent.uuid != null && event.parent.uuid.equals(event.observation.offerUuid);
		}

		/**
		 * Makes sure the checkpoint covers every pending sequence before any
		 * of them can be acknowledged and leave the queue. Only a crash between
		 * an append and its checkpoint leaves a gap, and a game login would
		 * repair it; this repairs it for delivery while logged out of the game.
		 */
		void coverSequences(List<OfferObservationOutbox.PendingEvent> pending) throws IOException
		{
			try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(outbox.getParent()))
			{
				Map<String, Long> saved = readSequenceCheckpoint(sequences, binding, characterBinding, characterId, true);
				Map<String, Long> covered = new HashMap<>(saved);
				for (OfferObservationOutbox.PendingEvent event : pending)
				{
					covered.merge(event.observation.offerUuid, event.observation.offerSeq, Math::max);
				}
				if (!covered.equals(saved) || !Files.exists(sequences))
				{
					writeAtomic(sequences, GSON.toJson(new SequenceCheckpoint(binding, characterBinding, characterId,
						covered)));
				}
			}
		}
	}

	private OfferObservation.ParentOffer parent(String uuid, String origin, Long postedAt,
		int slot, GrandExchangeOffer offer, GrandExchangeOfferState state, long atMs)
	{
		OfferObservation.ParentOffer parent = new OfferObservation.ParentOffer();
		parent.uuid = uuid;
		parent.origin = origin;
		parent.itemId = offer.getItemId();
		parent.itemName = itemName.apply(offer.getItemId());
		parent.buy = buy(state);
		parent.price = offer.getPrice();
		parent.qtyTotal = offer.getTotalQuantity();
		parent.qtyFilled = offer.getQuantitySold();
		parent.spent = offer.getSpent();
		parent.slot = slot;
		parent.state = state.name();
		parent.postedAtMs = postedAt;
		parent.completedAtMs = terminal(state) ? atMs : null;
		return parent;
	}

	private static boolean activeOrTerminal(GrandExchangeOfferState state)
	{
		return buy(state) || state == GrandExchangeOfferState.SELLING || state == GrandExchangeOfferState.SOLD
			|| state == GrandExchangeOfferState.CANCELLED_SELL;
	}

	private static boolean buy(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.BUYING || state == GrandExchangeOfferState.BOUGHT
			|| state == GrandExchangeOfferState.CANCELLED_BUY;
	}

	private static boolean terminal(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.BOUGHT || state == GrandExchangeOfferState.SOLD
			|| state == GrandExchangeOfferState.CANCELLED_BUY || state == GrandExchangeOfferState.CANCELLED_SELL;
	}

	private static boolean terminal(String state)
	{
		return "BOUGHT".equals(state) || "SOLD".equals(state)
			|| "CANCELLED_BUY".equals(state) || "CANCELLED_SELL".equals(state);
	}

	private void writeMarker(Path path, Marker marker) throws IOException
	{
		createDirectoryDurably(path.getParent());
		writeAtomic(path, GSON.toJson(marker));
	}

	private static void createDirectoryDurably(Path directory) throws IOException
	{
		if (Files.isDirectory(directory))
		{
			return;
		}
		Path parent = directory.getParent();
		if (parent != null)
		{
			createDirectoryDurably(parent);
		}
		try
		{
			Files.createDirectory(directory);
		}
		catch (java.nio.file.FileAlreadyExistsException e)
		{
			if (!Files.isDirectory(directory))
			{
				throw e;
			}
		}
		if (parent != null)
		{
			OfferObservationOutbox.forceDirectory(parent);
		}
	}

	private void writeSnapshot() throws IOException
	{
		Map<Integer, String> occupants = new HashMap<>();
		for (Map.Entry<Integer, KnownOffer> slot : slots.entrySet())
		{
			if (!slot.getValue().departed)
			{
				occupants.put(slot.getKey(), slot.getValue().parent.uuid);
			}
		}
		try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(snapshotPath.getParent()))
		{
			writeAtomic(snapshotPath, GSON.toJson(new OfferSnapshot(binding, characterBinding, characterId,
				new ArrayList<>(allOffers.values()), occupants)));
		}
	}

	private static void writeAtomic(Path path, String json) throws IOException
	{
		Files.createDirectories(path.getParent());
		Path temporary = Files.createTempFile(path.getParent(), "offer-evidence", ".tmp");
		try
		{
			Files.writeString(temporary, json, StandardCharsets.UTF_8);
			try (FileChannel channel = FileChannel.open(temporary, StandardOpenOption.WRITE))
			{
				channel.force(true);
			}
			try
			{
				Files.move(temporary, path, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
			}
			catch (AtomicMoveNotSupportedException e)
			{
				Files.move(temporary, path, StandardCopyOption.REPLACE_EXISTING);
			}
			OfferObservationOutbox.forceDirectory(path.getParent());
		}
		finally
		{
			Files.deleteIfExists(temporary);
		}
	}

	private static String digest(String value)
	{
		try
		{
			byte[] bytes = MessageDigest.getInstance("SHA-256").digest(value.getBytes(StandardCharsets.UTF_8));
			StringBuilder result = new StringBuilder();
			for (byte b : bytes)
			{
				result.append(String.format(Locale.ROOT, "%02x", b & 0xff));
			}
			return result.toString();
		}
		catch (NoSuchAlgorithmException e)
		{
			throw new IllegalStateException(e);
		}
	}

	private static final class Binding
	{
		final String origin;
		final String userId;

		Binding(String origin, String userId)
		{
			if (origin == null || userId == null || userId.isBlank())
			{
				throw new IllegalArgumentException("incomplete connected Offer identity");
			}
			this.origin = origin;
			this.userId = userId;
		}

		boolean matches(Marker marker)
		{
			return origin.equals(marker.origin) && userId.equals(marker.userId);
		}

		boolean matches(OfferObservationOutbox.PendingEvent event)
		{
			return origin.equals(event.origin) && userId.equals(event.userId);
		}

		boolean matches(OfferSnapshot snapshot)
		{
			return origin.equals(snapshot.origin) && userId.equals(snapshot.userId);
		}

		boolean matches(SequenceCheckpoint checkpoint)
		{
			return origin.equals(checkpoint.origin) && userId.equals(checkpoint.userId);
		}

		@Override
		public boolean equals(Object other)
		{
			if (!(other instanceof Binding))
			{
				return false;
			}
			Binding that = (Binding) other;
			return origin.equals(that.origin) && userId.equals(that.userId);
		}

		@Override
		public int hashCode()
		{
			return origin.hashCode() ^ userId.hashCode();
		}
	}

	private static final class Marker
	{
		@SerializedName("format_version")
		int formatVersion;
		String origin;
		@SerializedName("user_id")
		String userId;
		@SerializedName("character_binding")
		String characterBinding;
		@SerializedName("character_id")
		String characterId;

		Marker(Binding binding, String characterBinding, String characterId)
		{
			formatVersion = FORMAT_VERSION;
			origin = binding.origin;
			userId = binding.userId;
			this.characterBinding = characterBinding;
			this.characterId = characterId;
		}
	}

	private static final class OfferSnapshot
	{
		@SerializedName("format_version")
		int formatVersion;
		String origin;
		@SerializedName("user_id")
		String userId;
		@SerializedName("character_binding")
		String characterBinding;
		@SerializedName("character_id")
		String characterId;
		List<KnownOffer> offers;
		@SerializedName("slot_occupants")
		Map<Integer, String> slotOccupants;

		OfferSnapshot(Binding binding, String characterBinding, String characterId, List<KnownOffer> offers,
			Map<Integer, String> slotOccupants)
		{
			formatVersion = FORMAT_VERSION;
			origin = binding.origin;
			userId = binding.userId;
			this.characterBinding = characterBinding;
			this.characterId = characterId;
			this.offers = offers;
			this.slotOccupants = slotOccupants;
		}
	}

	private static final class SequenceCheckpoint
	{
		@SerializedName("format_version")
		int formatVersion;
		String origin;
		@SerializedName("user_id")
		String userId;
		@SerializedName("character_binding")
		String characterBinding;
		@SerializedName("character_id")
		String characterId;
		Map<String, Long> sequences;

		SequenceCheckpoint(Binding binding, String characterBinding, String characterId, Map<String, Long> sequences)
		{
			formatVersion = FORMAT_VERSION;
			origin = binding.origin;
			userId = binding.userId;
			this.characterBinding = characterBinding;
			this.characterId = characterId;
			this.sequences = new HashMap<>(sequences);
		}
	}

	private static final class KnownOffer
	{
		final OfferObservation.ParentOffer parent;
		boolean departed;
		@SerializedName("offer_seq")
		long offerSeq;
		final boolean terminal;

		KnownOffer(OfferObservation.ParentOffer parent, boolean departed, long offerSeq)
		{
			this.parent = parent;
			this.departed = departed;
			this.offerSeq = offerSeq;
			this.terminal = terminal(parent.state);
		}

		Holdings.Fill fill()
		{
			return Holdings.Fill.of(parent.itemId, parent.uuid, parent.buy, parent.price, parent.qtyFilled,
				!departed && !terminal, parent.completedAtMs, parent.postedAtMs);
		}

		boolean matches(GrandExchangeOffer offer, GrandExchangeOfferState state)
		{
			return parent.itemId == offer.getItemId() && parent.buy == buy(state)
				&& parent.price == offer.getPrice() && parent.qtyTotal == offer.getTotalQuantity();
		}

		/** The slot still holds this Offer: a terminal Offer never becomes active again. */
		boolean continuedBy(GrandExchangeOffer offer, GrandExchangeOfferState state)
		{
			return matches(offer, state) && (!terminal || PartitionedOfferEvidence.terminal(state));
		}

		boolean sameCumulative(GrandExchangeOffer offer, GrandExchangeOfferState state)
		{
			return parent.qtyFilled == offer.getQuantitySold() && parent.spent == offer.getSpent()
				&& parent.state.equals(state.name());
		}
	}
}
