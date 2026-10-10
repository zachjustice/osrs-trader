package com.flipcopilot.offers;

import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.SessionView;
import com.flipcopilot.highlight.LastBuyPriceCache;
import java.io.IOException;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executor;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;
import java.util.function.LongSupplier;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.ItemComposition;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GameTick;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;
import net.runelite.client.game.ItemManager;

/**
 * Builds Flip Copilot's own GE offer history, replacing the plugin's prior
 * dependency on the separate "Flipping Utilities" plugin's JSON dump. Tracks
 * every offer across all 8 slots (not just Flip Copilot's own suggestions),
 * matching what the Python side's FIFO matching (flip/tradelog/matching.py)
 * assumes: full account history.
 *
 * Per slot, a new {@link TrackedOffer} (with a fresh uuid) is created the
 * first time that slot is seen in a non-EMPTY state; the same uuid is reused
 * for every later update to that offer. The compact parent history keeps its
 * original post+terminal behavior, while every observed cumulative fill,
 * spent, or state change is appended separately to the durable observation
 * outbox. Repeated identical callbacks are suppressed. These are client
 * observation times, not exact game-server trade timestamps.
 *
 * On startup/login, {@link #adoptActiveOffers()} snapshots any offer already
 * active in a slot before this tracker started watching it, with an unknown
 * (null) posted time -- the same tolerance flip/tradelog/matching.py already
 * documents for Flipping Utilities' own ~15% missing tradeStartedAt case.
 *
 * Two rules keep that adoption honest, because "did I watch this offer get
 * placed" cannot be answered by which callback happened to see it first:
 *
 * 1. A slot earns a real posted time only once this tracker has SEEN it
 *    empty ({@code slotsSeenEmpty}). Login delivers
 *    GrandExchangeOfferChanged for offers that were already on the book,
 *    and that callback is the "I watched this" path -- so without this rule
 *    an hour-old offer gets stamped with the login time whenever its event
 *    beats {@link #adoptActiveOffers()} to the slot. Which one wins is a
 *    race, so roughly 9% of recorded offers historically carried a
 *    fabricated posted time.
 *
 * 2. An offer already on the book keeps the uuid a previous session gave
 *    it, recovered from the loaded history by {@link #reattach}. The uuid
 *    otherwise lives only in {@code tracked}, which a client restart wipes
 *    -- so one real order became two rows, and the pre-restart row froze at
 *    whatever partial state it last held, forever claiming to be an open
 *    offer with 0 filled.
 *
 * Thread-confinement: like every other RuneLite event-driven collaborator in
 * this plugin, `startUp()`/`shutDown()` and all {@code @Subscribe} callbacks
 * run on the single client thread, so `tracked`, `model`, and
 * `appendsSinceCompaction` are only ever touched there and need no
 * synchronization. Compact parent-history writes move to
 * {@link #writeExecutor}; their model is serialized on the client thread first
 * so the background write cannot race a later mutation. The observation
 * outbox is the deliberate exception: its short append and fsync complete on
 * the client thread before a callback returns, closing the crash window before
 * delivery.
 *
 * With a Server origin set, {@link PartitionedOfferEvidence} owns recording.
 * This tracker does not load, append, compact or drain its legacy files in
 * that mode. Recording starts only after a connected session and a genuine
 * game login select the complete local partition, or when a session connects
 * while already in the game ({@link #connectedInGame}). That start, and
 * nothing else (not a world hop, a delivery or a repeated authentication
 * result for the same identity), starts a bounded delivery and
 * then a {@link SlotReader} read, and each slot records live evidence once
 * {@link SlotReconciliation} has reconciled it. A mid-game start replays each
 * slot's latest live callback since the login or hop, so it never reads the
 * client's slot array either, and a callback delivered while the game is not
 * logged in is a loading placeholder and is not kept. A slot with no such
 * callback (after a hop, or because the plugin was enabled mid-session) stays
 * uninitialized until one arrives. Tests: {@code LoginReconciliationTest}
 * (reconciliation) and {@code OfferTrackerTest} (tracker state).
 * Normal callbacks durably record every change; only finishing, cancelling,
 * collecting or replacing an Offer requests prompt delivery. Posting and
 * continuing partial fills accumulate until the next UTC five-minute upload
 * or another delivery trigger. Reconciliation delivers any discovered history
 * promptly, including fills. Unchanged callbacks request no delivery.
 *
 * Two-tier write model (avoids rewriting the entire account history on every
 * single parent event): every post/terminal parent update, including the one
 * that crosses a compaction threshold, first appends one line to {@link OfferHistoryWal}
 * (`trades.wal.jsonl`) -- O(1), fsynced. Only every
 * {@link #COMPACT_EVERY_N_EVENTS}th event serializes the full `model` and
 * rewrites the `trades.json` snapshot via {@link OfferHistoryFile}.
 * `register()` replays WAL entries left after a crash or an incomplete exit
 * compaction. {@link #flushBeforeExit} attempts one final compaction on plugin
 * disable or window close, but waits only for a bounded time; the write may
 * still be running when it returns. WAL replay recovers any entries not yet
 * reflected in `trades.json`. Replay is safe to repeat
 * since `PluginJson.upsert` is idempotent, keyed by uuid.
 *
 * {@link OfferPusher}'s outbox is a separate durability boundary. Offer
 * callbacks never push. On each UTC five-minute boundary, {@link #onGameTick}
 * snapshots every active slot on RuneLite's client thread, then schedules one
 * cross-offer outbox drain. Offer-history compaction never touches that queue.
 */
@Slf4j
@Singleton
public class OfferTracker
{
	// Every event appends to the WAL; only every Nth one triggers a full
	// trades.json rewrite. Persisted events are already only post+terminal
	// per offer (~2 per completed flip), so this bounds trades.json
	// staleness to roughly 10 completed flips between compactions.
	private static final int COMPACT_EVERY_N_EVENTS = 20;
	// The exit checkpoint's compaction and final push share this, inside the
	// ten seconds RuneLite waits on ClientShutdown before it exits. It limits
	// waits and whether another phase starts; see flushBeforeExit.
	static final Duration EXIT_FLUSH_BUDGET = Duration.ofSeconds(8);

	static final long OBSERVATION_GRID_MS = TimeUnit.MINUTES.toMillis(5);

	private final Client client;
	private final ItemManager itemManager;
	private final OfferHistoryFile historyFile;
	private final OfferHistoryWal wal;
	private final OfferPusher pusher;
	private final LastBuyPriceCache lastBuyPriceCache;
	// Package-private for the same deterministic filesystem-failure seams as
	// livePath and walPath below.
	OfferObservationSequences sequenceFile = new OfferObservationSequences();

