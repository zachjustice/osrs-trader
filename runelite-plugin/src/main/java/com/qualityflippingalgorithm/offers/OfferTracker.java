package com.qualityflippingalgorithm.offers;

import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.auth.SessionView;
import com.google.gson.Gson;
import java.io.IOException;
import java.util.Arrays;
import java.util.List;
import java.util.stream.Collectors;
import java.util.concurrent.Executor;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.LongSupplier;
import java.util.function.UnaryOperator;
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
import net.runelite.client.callback.ClientThread;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;
import net.runelite.client.game.ItemManager;
import net.runelite.client.util.Filepath;

/**
 * Records the operator's Grand Exchange offers as Offer evidence for the
 * connected Account and detected Character. Tracks every offer across
 * all 8 slots (not just QFA's own suggestions), matching what the
 * server's FIFO matching assumes: full account history.
 *
 * {@link PartitionedOfferEvidence} owns recording: a separate evidence
 * partition per Account and app Character, under a root the
 * plugin names with {@link #configureAuthenticated}. Nothing is recorded
 * before a Plugin session is connected and detection has resolved the
 * Character in the game, so with no Server address, no connection or an
 * unlinked Character the tracker keeps nothing and writes no file. Recording
 * starts when the plugin hands that Character to {@link #connectedInGame},
 * after detection for a login, resumed game context or Connect made in the
 * game. Each retired context needs its own reconciliation; a delivery or a
 * repeated authentication result for the same identity does not start one.
 * Recording starts a bounded delivery and then a {@link SlotReader} read,
 * and each slot records live evidence once
 * {@link SlotReconciliation} has reconciled it. A mid-game start replays each
 * slot's latest live callback since the last context boundary, so it never
 * reads the client's slot array either, and a callback delivered while the game is not
 * logged in is a loading placeholder and is not kept. A slot with no such
 * callback (after a hop, or because the plugin was enabled mid-session) stays
 * uninitialized until one arrives. Tests: {@code LoginReconciliationTest}
 * (reconciliation) and {@code OfferTrackerTest} (tracker state).
 * Normal callbacks durably record every change; only finishing, cancelling,
 * collecting or replacing an Offer requests prompt delivery. Posting and
 * continuing partial fills accumulate until the next scheduled upload
 * or another delivery trigger. Reconciliation delivers any discovered history
 * promptly, including fills. Unchanged callbacks request no delivery; one
 * that completes an Offer's placement check or first reaches a new
 * five-minute UTC period (see {@link PartitionedOfferEvidence}) records a
 * snapshot for the next batch.
 *
 * The client captures immutable snapshots and timestamps. A FIFO worker
 * opens partitions and persists changes, including accepted work for a
 * retired login. Only the current login may publish verification, holdings
 * or a slot read. Delivery reads durable evidence under the partition lock.
 */
@Slf4j
@Singleton
public class OfferTracker
{
	private final Client client;
	private final Gson gson;
	private final ItemManager itemManager;
	LongSupplier clock = System::currentTimeMillis;

	private volatile Filepath root;
	private final Executor worker;
	private final Executor clientThread;
	// Client thread only. A membership recheck can supersede detection during
	// an open. Only the opening that wins the binding CAS runs this callback.
	private Runnable latestCheck;
	private final AtomicReference<RecordingBinding> binding = new AtomicReference<>(RecordingBinding.DISCONNECTED);
	private volatile EvidenceDelivery evidenceDelivery;
	private volatile SlotReader slotReader;
	// Each slot's latest live callback since the last login or hop, recorded
	// or not, so a Connect made in the game can reconcile without waiting for
	// every slot to change. Client-thread-only.
	private final CapturedOffer[] liveSlots = new CapturedOffer[SlotReconciliation.SLOTS];

	@Inject
	OfferTracker(Client client, ItemManager itemManager, Gson gson, ClientThread clientThread)
	{
		// One FIFO for the singleton's lifetime. Re-enabling must queue behind
		// writes from before shutdown. The thread exits when the queue stays idle.
		this(client, itemManager, gson, new ThreadPoolExecutor(0, 1, 30, TimeUnit.SECONDS,
			new LinkedBlockingQueue<>(), task -> {
				Thread thread = new Thread(task, "qfa-recording");
				thread.setDaemon(true);
				return thread;
			}), clientThread::invokeLater);
	}

