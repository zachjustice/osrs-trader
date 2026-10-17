package com.flipcopilot.offers;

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
 * lists what it believes is there, and this device knows the Offers it
 * recorded there. A slot records live evidence only once reconciled. EMPTY is
 * slot evidence only when a live offer callback delivers it while logged in:
 * the client clears its slots while logging in or hopping and resends them
 * over the next ticks, so an EMPTY login or polled slot says nothing.
 *
 * <p>The character key is whatever the plugin passes to {@link #login}:
 * {@code FlipCopilotPlugin.characterIdentity}, the account hash
 * ({@code account:<hash>}) with the username as the fallback when there is no
 * hash. The first key bound under an Account is saved in an account marker;
 * each Linked device keeps its own evidence partition and marker. A later
 * login with another key is a {@link #mismatch}
 * and binds nothing. A partition bound by username before the account-hash
 * change therefore mismatches the hash key. That is safe and deliberate: the
 * rejected recording login does not rewrite, migrate, relabel or assign that
 * evidence to another character. Delivery remains separate: a connected
 * original Account and Linked device can read, checkpoint and drain its
 * already queued evidence under that binding. The old key still opens the
 * partition. There is no rebinding: another character records only under
 * another Account, through Log out and Connect. {@code OfferTrackerTest} pins
 * this.
 *
 * <p>{@link #select} and {@link Partition} are the exception to the client
 * thread: {@link EvidenceDelivery} uses them on its own thread to find and
 * drain a partition from the connected identity alone. They share the queue
 * with this recorder only under {@link OfferObservationOutbox#LOCK}.
 * Recording and delivery triggers are separate: every observation is durable,
 * but only terminal and departed observations advance {@link #promptDeliveryChanges()}.
 * Posting, continuing fills and ordinary snapshots wait for scheduled batching;
 * reconciliation uses {@link #recordedChanges()} to deliver discovered history promptly.
 */
final class PartitionedOfferEvidence
{
	private static final int FORMAT_VERSION = 1;
	private static final String MARKER_FILE = "character-binding.json";
	private static final String ACCOUNT_MARKER_FILE = "account-character-binding.json";
	private static final String ACCOUNT_LOCK_FILE = "account-character-binding.lock";
	private static final String OUTBOX_FILE = "offer-observations.outbox.jsonl";
	private static final String SEQUENCES_FILE = "offer-observation-sequences.json";
	private static final String DEAD_LETTER_FILE = "offer-observations.dead-letter.jsonl";
	private static final String UNRESOLVED_FILE = "offer-observations.unresolved.jsonl";
	private static final Gson GSON = new Gson();
	private final OfferObservationOutbox outbox = new OfferObservationOutbox();
	private final Path root;
	private final IntFunction<String> itemName;
	private Binding binding;
	private String characterBinding;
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
	private boolean mismatch;

	/** A second client is still deciding this Account's character; retry later. */
	static final class BindingBusyException extends IOException
	{
	}

	PartitionedOfferEvidence(Path root, IntFunction<String> itemName)
	{
		this.root = root;
		this.itemName = itemName;
	}

	void connected(String origin, String userId, String deviceId)
	{
		Binding next = new Binding(ServerOrigin.parse(origin).toString(), userId, deviceId);
		if (!next.equals(binding))
		{
			binding = next;
			logout();
		}
	}

	boolean login(String character) throws IOException
	{
		logout();
		if (binding == null || character == null || character.trim().isEmpty())
		{
			return false;
		}
		// A name is local identity only. Neither the raw name nor its hash is
		// placed on an HTTP request by this recorder.
		String selectedCharacter = digest(character.trim().toLowerCase(Locale.ROOT));
		Path accountDirectory = accountDirectory(root, binding);
		Path selectedOutbox = accountDirectory.resolve(selectedCharacter).resolve(OUTBOX_FILE);
		Path selectedSequences = accountDirectory.resolve(selectedCharacter).resolve(SEQUENCES_FILE);
		Path selectedSnapshot = accountDirectory.resolve(selectedCharacter).resolve("offers.json");
		Path marker = accountDirectory.resolve(MARKER_FILE);
		if (!bindCharacter(accountDirectory, marker, selectedCharacter))
		{
			return false;
		}
		createDirectoryDurably(selectedOutbox.getParent());

		Map<String, Long> loadedSequences = readSequenceCheckpoint(selectedSequences, selectedCharacter);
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
				|| !selectedCharacter.equals(saved.characterBinding) || saved.offers == null)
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
				|| !binding.matches(event) || !selectedCharacter.equals(event.characterBinding)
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
		writeSequenceCheckpoint(selectedSequences, selectedCharacter);
		characterBinding = selectedCharacter;
		outboxPath = selectedOutbox;
		sequencePath = selectedSequences;
		snapshotPath = selectedSnapshot;
		writeSnapshot();
		mismatch = false;
		return true;
	}

	private boolean bindCharacter(Path accountDirectory, Path marker, String selectedCharacter) throws IOException
	{
		Path accountMarker = root.resolve(digest(binding.origin + "\n" + binding.userId))
			.resolve(ACCOUNT_MARKER_FILE);
		// The stable file lock serializes processes and survives atomic marker replacement.
		// A busy lock must leave the client thread free to retry later.
		createDirectoryDurably(accountMarker.getParent());
		Path lockPath = accountMarker.getParent().toRealPath().resolve(ACCOUNT_LOCK_FILE);
		try (FileChannel channel = FileChannel.open(lockPath, StandardOpenOption.CREATE, StandardOpenOption.WRITE))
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
				if (Files.exists(marker))
				{
					Marker saved = readMarker(marker);
					if (saved == null || saved.formatVersion != FORMAT_VERSION || !binding.matches(saved)
						|| !selectedCharacter.equals(saved.characterBinding))
					{
						mismatch = true;
						return false;
					}
				}
				if (Files.exists(accountMarker))
				{
					AccountMarker saved = readAccountMarker(accountMarker);
					if (saved == null || saved.formatVersion != FORMAT_VERSION
						|| !binding.origin.equals(saved.origin) || !binding.userId.equals(saved.userId)
						|| !selectedCharacter.equals(saved.characterBinding))
					{
						mismatch = true;
						return false;
					}
				}
				else
				{
					// Older installations have only device markers. Inspect all of them before
					// establishing the Account binding; a conflict or unreadable marker
					// cannot be silently claimed by the new device.
					if (Files.exists(root))
					{
						try (java.util.stream.Stream<Path> children = Files.list(root))
						{
							for (Path child : (Iterable<Path>) children::iterator)
							{
								Path old = child.resolve(MARKER_FILE);
								if (!Files.exists(old))
								{
									continue;
								}
								Marker saved = readMarker(old);
								if (saved == null || saved.formatVersion != FORMAT_VERSION || saved.origin == null
									|| saved.userId == null || saved.deviceId == null || saved.characterBinding == null
									|| !old.equals(accountDirectory(root, new Binding(saved.origin, saved.userId, saved.deviceId))
										.resolve(MARKER_FILE)))
								{
									throw new IOException("invalid existing character-binding metadata");
								}
								if (binding.origin.equals(saved.origin) && binding.userId.equals(saved.userId)
									&& !selectedCharacter.equals(saved.characterBinding))
								{
									mismatch = true;
									return false;
								}
							}
						}
					}
					writeAtomic(accountMarker, GSON.toJson(new AccountMarker(binding, selectedCharacter)));
				}
				// All components, including character, are selected before this read.
				if (Files.exists(marker))
				{
					Marker saved = readMarker(marker);
					if (saved == null || saved.formatVersion != FORMAT_VERSION || !binding.matches(saved)
						|| !selectedCharacter.equals(saved.characterBinding))
					{
						mismatch = true;
						return false;
					}
				}
				else
				{
					writeMarker(marker, new Marker(binding, selectedCharacter));
				}
				return true;
			}
		}
	}

	void logout()
	{
		characterBinding = null;
		outboxPath = null;
		sequencePath = null;
		snapshotPath = null;
		slots.clear();
		allOffers.clear();
		highWater.clear();
		seenEmpty.clear();
		reconciledSlots.clear();
		mismatch = false;
	}

	boolean mismatch()
	{
		return mismatch;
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
		slots.remove(slot);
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
		if (old.sameCumulative(offer, state))
		{
			return;
		}
		OfferObservation.ParentOffer parent = parent(old.parent.uuid, old.parent.origin,
			old.parent.postedAtMs, slot, offer, state, atMs);
		record(parent, terminal ? "terminal" : "fill_change", atMs, true);
		KnownOffer updated = new KnownOffer(parent, false, highWater.get(parent.uuid));
		slots.put(slot, updated);
		allOffers.put(parent.uuid, updated);
		writeSnapshot();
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
		event.offerSeq = highWater.getOrDefault(parent.uuid, -1L) + 1;
		event.observedAtMs = atMs;
		event.kind = kind;
		event.qtyFilled = cumulative ? parent.qtyFilled : null;
		event.spent = cumulative ? parent.spent : null;
		event.state = parent.state;
		OfferObservationOutbox.PendingEvent pending = new OfferObservationOutbox.PendingEvent(parent, event, binding.deviceId);
		pending.formatVersion = FORMAT_VERSION;
		pending.origin = binding.origin;
		pending.userId = binding.userId;
		pending.deviceId = binding.deviceId;
		pending.characterBinding = characterBinding;
		// A delivery reads the queue under the same lock, so it never sees an
		// event whose sequence is not yet in the checkpoint: an acknowledged
		// event leaving the queue cannot take the only copy of its sequence.
		synchronized (OfferObservationOutbox.LOCK)
		{
			outbox.append(outboxPath, pending);
			highWater.put(parent.uuid, event.offerSeq);
			writeSequenceCheckpoint(sequencePath, characterBinding);
			recordedChanges++;
			if ("terminal".equals(kind) || OfferObservation.KIND_DEPARTED.equals(kind))
			{
				promptDeliveryChanges++;
			}
		}
	}

	private Map<String, Long> readSequenceCheckpoint(Path path, String selectedCharacter) throws IOException
	{
		return readSequenceCheckpoint(path, binding, selectedCharacter, false);
	}

	/**
	 * A login may start from an unreadable checkpoint, because it merges the
	 * pending events and Offer snapshot back in; {@code strict} callers have
	 * only the queue and so must not replace one.
	 */
	private static Map<String, Long> readSequenceCheckpoint(Path path, Binding binding, String selectedCharacter,
		boolean strict) throws IOException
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
			|| !selectedCharacter.equals(saved.characterBinding))
		{
			throw new IOException("authenticated sequence checkpoint has a different partition stamp");
		}
		return saved.sequences == null ? new HashMap<>() : new HashMap<>(saved.sequences);
	}

	private void writeSequenceCheckpoint(Path path, String selectedCharacter) throws IOException
	{
		writeAtomic(path, GSON.toJson(new SequenceCheckpoint(binding, selectedCharacter, highWater)));
	}

	private static Path accountDirectory(Path root, Binding binding)
	{
		return root.resolve(digest(binding.origin + "\n" + binding.userId + "\n" + binding.deviceId));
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

	private static AccountMarker readAccountMarker(Path marker) throws IOException
	{
		try
		{
			return GSON.fromJson(Files.readString(marker), AccountMarker.class);
		}
		catch (RuntimeException e)
		{
			throw new IOException("invalid account character-binding metadata", e);
		}
	}

	/**
	 * The partition recorded under one verified identity, chosen without a
	 * game login: delivery needs only the Account and Linked device, and the
	 * Account directory is bound to one character. Null when this identity
	 * has recorded nothing. A marker stamped for another identity is an
	 * error, so nothing in that directory is read or delivered.
	 */
	static Partition select(Path root, String origin, String userId, String deviceId) throws IOException
	{
		Binding binding = new Binding(ServerOrigin.parse(origin).toString(), userId, deviceId);
		Path account = accountDirectory(root, binding);
		Path marker = account.resolve(MARKER_FILE);
		if (!Files.exists(marker))
		{
			return null;
		}
		Marker saved = readMarker(marker);
		if (saved == null || saved.formatVersion != FORMAT_VERSION || !binding.matches(saved)
			|| saved.characterBinding == null || !saved.characterBinding.matches("[0-9a-f]{64}"))
		{
			throw new IOException("character-binding metadata has a different partition stamp");
		}
		return new Partition(binding, saved.characterBinding, account.resolve(saved.characterBinding));
	}

	/**
	 * One partition's delivery files. Every method that touches the queue is
	 * called with {@link OfferObservationOutbox#LOCK} held by the caller or
	 * takes it itself.
	 */
	static final class Partition
	{
		private final Binding binding;
		private final String characterBinding;
		final Path outbox;
		final Path deadLetter;
		final Path unresolved;
		private final Path sequences;

		private Partition(Binding binding, String characterBinding, Path directory)
		{
			this.binding = binding;
			this.characterBinding = characterBinding;
			this.outbox = directory.resolve(OUTBOX_FILE);
			this.sequences = directory.resolve(SEQUENCES_FILE);
			this.deadLetter = directory.resolve(DEAD_LETTER_FILE);
			this.unresolved = directory.resolve(UNRESOLVED_FILE);
		}

		/** The detected game identity must be the one that recorded this queue. */
		boolean belongsTo(String recordingKey)
		{
			return recordingKey != null && characterBinding.equals(digest(recordingKey.trim().toLowerCase(Locale.ROOT)));
		}

		/** True when {@code event} was recorded in exactly this partition. */
		boolean owns(OfferObservationOutbox.PendingEvent event)
		{
			return event.formatVersion != null && event.formatVersion == FORMAT_VERSION && binding.matches(event)
				&& characterBinding.equals(event.characterBinding) && event.parent != null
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
			Map<String, Long> saved = readSequenceCheckpoint(sequences, binding, characterBinding, true);
			Map<String, Long> covered = new HashMap<>(saved);
			for (OfferObservationOutbox.PendingEvent event : pending)
			{
				covered.merge(event.observation.offerUuid, event.observation.offerSeq, Math::max);
			}
			if (!covered.equals(saved) || !Files.exists(sequences))
			{
				writeAtomic(sequences, GSON.toJson(new SequenceCheckpoint(binding, characterBinding, covered)));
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
		writeAtomic(snapshotPath, GSON.toJson(new OfferSnapshot(binding, characterBinding,
			new ArrayList<>(allOffers.values()), occupants)));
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
		final String deviceId;

		Binding(String origin, String userId, String deviceId)
		{
			if (origin == null || userId == null || userId.isBlank()
				|| deviceId == null || deviceId.isBlank())
			{
				throw new IllegalArgumentException("incomplete connected Offer identity");
			}
			this.origin = origin;
			this.userId = userId;
			this.deviceId = deviceId;
		}

		boolean matches(Marker marker)
		{
			return origin.equals(marker.origin) && userId.equals(marker.userId) && deviceId.equals(marker.deviceId);
		}

		boolean matches(OfferObservationOutbox.PendingEvent event)
		{
			return origin.equals(event.origin) && userId.equals(event.userId) && deviceId.equals(event.deviceId);
		}

		boolean matches(OfferSnapshot snapshot)
		{
			return origin.equals(snapshot.origin) && userId.equals(snapshot.userId)
				&& deviceId.equals(snapshot.deviceId);
		}

		boolean matches(SequenceCheckpoint checkpoint)
		{
			return origin.equals(checkpoint.origin) && userId.equals(checkpoint.userId)
				&& deviceId.equals(checkpoint.deviceId);
		}

		@Override
		public boolean equals(Object other)
		{
			if (!(other instanceof Binding))
			{
				return false;
			}
			Binding that = (Binding) other;
			return origin.equals(that.origin) && userId.equals(that.userId) && deviceId.equals(that.deviceId);
		}

		@Override
		public int hashCode()
		{
			return origin.hashCode() ^ userId.hashCode() ^ deviceId.hashCode();
		}
	}

	private static final class Marker
	{
		@SerializedName("format_version")
		int formatVersion;
		String origin;
		@SerializedName("user_id")
		String userId;
		@SerializedName("device_id")
		String deviceId;
		@SerializedName("character_binding")
		String characterBinding;

		Marker(Binding binding, String characterBinding)
		{
			formatVersion = FORMAT_VERSION;
			origin = binding.origin;
			userId = binding.userId;
			deviceId = binding.deviceId;
			this.characterBinding = characterBinding;
		}
	}

	private static final class AccountMarker
	{
		@SerializedName("format_version")
		int formatVersion;
		String origin;
		@SerializedName("user_id")
		String userId;
		@SerializedName("character_binding")
		String characterBinding;

		AccountMarker(Binding binding, String characterBinding)
		{
			formatVersion = FORMAT_VERSION;
			origin = binding.origin;
			userId = binding.userId;
			this.characterBinding = characterBinding;
		}
	}

	private static final class OfferSnapshot
	{
		@SerializedName("format_version")
		int formatVersion;
		String origin;
		@SerializedName("user_id")
		String userId;
		@SerializedName("device_id")
		String deviceId;
		@SerializedName("character_binding")
		String characterBinding;
		List<KnownOffer> offers;
		@SerializedName("slot_occupants")
		Map<Integer, String> slotOccupants;

		OfferSnapshot(Binding binding, String characterBinding, List<KnownOffer> offers,
			Map<Integer, String> slotOccupants)
		{
			formatVersion = FORMAT_VERSION;
			origin = binding.origin;
			userId = binding.userId;
			deviceId = binding.deviceId;
			this.characterBinding = characterBinding;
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
		@SerializedName("device_id")
		String deviceId;
		@SerializedName("character_binding")
		String characterBinding;
		Map<String, Long> sequences;

		SequenceCheckpoint(Binding binding, String characterBinding, Map<String, Long> sequences)
		{
			formatVersion = FORMAT_VERSION;
			origin = binding.origin;
			userId = binding.userId;
			deviceId = binding.deviceId;
			this.characterBinding = characterBinding;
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
			this.terminal = "BOUGHT".equals(parent.state) || "SOLD".equals(parent.state)
				|| "CANCELLED_BUY".equals(parent.state) || "CANCELLED_SELL".equals(parent.state);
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