	// Package-private (not final) so tests can point this at a temp file
	// instead of the real ~/.runelite/flipcopilot/trades.json.
	Path livePath = OfferHistoryFile.defaultLivePath();

	// Package-private, same reason as livePath.
	Path walPath = OfferHistoryWal.defaultPath();
	Path sequencePath = OfferObservationSequences.defaultPath();
	LongSupplier clock = System::currentTimeMillis;
	// Monotonic source for the exit checkpoint's deadline; tests advance it
	// instead of sleeping.
	LongSupplier nanoClock = System::nanoTime;

	// Package-private so tests can seed/inspect it without going through a
	// real Client via register()/adoptActiveOffers().
	OfferHistoryFile.PluginJson model = new OfferHistoryFile.PluginJson();

	// Package-private so tests can substitute a synchronous executor (e.g.
	// Runnable::run) instead of RuneLite's real background executor.
	Executor writeExecutor;

	private final Map<Integer, TrackedOffer> tracked = new HashMap<>();
	// Slots this tracker has observed EMPTY during THIS session. Only a slot
	// in here can produce a live posted time -- see the class doc, rule 1.
	private final Set<Integer> slotsSeenEmpty = new HashSet<>();
	private final Map<String, Long> lastObservationSequences = new HashMap<>();
	// Serializes the small interval between a client-thread outbox append and
	// the write-executor drain that could otherwise send it before its sequence
	// high-water mark reaches disk.
	private final Object observationDispatchLock = new Object();
	private final List<TrackedOffer.DeferredObservation> deferredAfterEmpty = new ArrayList<>();
	private volatile boolean sequencePersistenceRequired;
	// The buy price of each item the operator still holds part of a buy of
	// (see Holdings). Recomputed on the client thread after every offer
	// change and history load, and published as an immutable map because
	// the Sidebar reads it on the EDT through heldBuyPrice().
	private volatile Map<Integer, Long> heldBuyPrices = Map.of();
	private int appendsSinceCompaction;
	private long lastObservationBoundaryMs = Long.MIN_VALUE;
	private volatile PartitionedOfferEvidence authenticatedEvidence;
	private volatile String[] connectedPartition;
	private volatile String[] recordingPartition;
	private volatile boolean authenticatedMode;
	private volatile EvidenceDelivery evidenceDelivery;
	private volatile SlotReader slotReader;
	// The login's slot read, cancelled by anything that ends that login's
	// recording. The reconciliation itself is client-thread-only.
	private volatile Scheduler.Cancellable slotRead;
	private SlotReconciliation reconciliation;
	// Each slot's latest live callback since the last login or hop, recorded
	// or not, so a Connect made in the game can reconcile without waiting for
	// every slot to change. Client-thread-only.
	private final GrandExchangeOffer[] liveSlots = new GrandExchangeOffer[SlotReconciliation.SLOTS];

	@Inject
	public OfferTracker(Client client, ItemManager itemManager, OfferHistoryFile historyFile, OfferHistoryWal wal, ScheduledExecutorService executor, OfferPusher pusher, LastBuyPriceCache lastBuyPriceCache)
	{
		this.client = client;
		this.itemManager = itemManager;
		this.historyFile = historyFile;
		this.wal = wal;
		this.writeExecutor = executor;
		this.pusher = pusher;
		this.lastBuyPriceCache = lastBuyPriceCache;
	}

	/**
	 * Registers a listener for "the server has accepted some offers", so a
	 * consumer of `flip web`'s derived views (the Sidebar's Stats card) can
	 * refetch exactly when there is something new to see, instead of polling
	 * or guessing how long a push takes. Set it before {@link #register}.
	 */
	public void setOnOffersPushed(Runnable listener)
	{
		if (pusher != null)
		{
			pusher.setOnBatchPushed(listener);
		}
	}

	/** Selects authenticated storage before register can read any legacy file. */
	public void configureAuthenticated(Path root)
	{
		recordingPartition = null;
		connectedPartition = null;
		authenticatedEvidence = new PartitionedOfferEvidence(root, this::resolveItemName);
		heldBuyPrices = Map.of();
		authenticatedMode = true;
	}

	/** Restores the existing loopback history when the server address is cleared. */
	public void useLocalMode()
	{
		if (!authenticatedMode)
		{
			return;
		}
		connectedPartition = null;
		recordingPartition = null;
		cancelSlotRead();
		authenticatedEvidence.logout();
		authenticatedMode = false;
		loadModel();
		loadObservationState();
		tracked.clear();
		slotsSeenEmpty.clear();
		deferredAfterEmpty.clear();
		lastObservationBoundaryMs = floorBoundary(clock.getAsLong());
		if (client != null)
		{
			adoptActiveOffers();
		}
	}

	/**
	 * Delivers each partition's evidence in authenticated mode: a newly
	 * connected identity and every game logout start a pass. Null stops it.
	 */
	public void setEvidenceDelivery(EvidenceDelivery delivery)
	{
		evidenceDelivery = delivery;
	}

	/**
	 * Reads the server's Slot occupancy for login reconciliation in
	 * authenticated mode. Without one, a login continues only this device's
	 * own Offers and adopts or departs nothing.
	 */
	public void setSlotReader(SlotReader reader)
	{
		slotReader = reader;
	}

	/**
	 * EDT. Routes one Plugin session snapshot. A connected identity goes to
	 * {@link #connected}. An in-place renewal of the connected identity
	 * ({@link SessionView#renewing()}) changes nothing: recording goes on into
	 * the same partition, and delivery and a slot read in progress wait without
	 * sending because the session hands out no bearer, so the successor is not a
	 * new identity and reads no slots again. Anything else disconnects. True
	 * only for a newly connected identity.
	 */
	public boolean sessionChanged(SessionView view)
	{
		if (view.phase() == SessionView.Phase.CONNECTED)
		{
			return connected(view.origin(), view.accountId(), view.deviceId());
		}
		String[] current = connectedPartition;
		if (view.renewing() && current != null && Objects.equals(current[0], view.origin())
			&& Objects.equals(current[1], view.accountId()) && Objects.equals(current[2], view.deviceId()))
		{
			return false;
		}
		disconnected();
		return false;
	}

	/**
	 * The EDT publishes only the verified connected identity; disk I/O stays on
	 * the client thread. A newly connected identity starts delivering its own
	 * partition at once, logged in to the game or not. True only for a newly
	 * connected identity: recording waits for {@link #characterLogin}, which
	 * the caller must make itself when the game is already logged in.
	 */
	public boolean connected(String origin, String userId, String deviceId)
	{
		String[] current = connectedPartition;
		if (current != null && Objects.equals(current[0], origin)
			&& Objects.equals(current[1], userId) && Objects.equals(current[2], deviceId))
		{
			return false;
		}
		recordingPartition = null;
		connectedPartition = new String[]{origin, userId, deviceId};
		cancelSlotRead();
		deliverEvidence();
		return true;
	}