	/** Synchronous harness for tests that drive one event at a time. */
	public OfferTracker(Client client, ItemManager itemManager, Gson gson)
	{
		this(client, itemManager, gson, Runnable::run, Runnable::run);
	}

	public OfferTracker(Client client, ItemManager itemManager, Gson gson, Executor worker, Executor clientThread)
	{
		this.client = client;
		this.gson = gson;
		this.itemManager = itemManager;
		this.worker = worker;
		this.clientThread = clientThread;
	}

	/** Names the root the partitions live under. Must precede {@link #register}. */
	public void configureAuthenticated(Filepath root)
	{
		transition(b -> RecordingBinding.DISCONNECTED);
		this.root = root;
	}

	/**
	 * Delivers each partition's evidence once configured: a newly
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
		if (view.renewing() && binding.get().isConnectedAs(view.origin(), view.accountId(), view.deviceId()))
		{
			return false;
		}
		disconnected();
		return false;
	}

	/**
	 * The EDT publishes only the verified connected identity; the worker handles disk I/O. A newly connected identity starts delivering its own
	 * partition at once, logged in to the game or not. True only for a newly
	 * connected identity: recording waits for {@link #connectedInGame}, which
	 * the caller makes once detection names the Character in the game.
	 */
	public boolean connected(String origin, String userId, String deviceId)
	{
		RecordingBinding fresh = RecordingBinding.connected(origin, userId, deviceId);
		if (transition(b -> b.isConnectedAs(origin, userId, deviceId) ? b : fresh) != fresh)
		{
			return false;
		}
		deliverEvidence();
		return true;
	}

	/**
	 * Client thread. Detection has named {@code character} for the login in the
	 * game, which may be a few ticks old or have been made before a Connect:
	 * starts recording as {@link #characterLogin} does, then replays each
	 * slot's latest live callback since the login or hop into its
	 * reconciliation. A slot with none (after a hop, or a Plugin enabled
	 * mid-session) stays uninitialized until its next callback, so this does
	 * not make all eight available. Does nothing while a login is already
	 * recording, so a repeated Connect or detection never restarts recording.
	 */
	public void connectedInGame(DetectedCharacter character)
	{
		connectedInGame(character, () -> { });
	}

	public void connectedInGame(DetectedCharacter character, Runnable settled)
	{
		RecordingBinding current = binding.get();
		if (current.phase() == RecordingBinding.Phase.OPENING)
		{
			latestCheck = settled;
			return;
		}
		if (current.isRecording())
		{
			settled.run();
			return;
		}
		startLogin(character, settled);
		long now = clock.getAsLong();
		for (int slot = 0; slot < liveSlots.length; slot++)
		{
			if (liveSlots[slot] != null)
			{
				record(slot, liveSlots[slot], false, now);
			}
		}
	}

	/** True while a login is recording into the connected partition. */
	public boolean isRecording()
	{
		return binding.get().isRecording();
	}

	public void disconnected()
	{
		transition(b -> RecordingBinding.DISCONNECTED);
	}

	/**
	 * Publishes {@code step} of the current binding and cancels the slot read
	 * of the value it replaced, unless the next value keeps it. Pure steps
	 * only: a lost race reruns it.
	 */
	private RecordingBinding transition(UnaryOperator<RecordingBinding> step)
	{
		RecordingBinding previous;
		RecordingBinding next;
		do
		{
			previous = binding.get();
			next = step.apply(previous);
		}
		while (!binding.compareAndSet(previous, next));
		Scheduler.Cancellable read = previous.slotRead();
		if (read != null && read != next.slotRead())
		{
			read.cancel();
		}
		return next;
	}