	/**
	 * Client thread. A Connect made while already in the game, which no login
	 * transition follows: starts recording as {@link #characterLogin} does,
	 * then replays each slot's latest live callback since the login or hop
	 * into its reconciliation. A slot with none (after a hop, or a Plugin
	 * enabled mid-session) stays uninitialized until its next callback, so the
	 * Connect does not make all eight available. Does nothing while a login is
	 * already recording, so a repeated Connect never restarts recording.
	 */
	public void connectedInGame(String character)
	{
		if (isRecording())
		{
			return;
		}
		characterLogin(character);
		long now = clock.getAsLong();
		for (int slot = 0; slot < liveSlots.length && isRecording(); slot++)
		{
			if (liveSlots[slot] != null)
			{
				handleOfferChangeAt(slot, liveSlots[slot], false, now);
			}
		}
	}

	/** True while a login is recording into the connected partition. */
	public boolean isRecording()
	{
		String[] recording = recordingPartition;
		return recording != null && recording == connectedPartition;
	}

	public void disconnected()
	{
		connectedPartition = null;
		recordingPartition = null;
		cancelSlotRead();
	}

	/**
	 * Called only for a real game login, never for a world hop (and by
	 * {@link #connectedInGame}). The slots the client holds at this moment are
	 * loading placeholders, so none is read: each slot is initialized by its
	 * first live callback.
	 */
	public void characterLogin(String character)
	{
		cancelSlotRead();
		reconciliation = null;
		if (!authenticatedMode || connectedPartition == null)
		{
			log.info("Authenticated Offer evidence not started: authenticated={}, connected={}",
				authenticatedMode, connectedPartition != null);
			return;
		}
		String[] selected = connectedPartition;
		try
		{
			authenticatedEvidence.connected(selected[0], selected[1], selected[2]);
			if (authenticatedEvidence.login(character))
			{
				recordingPartition = selected;
				log.info("Authenticated Offer evidence started; reconciling slots");
				refreshHoldings();
				reconcileSlots(selected);
			}
			else
			{
				log.info("Authenticated Offer evidence not started: character known={}, mismatch={}",
					character != null && !character.trim().isEmpty(), authenticatedEvidence.mismatch());
			}
		}
		catch (IOException | IllegalArgumentException e)
		{
			log.warn("Failed to bind authenticated Offer evidence: {}", e.toString());
			authenticatedEvidence.logout();
			recordingPartition = null;
		}
	}

	/**
	 * Starts this login's reconciliation: a bounded delivery of the
	 * partition's pending evidence that nothing waits on, then the slot
	 * read, whose answer comes back on the client thread.
	 */
	private void reconcileSlots(String[] partition)
	{
		SlotReconciliation pass = new SlotReconciliation(authenticatedEvidence);
		reconciliation = pass;
		deliverEvidence();
		SlotReader reader = slotReader;
		if (reader == null)
		{
			applyReconciliation(pass, partition, () -> pass.slotsReadFailed(clock.getAsLong()));
			return;
		}
		Scheduler.Cancellable read = reader.read(partition[0], partition[1], partition[2], new SlotReader.Listener()
		{
			@Override
			public void onSlots(OfferObservation.SlotsResponse view)
			{
				applyReconciliation(pass, partition, () -> pass.slotsRead(view, clock.getAsLong()));
			}

			@Override
			public void onFailure()
			{
				applyReconciliation(pass, partition, () -> pass.slotsReadFailed(clock.getAsLong()));
			}
		});
		slotRead = read;
		// The EDT changes the connected identity first and cancels second, so
		// a change it made while this read started is seen here.
		if (connectedPartition != partition)
		{
			cancelSlotRead();
		}
	}

	private interface EvidenceStep
	{
		void run() throws IOException;
	}

	/** Client thread. Applies a step of {@code pass} only while its login is still the one recording. */
	private void applyReconciliation(SlotReconciliation pass, String[] partition, EvidenceStep step)
	{
		if (reconciliation != pass || recordingPartition != partition || connectedPartition != partition)
		{
			return;
		}
		try
		{
			if (client != null && client.getGameState() != GameState.LOGGED_IN)
			{
				pass.clearGameSnapshots();
			}
			long before = authenticatedEvidence.recordedChanges();
			step.run();
			if (before != authenticatedEvidence.recordedChanges()) deliverEvidence();
			if (pass.complete())
			{
				reconciliation = null;
			}
			refreshHoldings();
		}
		catch (IOException e)
		{
			log.warn("Failed to persist reconciled Offer evidence: {}", e.toString());
			stopRecording();
		}
	}

	private void cancelSlotRead()
	{
		Scheduler.Cancellable read = slotRead;
		slotRead = null;
		if (read != null)
		{
			read.cancel();
		}
	}

	private void stopRecording()
	{
		cancelSlotRead();
		reconciliation = null;
		recordingPartition = null;
		authenticatedEvidence.logout();
		refreshHoldings();
	}

	/**
	 * Game logout: recording stops, and nothing about the slots is recorded.
	 * What was already seen is durable, since every append is fsynced before
	 * its callback returns; a bounded delivery pass starts on its own thread.
	 */
	public void characterLogout()
	{
		if (authenticatedMode)
		{
			stopRecording();
			deliverEvidence();
		}
	}

	private void deliverEvidence()
	{
		EvidenceDelivery delivery = evidenceDelivery;
		if (authenticatedMode && delivery != null)
		{
			delivery.deliver();
		}
	}

	public boolean characterMismatch()
	{
		return authenticatedMode && authenticatedEvidence.mismatch();
	}

	Path authenticatedOutboxPath()
	{
		return authenticatedEvidence.outboxPath();
	}

	/**
	 * The price of the operator's last buy of `itemId` while they still hold
	 * an unsold part of what they bought, from their own offers; null once it
	 * is fully sold, or if they never bought it. The Sidebar's break-even is
	 * worked out from this. Safe to call from any thread.
	 */
	@Nullable
	public Long heldBuyPrice(int itemId)
	{
		return heldBuyPrices.get(itemId);
	}

	/** Cheap enough to redo from the whole history on every GE event, which is what keeps it from going stale. */
	private void refreshHoldings()
	{
		if (authenticatedMode)
		{
			// Authenticated recording never writes the legacy model, so the
			// partition's evidence is the only history (empty when logged out).
			heldBuyPrices = Holdings.heldBuyPrices(authenticatedEvidence.fills());
			return;
		}
		Map<String, Integer> liveFilled = new HashMap<>();
		for (TrackedOffer t : tracked.values())
		{
			liveFilled.put(t.uuid, t.lastQtyFilled);
		}
		heldBuyPrices = Holdings.heldBuyPrices(model, liveFilled);
	}