	/**
	 * Starts recording {@code character}'s partition for the login in the game
	 * (called through {@link #connectedInGame}, and directly by tests that
	 * deliver every callback afterwards). The slots the client holds at this
	 * moment are loading placeholders, so none is read: each slot is
	 * initialized by a live callback.
	 */
	public void characterLogin(DetectedCharacter character)
	{
		startLogin(character, () -> { });
	}

	private void startLogin(DetectedCharacter character, Runnable settled)
	{
		Filepath directory = root;
		if (directory == null)
		{
			settled.run();
			return;
		}
		OfferRecording login = new OfferRecording(gson, directory);
		RecordingBinding opening = transition(b -> b.opening(login));
		if (opening.login() != login)
		{
			settled.run();
			return;
		}
		latestCheck = settled;
		worker.execute(() -> {
			RecordingBinding result;
			try
			{
				result = login.open(opening.partition(), character) ? opening.opened(login) : opening.failed(login);
			}
			catch (PartitionedOfferEvidence.BindingBusyException e)
			{
				result = opening.busy(login);
			}
			catch (IOException | IllegalArgumentException e)
			{
				log.warn("Failed to bind authenticated Offer evidence: {}", e.getClass().getSimpleName());
				result = opening.failed(login);
			}
			if (!result.isRecording()) login.stop();
			RecordingBinding completed = result;
			clientThread.execute(() -> {
				if (!binding.compareAndSet(opening, completed)) return;
				Runnable check = latestCheck;
				latestCheck = null;
				if (completed.isRecording()) reconcileSlots(login, completed.partition());
				check.run();
			});
		});
	}

	/**
	 * Starts {@code login}, this login's reconciliation: a bounded delivery of
	 * the partition's pending evidence that nothing waits on, then the slot
	 * read, whose answer comes back on the client thread.
	 */
	private void reconcileSlots(OfferRecording login, String[] partition)
	{
		deliverEvidence();
		SlotReader reader = slotReader;
		if (reader == null)
		{
			slots(login, null);
			return;
		}
		Scheduler.Cancellable read = reader.read(partition[0], partition[1], partition[2], new SlotReader.Listener()
		{
			@Override
			public void onSlots(OfferObservation.SlotsResponse view)
			{
				slots(login, view);
			}

			@Override
			public void onFailure()
			{
				slots(login, null);
			}
		});
		// A binding replaced while the read started no longer owns it.
		if (transition(b -> b.withSlotRead(login, read)).slotRead() != read)
		{
			read.cancel();
		}
	}

	private void slots(OfferRecording login, OfferObservation.SlotsResponse view)
	{
		if (binding.get().login() != login) return;
		boolean inGame = loggedIn();
		long now = clock.getAsLong();
		persist(login, () -> login.slots(view, inGame, now));
	}

	private interface EvidenceStep
	{
		boolean run() throws IOException;
	}

	private void persist(OfferRecording login, EvidenceStep step)
	{
		worker.execute(() -> {
			if (login.stopped()) return;
			try
			{
				if (step.run() && binding.get().login() == login) deliverEvidence();
			}
			catch (IOException e)
			{
				log.warn("Failed to persist authenticated Offer evidence: {}", e.getClass().getSimpleName());
				login.stop();
				transition(b -> b.failed(login));
			}
		});
	}

	/** Retire immediately. The logout delivery follows all previously accepted writes. */
	public void characterLogout()
	{
		clearLiveSlots();
		retireCharacter();
	}

	/** Detach immediately on any thread. Only the client thread can clear the live Slots. */
	public void retireCharacter()
	{
		transition(RecordingBinding::unbound);
		EvidenceDelivery delivery = evidenceDelivery;
		if (delivery != null) worker.execute(delivery::deliver);
	}

	/** A retired context's callbacks must not seed the next reconciliation. */
	public void clearLiveSlots()
	{
		Arrays.fill(liveSlots, null);
	}

	private void deliverEvidence()
	{
		EvidenceDelivery delivery = evidenceDelivery;
		if (root != null && delivery != null)
		{
			delivery.deliver();
		}
	}

	/** Recording opened the detected Character's partition for the currently connected identity. */
	public boolean characterVerified()
	{
		return binding.get().isRecording();
	}

	/** True when another process held the Account's marker lock during this login's start. */
	public boolean bindingBusy()
	{
		return binding.get().phase() == RecordingBinding.Phase.BUSY;
	}

	Filepath authenticatedOutboxPath()
	{
		return binding.get().login().outboxPath();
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
		RecordingBinding current = binding.get();
		return current.isRecording() ? current.login().heldBuyPrice(itemId) : null;
	}

	public void register(EventBus eventBus)
	{
		eventBus.register(this);
	}

	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
		disconnected();
		clearLiveSlots();
	}

	private boolean loggedIn()
	{
		return client == null || client.getGameState() == GameState.LOGGED_IN;
	}

	/** Client thread only. Never show a polled login placeholder as a live Offer. */
	public List<CapturedOffer> occupiedSlots(int usable)
	{
		return Arrays.stream(liveSlots, 0, usable)
			.filter(o -> o != null && o.getState() != GrandExchangeOfferState.EMPTY && o.getItemId() > 0)
			.collect(Collectors.toUnmodifiableList());
	}

	private CapturedOffer capture(int slot, GrandExchangeOffer offer)
	{
		int id = offer.getItemId();
		return new CapturedOffer(slot, offer, id > 0 ? resolveItemName(id) : "");
	}

	@Subscribe
	public void onGrandExchangeOfferChanged(GrandExchangeOfferChanged event)
	{
		int slot = event.getSlot();
		if (slot >= 0 && slot < liveSlots.length && loggedIn())
		{
			liveSlots[slot] = capture(slot, event.getOffer());
			record(slot, liveSlots[slot], false, clock.getAsLong());
		}
	}

	/**
	 * A polled snapshot of the slots on RuneLite's client thread: it records an
	 * active slot the callbacks have not already reported.
	 */
	@Subscribe
	public void onGameTick(GameTick event)
	{
		onClockTick(clock.getAsLong(), client.getGrandExchangeOffers());
	}

	@Subscribe
	public void onGameStateChanged(GameStateChanged event)
	{
		// A scene load keeps the game connection, so only leaving the session
		// (a hop, login or lost connection) breaks a watched placement wait.
		GameState state = event.getGameState();
		OfferRecording login = binding.get().login();
		if (login != null && state != GameState.LOGGED_IN)
		{
			worker.execute(() -> login.gameChanged(state));
		}
		if (state == GameState.HOPPING) clearLiveSlots();
		if (event.getGameState() == GameState.LOGIN_SCREEN)
		{
			characterLogout();
		}
	}

	// `adopted` distinguishes an offer we're seeing for the first time
	// because it was already active before we started watching (posted
	// time unknown) from one whose posting we actually observed live.
	// Package-private so tests can drive this without a real Client.
	void handleOfferChange(int slot, GrandExchangeOffer offer, boolean adopted)
	{
		if (loggedIn()) record(slot, capture(slot, offer), adopted, clock.getAsLong());
	}

	private void record(int slot, CapturedOffer snapshot, boolean adopted, long now)
	{
		OfferRecording login = binding.get().login();
		if (login != null)
		{
			persist(login, () -> login.observe(slot, snapshot, adopted, now));
		}
	}

	// Package-private deterministic seam used by the tick tests.
	void onClockTick(long nowMs, GrandExchangeOffer[] offers)
	{
		if (offers != null && binding.get().login() != null && loggedIn())
		{
			for (int slot = 0; slot < offers.length; slot++)
			{
				// A polled EMPTY may be the cleared array of a login or
				// world hop; only a live callback reports a slot emptied.
				if (offers[slot] != null && offers[slot].getState() != GrandExchangeOfferState.EMPTY)
				{
					record(slot, capture(slot, offers[slot]), false, nowMs);
				}
			}
		}
	}

	private String resolveItemName(int itemId)
	{
		try
		{
			if (itemManager == null) return "";
			ItemComposition comp = itemManager.getItemComposition(itemId);
			return comp != null ? comp.getName() : "";
		}
		catch (RuntimeException e)
		{
			return "";
		}
	}
}