	public void register(EventBus eventBus)
	{
		if (authenticatedMode)
		{
			eventBus.register(this);
			return;
		}
		loadModel();
		loadObservationState();
		tracked.clear();
		slotsSeenEmpty.clear();
		deferredAfterEmpty.clear();
		lastObservationBoundaryMs = floorBoundary(clock.getAsLong());
		eventBus.register(this);
		adoptActiveOffers();
	}

	// Package-private so tests can exercise the snapshot-load + WAL-replay
	// recovery without a real Client (adoptActiveOffers, called by
	// register(), requires one) -- same seam philosophy as adoptOffers().
	void loadModel()
	{
		model = historyFile.load(livePath);
		List<OfferHistoryWal.Entry> pending = readWalTolerantly();
		for (OfferHistoryWal.Entry entry : pending)
		{
			model.upsert(entry.id, entry.name, entry.offer);
		}
		if (!pending.isEmpty())
		{
			// Entries a previous session appended but never compacted (a
			// crash before the next threshold/shutdown) -- fold them into a
			// fresh snapshot now so a recovered start is never left
			// straddling an un-compacted WAL.
			compactAsync();
		}
		refreshHoldings();
	}

	void loadObservationState()
	{
		lastObservationSequences.clear();
		sequencePersistenceRequired = false;
		try
		{
			lastObservationSequences.putAll(sequenceFile.load(sequencePath));
		}
		catch (IOException e)
		{
			// A bad high-water file must not prevent the durable outbox from
			// recovering pending sequence numbers below.
			log.warn("Failed to load offer observation sequence state: {}", e.toString());
			sequencePersistenceRequired = true;
		}
		if (pusher == null)
		{
			return;
		}
		try
		{
			Map<String, Long> pending = pusher.pendingMaxSequences();
			for (Map.Entry<String, Long> entry : pending.entrySet())
			{
				lastObservationSequences.merge(entry.getKey(), entry.getValue(), Math::max);
			}
			sequencePersistenceRequired = sequencePersistenceRequired || !pending.isEmpty();
		}
		catch (IOException e)
		{
			log.warn("Failed to recover offer observation sequences from the outbox: {}", e.toString());
			sequencePersistenceRequired = true;
		}
		if (sequencePersistenceRequired && persistSequenceHighWater())
		{
			sequencePersistenceRequired = false;
		}
	}

	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
		if (authenticatedMode)
		{
			stopRecording();
			return;
		}
		flushBeforeExit();
	}

	/**
	 * Local mode's exit checkpoint: attempts a trades.json compaction and one
	 * bounded final delivery of the outbox. {@link #unregister} runs it on a plugin
	 * disable; RuneLite never stops plugins when its window closes, so the
	 * plugin runs it on ClientShutdown too, on the client thread. Authenticated
	 * evidence is already durable and waits for the next connected session.
	 *
	 * One monotonic deadline ({@link #EXIT_FLUSH_BUDGET}) covers compaction,
	 * deferred-observation preparation, sequence persistence and delivery, and
	 * is re-read before each. It limits how long this thread waits and whether
	 * a further phase starts; it is not an absolute upper bound. A synchronous
	 * disk operation already underway (the preparation appends, the sequence
	 * write) runs to completion and can overrun it, and a compaction write that
	 * outlives the wait is not cancelled -- it keeps running on the executor.
	 * Once the budget is spent or this thread is interrupted, later phases are
	 * skipped and unsent evidence stays in the WAL/outbox for the next
	 * {@link #register}.
	 */
	public void flushBeforeExit()
	{
		if (authenticatedMode)
		{
			return;
		}
		// Wait up to the shared deadline for the exit compaction. The write
		// may still be running on return; if shutdown ends it early, the
		// next register() replays the remaining WAL into the snapshot.
		long deadline = nanoClock.getAsLong() + EXIT_FLUSH_BUDGET.toNanos();
		compactAndAwait(deadline);
		if (pusher == null)
		{
			return;
		}
		// Runs where no callback can append meanwhile: after unregister, or
		// on the client thread. Do not let the pusher's final drain see an
		// outbox event whose sequence high-water mark was not made durable
		// first. Budget is re-read before every phase: a phase that finds none
		// left is not started, and anything unsent stays in the WAL/outbox
		// for the next session (nothing is acknowledged, deleted or renumbered).
		if (!exitBudgetLeft(deadline) || !prepareDeferredObservationsOnClient())
		{
			return;
		}
		if (!exitBudgetLeft(deadline) || !persistSequenceGate())
		{
			return;
		}
		long deliveryBudgetNanos = remainingNanos(deadline);
		if (deliveryBudgetNanos <= 0 || Thread.currentThread().isInterrupted())
		{
			return;
		}
		pusher.flushAndAwait(writeExecutor, deliveryBudgetNanos, TimeUnit.NANOSECONDS);
	}

	private long remainingNanos(long deadlineNanos)
	{
		return Math.max(0, deadlineNanos - nanoClock.getAsLong());
	}

	/** True while the exit budget has time left and the exiting thread is not interrupted. */
	private boolean exitBudgetLeft(long deadlineNanos)
	{
		return remainingNanos(deadlineNanos) > 0 && !Thread.currentThread().isInterrupted();
	}

	private List<OfferHistoryWal.Entry> readWalTolerantly()
	{
		try
		{
			return wal.readAll(walPath);
		}
		catch (IOException e)
		{
			log.warn("Failed to read offer history WAL {}: {}", walPath, e.toString());
			return List.of();
		}
	}

	/** Fire-and-forget compaction -- {@link #register}'s crash-recovery fold-in, where nothing is waiting on the result. */
	private void compactAsync()
	{
		writeExecutor.execute(buildCompactionTask());
	}

	/**
	 * Starts a best-effort compaction for {@link #flushBeforeExit} and waits up
	 * to the shared deadline. A timeout or interruption can return while the
	 * write is still running; register() replays any WAL left after shutdown.
	 */
	private void compactAndAwait(long deadlineNanos)
	{
		CountDownLatch done = new CountDownLatch(1);
		Runnable task = buildCompactionTask();
		writeExecutor.execute(() -> {
			try
			{
				task.run();
			}
			finally
			{
				done.countDown();
			}
		});
		try
		{
			done.await(remainingNanos(deadlineNanos), TimeUnit.NANOSECONDS);
		}
		catch (InterruptedException e)
		{
			Thread.currentThread().interrupt();
		}
	}

	/**
	 * Builds the "write the current model as a fresh snapshot, then clear the
	 * WAL entries it just superseded" task shared by every compaction caller
	 * ({@link #compactAsync}, {@link #compactAndAwait}, and {@link #persistRecord}'s
	 * threshold branch). Serializes synchronously -- on the client thread,
	 * before this returns -- so the returned Runnable's slow disk I/O can be
	 * handed to the executor without racing a later mutation of the live
	 * `model` object.
	 *
	 * The WAL is cleared after its parent rows are folded into the compact
	 * snapshot. The observation outbox is a different file owned by
	 * {@link OfferPusher}; compaction never reads, acknowledges, or clears it.
	 */
	private Runnable buildCompactionTask()
	{
		String json = historyFile.toJson(model);
		appendsSinceCompaction = 0;
		Path liveTarget = livePath;
		Path walTarget = walPath;
		return () -> {
			try
			{
				historyFile.writeJson(liveTarget, json);
				wal.clear(walTarget);
			}
			catch (IOException e)
			{
				log.warn("Failed to write offer history snapshot {}: {}", liveTarget, e.toString());
			}
		};
	}

	@Subscribe
	public void onGrandExchangeOfferChanged(GrandExchangeOfferChanged event)
	{
		int slot = event.getSlot();
		if (slot >= 0 && slot < liveSlots.length && (client == null || client.getGameState() == GameState.LOGGED_IN))
		{
			liveSlots[slot] = event.getOffer();
		}
		handleOfferChangeAt(event.getSlot(), event.getOffer(), false, clock.getAsLong());
	}

	/**
	 * Detects a new fixed UTC five-minute boundary on RuneLite's client
	 * thread. A delayed tick records only the boundary it actually observed;
	 * it never fabricates proof for boundaries missed while offline.
	 */
	@Subscribe
	public void onGameTick(GameTick event)
	{
		onClockTick(clock.getAsLong(), client.getGrandExchangeOffers());
	}

	@Subscribe
	public void onGameStateChanged(GameStateChanged event)
	{
		if (event.getGameState() == GameState.HOPPING || event.getGameState() == GameState.LOGIN_SCREEN)
		{
			// The client resends every slot after a hop or login.
			Arrays.fill(liveSlots, null);
		}
		if (authenticatedMode)
		{
			if (event.getGameState() == GameState.HOPPING || event.getGameState() == GameState.LOADING)
			{
				SlotReconciliation pass = reconciliation;
				if (pass != null)
				{
					pass.clearGameSnapshots();
				}
			}
			if (event.getGameState() == GameState.LOGIN_SCREEN)
			{
				characterLogout();
			}
			return;
		}
		if (event.getGameState() == GameState.LOGGED_IN)
		{
			// Do not backfill boundary snapshots across an offline gap. The
			// adoption below records what the client sees now, with unknown
			// post time; the next snapshot waits for the next real boundary.
			lastObservationBoundaryMs = floorBoundary(clock.getAsLong());
			adoptActiveOffers();
		}
	}

	private void adoptActiveOffers()
	{
		adoptOffers(client.getGrandExchangeOffers());
	}

	// Package-private so tests can drive this without a real Client.
	void adoptOffers(GrandExchangeOffer[] offers)
	{
		if (offers == null)
		{
			return;
		}
		for (int slot = 0; slot < offers.length; slot++)
		{
			GrandExchangeOffer offer = offers[slot];
			if (offer != null && offer.getState() == GrandExchangeOfferState.EMPTY)
			{
				// A slot that is empty right now is a slot whose next offer
				// this tracker will genuinely watch being placed. A null
				// offer is NOT the same thing -- it means the client has no
				// answer for that slot yet, so claim nothing.
				slotsSeenEmpty.add(slot);
				continue;
			}
			if (offer == null || tracked.containsKey(slot))
			{
				continue;
			}
			handleOfferChange(slot, offer, true);
		}
	}

	// `adopted` distinguishes an offer we're seeing for the first time
	// because it was already active before we started watching (posted
	// time unknown) from one whose posting we actually observed live.
	void handleOfferChange(int slot, GrandExchangeOffer offer, boolean adopted)
	{
		handleOfferChangeAt(slot, offer, adopted, clock.getAsLong());
	}

	// recordOfferChange has early returns; holdings must refresh after all of them.
	private void handleOfferChangeAt(int slot, GrandExchangeOffer offer, boolean adopted, long observedAtMs)
	{
		recordOfferChange(slot, offer, adopted, observedAtMs);
		refreshHoldings();
	}

	private void recordOfferChange(int slot, GrandExchangeOffer offer, boolean adopted, long observedAtMs)
	{
		if (authenticatedMode)
		{
			// A callback while not logged in is a loading placeholder.
			String[] partition = recordingPartition;
			if (connectedPartition != null && connectedPartition == partition
				&& (client == null || client.getGameState() == GameState.LOGGED_IN))
			{
				SlotReconciliation pass = reconciliation;
				if (pass != null)
				{
					boolean wasReconciled = authenticatedEvidence.reconciled(slot);
					applyReconciliation(pass, partition, () -> pass.offer(slot, offer, observedAtMs));
					if (!wasReconciled || recordingPartition != partition)
					{
						return;
					}
				}
				try
				{
					long before = authenticatedEvidence.promptDeliveryChanges();
					authenticatedEvidence.observe(slot, offer, adopted, observedAtMs);
					if (before != authenticatedEvidence.promptDeliveryChanges()) deliverEvidence();
				}
				catch (IOException e)
				{
					log.warn("Failed to persist authenticated Offer evidence: {}", e.toString());
					stopRecording();
				}
			}
			return;
		}
		applyOfferChange(slot, offer, adopted, observedAtMs);
	}

	private void applyOfferChange(int slot, GrandExchangeOffer offer, boolean adopted, long observedAtMs)
	{
		GrandExchangeOfferState state = offer.getState();
		if (state == GrandExchangeOfferState.EMPTY)
		{
			TrackedOffer existing = tracked.get(slot);
			if (existing != null && !retryDeferredObservation(existing)
				&& existing.deferredObservation != null)
			{
				// The old offer no longer has a slot, but a failed append still
				// needs retries at later boundaries rather than being forgotten.
				deferredAfterEmpty.add(existing.deferredObservation);
				existing.deferredObservation = null;
			}
			tracked.remove(slot);
			slotsSeenEmpty.add(slot);
			return;
		}

		if (isBuy(state) && offer.getQuantitySold() > 0 && lastBuyPriceCache != null)
		{
			// Updated on every tick a buy offer has bought at least one unit,
			// not just on the terminal (BOUGHT/CANCELLED_BUY) event -- the
			// operator can sell units from a still-partially-filled buy offer
			// (e.g. bought 2 of 5), and the break-even highlight
			// (SellOfferHighlighter) must reflect the price actually paid for
			// those units immediately, not whichever price this cache last
			// held from an unrelated, already-completed flip.
			lastBuyPriceCache.set(offer.getItemId(), offer.getPrice());
		}

		boolean terminal = isTerminal(state);
		TrackedOffer t = tracked.get(slot);
		if (t != null && !retryDeferredObservation(t))
		{
			return;
		}
		// A terminal offer cannot become active again. If an EMPTY callback is
		// missed and the next offer happens to have the same static identity,
		// it still needs a new uuid. Keep a repeated terminal callback on the
		// old uuid so terminal duplicate suppression remains intact.
		boolean replacement = t != null && (!t.matches(offer, state)
			|| (t.terminalPersisted && !terminal));
		if (replacement)
		{
			// A missed EMPTY transition must never attach the new slot
			// occupant's observations to the previous offer's uuid.
			tracked.remove(slot);
			slotsSeenEmpty.remove(slot);
			t = null;
		}
		if (t == null)
		{
			// `adopted` alone is not enough: the live-event path also
			// reaches offers that were on the book before this session
			// (class doc, rule 1). Only a slot this tracker watched go
			// empty can produce a posted time.
			//
			// Deliberately NOT also requiring getQuantitySold() == 0 here.
			// An offer the operator really did just place can arrive with
			// units already filled -- the GE can fill it inside the same
			// tick -- and that placement was genuinely observed. Nulling it
			// would throw away a true timestamp to catch a case rule 1
			// already covers.
			boolean watchedPlacement = !adopted && !replacement && slotsSeenEmpty.remove(slot);
			t = reattach(slot, offer, state);
			if (t == null)
			{
				t = new TrackedOffer(UUID.randomUUID().toString(),
					watchedPlacement ? observedAtMs : null, offer, state, -1L);
			}
			// The uuid is not known until after construction; initialize its
			// durable sequence from the real identity now.
			t.nextObservationSeq = lastObservationSequences.getOrDefault(t.uuid, -1L) + 1L;
			tracked.put(slot, t);

			OfferHistoryFile.OfferRecord parent = buildRecord(slot, offer, state, t,
				terminal ? observedAtMs : null);
			persistRecord(parent, resolveItemName(offer.getItemId()));
			boolean recorded;
			if (watchedPlacement)
			{
				String postedState = isBuy(state) ? GrandExchangeOfferState.BUYING.name()
					: GrandExchangeOfferState.SELLING.name();
				recorded = recordObservation(parent, t, observedAtMs, "posted", postedState);
				if (recorded && terminal)
				{
					recorded = recordObservation(parent, t, observedAtMs, "terminal", state.name());
				}
			}
			else
			{
				recorded = recordObservation(parent, t, observedAtMs, terminal ? "terminal" : "snapshot", state.name());
			}
			if (recorded)
			{
				t.update(offer, state);
				if (terminal)
				{
					t.terminalPersisted = true;
				}
			}
			return;
		}
		if (terminal && t.terminalPersisted)
		{
			// A later event for an offer whose completion we already
			// recorded (e.g. RuneLite refiring the same terminal state
			// while the filled offer still sits uncollected) -- must not
			// overwrite the original completedAtMs with a fresh timestamp.
			return;
		}
		if (!terminal && t.sameCumulativeValues(offer, state))
		{
			// Exact repeated callback: no new observed information.
			return;
		}

		OfferHistoryFile.OfferRecord parent = buildRecord(slot, offer, state, t,
			terminal ? observedAtMs : null);
		if (terminal)
		{
			persistRecord(parent, resolveItemName(offer.getItemId()));
		}
		if (recordObservation(parent, t, observedAtMs, terminal ? "terminal" : "fill_change", state.name()))
		{
			t.update(offer, state);
			if (terminal)
			{
				t.terminalPersisted = true;
			}
		}
	}

	// Package-private deterministic seam used by the UTC-grid and shared-batch tests.
	void onClockTick(long nowMs, GrandExchangeOffer[] offers)
	{
		if (authenticatedMode)
		{
			if (offers != null)
			{
				for (int slot = 0; slot < offers.length; slot++)
				{
					// A polled EMPTY may be the cleared array of a login or
					// world hop; only a live callback reports a slot emptied.
					if (offers[slot] != null && offers[slot].getState() != GrandExchangeOfferState.EMPTY)
					{
						handleOfferChangeAt(slot, offers[slot], false, nowMs);
					}
				}
			}
			return;
		}
		long boundary = floorBoundary(nowMs);
		if (lastObservationBoundaryMs == Long.MIN_VALUE)
		{
			lastObservationBoundaryMs = boundary;
			return;
		}
		if (boundary <= lastObservationBoundaryMs)
		{
			return;
		}
		lastObservationBoundaryMs = boundary;
		// The boundary controls WHEN the observation is taken. Keep the
		// actual client observation time rather than backdating the event to
		// the grid edge (a fill callback can land in the same first tick).
		snapshotOffers(offers, nowMs);
		if (pusher != null && prepareDeferredObservationsOnClient())
		{
			writeExecutor.execute(this::drainObservationsAfterBoundary);
		}
	}

	private void snapshotOffers(GrandExchangeOffer[] offers, long observedAtMs)
	{
		if (offers == null)
		{
			return;
		}
		for (int slot = 0; slot < offers.length; slot++)
		{
			GrandExchangeOffer offer = offers[slot];
			if (offer == null || offer.getState() == GrandExchangeOfferState.EMPTY || isTerminal(offer.getState()))
			{
				continue;
			}
			TrackedOffer t = tracked.get(slot);
			if (t == null || !t.matches(offer, offer.getState()))
			{
				handleOfferChangeAt(slot, offer, true, observedAtMs);
				continue;
			}
			if (!retryDeferredObservation(t))
			{
				continue;
			}
			OfferHistoryFile.OfferRecord parent = buildRecord(slot, offer, offer.getState(), t, null);
			if (recordObservation(parent, t, observedAtMs, "snapshot", offer.getState().name()))
			{
				t.update(offer, offer.getState());
			}
		}
	}

	private static long floorBoundary(long nowMs)
	{
		return Math.floorDiv(nowMs, OBSERVATION_GRID_MS) * OBSERVATION_GRID_MS;
	}

	/**
	 * Recovers the uuid (and original posted time) a previous session gave an
	 * offer that is still on the book -- see the class doc, rule 2. Returns
	 * null when the loaded history holds no such offer, which is the normal
	 * case for a genuinely new one.
	 *
	 * The match is deliberately strict: same slot, same item, same side, same
	 * price, same total quantity, and a record still in a non-terminal state.
	 * A completed offer must never lend its uuid to a later one that happens
	 * to look identical, and re-attaching the WRONG uuid would overwrite a
	 * real historical row via {@link OfferHistoryFile.PluginJson#upsert}.
	 * When in doubt this returns null: a duplicate row costs an analysis a
	 * ghost, an overwrite costs the operator a record they cannot rebuild.
	 *
	 * Quantity FILLED is deliberately not part of the match -- it is exactly
	 * what changed while the tracker was not watching.
	 */
	private TrackedOffer reattach(int slot, GrandExchangeOffer offer, GrandExchangeOfferState state)
	{
		boolean buy = isBuy(state);
		for (OfferHistoryFile.TradeEntry entry : model.trades)
		{
			if (entry.id != offer.getItemId())
			{
				continue;
			}
			for (OfferHistoryFile.OfferRecord record : entry.h.offers)
			{
				if (record.slot == slot
					&& record.buy == buy
					&& record.price == offer.getPrice()
					&& record.qtyTotal == offer.getTotalQuantity()
					&& !isTerminalState(record.state)
					&& record.uuid != null
					&& !record.uuid.isEmpty())
				{
					return new TrackedOffer(record.uuid, record.tradeStartedAt, record);
				}
			}
		}
		return null;
	}

	// The persisted `state` string is GrandExchangeOfferState.name(); an
	// unknown or absent value counts as non-terminal, so a record this code
	// cannot interpret is never treated as a finished offer. Holdings uses
	// it too, to order a still-open offer after the finished ones.
	static boolean isTerminalState(String state)
	{
		if (state == null)
		{
			return false;
		}
		switch (state)
		{
			case "BOUGHT":
			case "SOLD":
			case "CANCELLED_BUY":
			case "CANCELLED_SELL":
				return true;
			default:
				return false;
		}
	}

	private OfferHistoryFile.OfferRecord buildRecord(int slot, GrandExchangeOffer offer,
		GrandExchangeOfferState state, TrackedOffer t, Long completedAtMs)
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = t.uuid;
		record.id = offer.getItemId();
		record.buy = isBuy(state);
		record.price = offer.getPrice();
		// The gold actually moved so far, as opposed to `price` (what the
		// operator typed) -- the GE can fill a buy below the typed price and
		// refund the difference. See OfferRecord.spent's doc comment.
		record.spent = offer.getSpent();
		record.qtyFilled = offer.getQuantitySold();
		record.qtyTotal = offer.getTotalQuantity();
		record.slot = slot;
		record.state = state.name();
		record.tradeStartedAt = t.postedAtMs;
		record.completedAtMs = completedAtMs;
		return record;
	}

	private void persistRecord(OfferHistoryFile.OfferRecord record, String itemName)
	{
		model.upsert(record.id, itemName, record);
		OfferHistoryWal.Entry walEntry = new OfferHistoryWal.Entry(record.id, itemName, record);
		Path walTarget = walPath;

		// The counter and the compact-or-append decision are made here, on
		// the client thread (see class doc) -- only the slow disk I/O below
		// is offloaded, never a `model`/`appendsSinceCompaction` mutation.
		if (++appendsSinceCompaction >= COMPACT_EVERY_N_EVENTS)
		{
			// Every event -- including this, the triggering one -- is
			// appended to the WAL before compaction runs, so a push
			// triggered off that append (see appendWal) always sees it, and
			// compaction's own catch-up check always includes it.
			Runnable compaction = buildCompactionTask();
			writeExecutor.execute(() -> {
				appendWal(walTarget, walEntry);
				compaction.run();
			});
		}
		else
		{
			writeExecutor.execute(() -> appendWal(walTarget, walEntry));
		}
	}

	private boolean recordObservation(OfferHistoryFile.OfferRecord record, TrackedOffer trackedOffer,
		long observedAtMs, String kind, String observedState)
	{
		if (pusher == null)
		{
			return true;
		}
		OfferObservation.Event event = new OfferObservation.Event();
		event.eventId = UUID.randomUUID().toString();
		event.offerUuid = trackedOffer.uuid;
		event.offerSeq = trackedOffer.nextObservationSeq;
		event.observedAtMs = observedAtMs;
		event.qtyFilled = record.qtyFilled;
		event.spent = record.spent;
		event.state = observedState;
		event.kind = kind;

		// An Offer the tracker watched being placed (it has a posted time) is
		// `posted`; one it only found already on the book is `adopted`. The
		// server keeps the origin of an Offer's first establishment.
		String origin = trackedOffer.postedAtMs != null
			? OfferObservation.ORIGIN_POSTED : OfferObservation.ORIGIN_ADOPTED;
		OfferObservation.ParentOffer parent = OfferObservation.ParentOffer.fromRecord(
			resolveItemName(record.id), record, origin);
		// Stamped once, here: a deferred retry re-appends this same event.
		OfferObservationOutbox.PendingEvent pending = new OfferObservationOutbox.PendingEvent(parent, event,
			pusher.recordingLinkedDeviceId());
		TrackedOffer.DeferredObservation deferred = new TrackedOffer.DeferredObservation(pending,
			record.qtyFilled, record.spent, observedState, "terminal".equals(kind));
		synchronized (observationDispatchLock)
		{
			// Set the gate before append: a boundary drain on the write executor
			// must not race this just-appended event before sequence persistence.
			sequencePersistenceRequired = true;
			try
			{
				// This fsynced append completes before the client callback returns.
				// A crash now leaves the event recoverable in the outbox; startup
				// derives its high-water mark from that durable record.
				pusher.enqueue(pending);
			}
			catch (IOException e)
			{
				log.warn("Failed to append offer observation {} to the durable outbox: {}", event.eventId, e.toString());
				trackedOffer.deferredObservation = deferred;
				return false;
			}
			commitSequence(trackedOffer, event.offerSeq);
		}
		return true;
	}

	/** Retries the one event that could not enter the durable outbox. */
	private boolean retryDeferredObservation(TrackedOffer trackedOffer)
	{
		TrackedOffer.DeferredObservation deferred = trackedOffer.deferredObservation;
		if (deferred == null || pusher == null)
		{
			return true;
		}
		synchronized (observationDispatchLock)
		{
			sequencePersistenceRequired = true;
			try
			{
				pusher.enqueue(deferred.pending);
			}
			catch (IOException e)
			{
				log.warn("Failed to append deferred offer observation {} to the durable outbox: {}",
					deferred.pending.observation.eventId, e.toString());
				return false;
			}
			commitSequence(trackedOffer, deferred.pending.observation.offerSeq);
			trackedOffer.applyObservation(deferred.qtyFilled, deferred.spent, deferred.state, deferred.terminal);
			trackedOffer.deferredObservation = null;
		}
		return true;
	}

	/**
	 * Writes sequence ownership for every event that is already durable in the
	 * outbox. Callers hold {@link #observationDispatchLock}, so a producer
	 * cannot append a newly gated event between this write and a drain.
	 */
	private boolean persistSequenceHighWater()
	{
		try
		{
			sequenceFile.write(sequencePath, new HashMap<>(lastObservationSequences));
			return true;
		}
		catch (IOException e)
		{
			log.warn("Failed to persist offer observation sequence state: {}", e.toString());
			return false;
		}
	}

	private void commitSequence(TrackedOffer trackedOffer, long sequence)
	{
		lastObservationSequences.merge(trackedOffer.uuid, sequence, Math::max);
		trackedOffer.nextObservationSeq = Math.max(trackedOffer.nextObservationSeq, sequence + 1);
	}

	/** Schedules only a sequence-safe shared drain after a UTC boundary. */
	private void drainObservationsAfterBoundary()
	{
		synchronized (observationDispatchLock)
		{
			if (sequencePersistenceRequired && !persistSequenceHighWater())
			{
				return;
			}
			sequencePersistenceRequired = false;
			// drainPending reads the outbox and starts the request synchronously;
			// holding the gate through that read excludes a just-appended event
			// whose high-water mark has not yet been persisted.
			pusher.drainPending(writeExecutor);
		}
	}

	/**
	 * Client-thread-only retry phase. Moves callback-local failures into the
	 * durable outbox before a boundary schedules its shared drain. Empty slots
	 * use {@link #deferredAfterEmpty}, so a terminal callback cannot be lost
	 * merely because RuneLite clears the slot before the next retry.
	 */
	private boolean prepareDeferredObservationsOnClient()
	{
		if (pusher == null)
		{
			return false;
		}
		for (TrackedOffer trackedOffer : tracked.values())
		{
			if (!retryDeferredObservation(trackedOffer))
			{
				return false;
			}
		}
		for (int i = 0; i < deferredAfterEmpty.size();)
		{
			TrackedOffer.DeferredObservation deferred = deferredAfterEmpty.get(i);
			try
			{
				synchronized (observationDispatchLock)
				{
					sequencePersistenceRequired = true;
					pusher.enqueue(deferred.pending);
					lastObservationSequences.merge(deferred.pending.observation.offerUuid,
						deferred.pending.observation.offerSeq, Math::max);
				}
				deferredAfterEmpty.remove(i);
			}
			catch (IOException e)
			{
				log.warn("Failed to append cleared-slot observation {} to the durable outbox: {}",
					deferred.pending.observation.eventId, e.toString());
				return false;
			}
		}
		return true;
	}

	/** Persists the gate synchronously for shutdown, when no callbacks remain. */
	private boolean persistSequenceGate()
	{
		synchronized (observationDispatchLock)
		{
			if (!sequencePersistenceRequired)
			{
				return true;
			}
			if (!persistSequenceHighWater())
			{
				return false;
			}
			sequencePersistenceRequired = false;
			return true;
		}
	}

	private void appendWal(Path walTarget, OfferHistoryWal.Entry entry)
	{
		try
		{
			wal.append(walTarget, entry);
		}
		catch (IOException e)
		{
			log.warn("Failed to append offer history WAL {}: {}", walTarget, e.toString());
		}
	}

	private String resolveItemName(int itemId)
	{
		try
		{
			ItemComposition comp = itemManager.getItemComposition(itemId);
			return comp != null ? comp.getName() : "";
		}
		catch (RuntimeException e)
		{
			return "";
		}
	}

	private static boolean isTerminal(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.BOUGHT
			|| state == GrandExchangeOfferState.SOLD
			|| state == GrandExchangeOfferState.CANCELLED_BUY
			|| state == GrandExchangeOfferState.CANCELLED_SELL;
	}

	private static boolean isBuy(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.BUYING
			|| state == GrandExchangeOfferState.BOUGHT
			|| state == GrandExchangeOfferState.CANCELLED_BUY;
	}

	private static class TrackedOffer
	{
		final String uuid;
		final Long postedAtMs;
		final int itemId;
		final boolean buy;
		final long price;
		final int qtyTotal;
		int lastQtyFilled;
		long lastSpent;
		String lastState;
		long nextObservationSeq;
		boolean terminalPersisted;
		DeferredObservation deferredObservation;

		TrackedOffer(String uuid, Long postedAtMs, GrandExchangeOffer offer,
			GrandExchangeOfferState state, long lastSequence)
		{
			this.uuid = uuid;
			this.postedAtMs = postedAtMs;
			this.itemId = offer.getItemId();
			this.buy = isBuy(state);
			this.price = offer.getPrice();
			this.qtyTotal = offer.getTotalQuantity();
			this.lastQtyFilled = offer.getQuantitySold();
			this.lastSpent = offer.getSpent();
			this.lastState = state.name();
			this.nextObservationSeq = lastSequence + 1;
		}

		TrackedOffer(String uuid, Long postedAtMs, OfferHistoryFile.OfferRecord record)
		{
			this.uuid = uuid;
			this.postedAtMs = postedAtMs;
			this.itemId = record.id;
			this.buy = record.buy;
			this.price = record.price;
			this.qtyTotal = record.qtyTotal;
			this.lastQtyFilled = record.qtyFilled;
			this.lastSpent = record.spent;
			this.lastState = record.state;
		}

		boolean matches(GrandExchangeOffer offer, GrandExchangeOfferState state)
		{
			return itemId == offer.getItemId()
				&& buy == isBuy(state)
				&& price == offer.getPrice()
				&& qtyTotal == offer.getTotalQuantity();
		}

		boolean sameCumulativeValues(GrandExchangeOffer offer, GrandExchangeOfferState state)
		{
			return lastQtyFilled == offer.getQuantitySold()
				&& lastSpent == offer.getSpent()
				&& lastState.equals(state.name());
		}

		void update(GrandExchangeOffer offer, GrandExchangeOfferState state)
		{
			lastQtyFilled = offer.getQuantitySold();
			lastSpent = offer.getSpent();
			lastState = state.name();
		}

		void applyObservation(int qtyFilled, long spent, String state, boolean terminal)
		{
			lastQtyFilled = qtyFilled;
			lastSpent = spent;
			lastState = state;
			terminalPersisted = terminalPersisted || terminal;
		}

		private static class DeferredObservation
		{
			final OfferObservationOutbox.PendingEvent pending;
			final int qtyFilled;
			final long spent;
			final String state;
			final boolean terminal;

			DeferredObservation(OfferObservationOutbox.PendingEvent pending, int qtyFilled,
				long spent, String state, boolean terminal)
			{
				this.pending = pending;
				this.qtyFilled = qtyFilled;
				this.spent = spent;
				this.state = state;
				this.terminal = terminal;
			}
		}
	}
}
