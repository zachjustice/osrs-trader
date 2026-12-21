package com.flipcopilot.offers;

import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.SessionView;
import com.google.gson.Gson;
import java.io.IOException;
import java.nio.file.Path;
import java.util.Arrays;
import java.util.Map;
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
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;
import net.runelite.client.game.ItemManager;

/**
 * Records the operator's Grand Exchange offers as Offer evidence for the
 * connected Account and detected Character. Tracks every offer across
 * all 8 slots (not just Flip Copilot's own suggestions), matching what the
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
 * Thread-confinement: like every other RuneLite event-driven collaborator in
 * this plugin, `startUp()`/`shutDown()` and all {@code @Subscribe} callbacks
 * run on the single client thread, so the evidence itself is only ever touched
 * there. The connection and this login's binding are one
 * {@link RecordingBinding}, which the EDT replaces on a connection change and
 * the client thread advances only from the value it bound under, each through
 * one compare-and-set: verification is derived from it, a login bound under a
 * replaced identity publishes nothing, and whatever replaces a value cancels
 * its slot read. Every append is fsynced before its
 * callback returns, so what was seen is durable; {@link EvidenceDelivery}
 * sends it from its own thread.
 */
@Slf4j
@Singleton
public class OfferTracker
{
	private final Client client;
	private final Gson gson;
	private final ItemManager itemManager;
	LongSupplier clock = System::currentTimeMillis;

	// The buy price of each item the operator still holds part of a buy of
	// (see Holdings). Recomputed on the client thread after every offer
	// change and history load, and published as an immutable map because
	// the Sidebar reads it on the EDT through heldBuyPrice().
	private volatile Map<Integer, Long> heldBuyPrices = Map.of();
	private volatile PartitionedOfferEvidence authenticatedEvidence;
	private final AtomicReference<RecordingBinding> binding = new AtomicReference<>(RecordingBinding.DISCONNECTED);
	private volatile EvidenceDelivery evidenceDelivery;
	private volatile SlotReader slotReader;
	// Each slot's latest live callback since the last login or hop, recorded
	// or not, so a Connect made in the game can reconcile without waiting for
	// every slot to change. Client-thread-only.
	private final GrandExchangeOffer[] liveSlots = new GrandExchangeOffer[SlotReconciliation.SLOTS];

	@Inject
	public OfferTracker(Client client, ItemManager itemManager, Gson gson)
	{
		this.client = client;
		this.gson = gson;
		this.itemManager = itemManager;
	}

	/** Names the root the partitions live under. Must precede {@link #register}. */
	public void configureAuthenticated(Path root)
	{
		transition(b -> RecordingBinding.DISCONNECTED);
		authenticatedEvidence = new PartitionedOfferEvidence(gson, root, this::resolveItemName);
		heldBuyPrices = Map.of();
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
	 * The EDT publishes only the verified connected identity; disk I/O stays on
	 * the client thread. A newly connected identity starts delivering its own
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
		RecordingBinding start = transition(RecordingBinding::unbound);
		String[] selected = start.partition();
		if (authenticatedEvidence == null || selected == null)
		{
			log.info("Authenticated Offer evidence not started: configured={}, connected={}",
				authenticatedEvidence != null, selected != null);
			return;
		}
		try
		{
			authenticatedEvidence.connected(selected[0], selected[1]);
			if (!authenticatedEvidence.login(character))
			{
				log.info("Authenticated Offer evidence not started: no detected Character");
				refreshHoldings();
				return;
			}
			SlotReconciliation pass = new SlotReconciliation(authenticatedEvidence);
			if (!transition(b -> b.recording(selected, pass)).isRecordingInto(selected))
			{
				log.info("Authenticated Offer evidence not started: the connection changed while binding");
				authenticatedEvidence.logout();
				refreshHoldings();
				return;
			}
			log.info("Authenticated Offer evidence started; reconciling slots");
			refreshHoldings();
			reconcileSlots(pass, selected);
		}
		catch (PartitionedOfferEvidence.BindingBusyException e)
		{
			authenticatedEvidence.logout();
			transition(b -> b.busy(selected));
			refreshHoldings();
		}
		catch (IOException | IllegalArgumentException e)
		{
			log.warn("Failed to bind authenticated Offer evidence: {}", e.getClass().getSimpleName());
			authenticatedEvidence.logout();
			transition(b -> b.failed(selected));
			refreshHoldings();
		}
	}

	/**
	 * Starts {@code pass}, this login's reconciliation: a bounded delivery of
	 * the partition's pending evidence that nothing waits on, then the slot
	 * read, whose answer comes back on the client thread.
	 */
	private void reconcileSlots(SlotReconciliation pass, String[] partition)
	{
		deliverEvidence();
		SlotReader reader = slotReader;
		if (reader == null)
		{
			applyReconciliation(pass, () -> pass.slotsReadFailed(clock.getAsLong()));
			return;
		}
		Scheduler.Cancellable read = reader.read(partition[0], partition[1], partition[2], new SlotReader.Listener()
		{
			@Override
			public void onSlots(OfferObservation.SlotsResponse view)
			{
				applyReconciliation(pass, () -> pass.slotsRead(view, clock.getAsLong()));
			}

			@Override
			public void onFailure()
			{
				applyReconciliation(pass, () -> pass.slotsReadFailed(clock.getAsLong()));
			}
		});
		// A binding replaced while the read started no longer owns it.
		if (transition(b -> b.withSlotRead(partition, read)).slotRead() != read)
		{
			read.cancel();
		}
	}

	private interface EvidenceStep
	{
		void run() throws IOException;
	}

	/** Client thread. Applies a step of {@code pass} only while its login is still the one recording. */
	private void applyReconciliation(SlotReconciliation pass, EvidenceStep step)
	{
		if (binding.get().reconciliation() != pass)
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
				transition(b -> b.reconciled(pass));
			}
			refreshHoldings();
		}
		catch (IOException e)
		{
			log.warn("Failed to persist reconciled Offer evidence: {}", e.getClass().getSimpleName());
			stopRecording();
		}
	}

	private void stopRecording()
	{
		transition(RecordingBinding::unbound);
		authenticatedEvidence.logout();
		refreshHoldings();
	}

	/**
	 * Game context retirement: recording stops, and nothing about the slots is recorded.
	 * What was already seen is durable, since every append is fsynced before
	 * its callback returns; a bounded delivery pass starts on its own thread.
	 */
	public void characterLogout()
	{
		clearLiveSlots();
		if (authenticatedEvidence != null)
		{
			stopRecording();
			deliverEvidence();
		}
	}

	/** A retired context's callbacks must not seed the next reconciliation. */
	public void clearLiveSlots()
	{
		Arrays.fill(liveSlots, null);
	}

	private void deliverEvidence()
	{
		EvidenceDelivery delivery = evidenceDelivery;
		if (authenticatedEvidence != null && delivery != null)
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
		PartitionedOfferEvidence evidence = authenticatedEvidence;
		// The partition's evidence is the only history (empty when logged out).
		heldBuyPrices = evidence == null ? Map.of() : Holdings.heldBuyPrices(evidence.fills());
	}

	public void register(EventBus eventBus)
	{
		eventBus.register(this);
	}

	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
		if (authenticatedEvidence != null)
		{
			stopRecording();
		}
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
		PartitionedOfferEvidence evidence = authenticatedEvidence;
		if (evidence != null && event.getGameState() != GameState.LOGGED_IN
			&& event.getGameState() != GameState.LOADING)
		{
			evidence.interruptPlacementChecks();
		}
		if (event.getGameState() == GameState.HOPPING || event.getGameState() == GameState.LOGIN_SCREEN)
		{
			// The client resends every slot after a hop or login.
			clearLiveSlots();
		}
		if (event.getGameState() == GameState.HOPPING || event.getGameState() == GameState.LOADING)
		{
			SlotReconciliation pass = binding.get().reconciliation();
			if (pass != null)
			{
				pass.clearGameSnapshots();
			}
		}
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
		// A callback while not logged in is a loading placeholder.
		RecordingBinding current = binding.get();
		String[] partition = current.partition();
		if (current.isRecording() && (client == null || client.getGameState() == GameState.LOGGED_IN))
		{
			SlotReconciliation pass = current.reconciliation();
			if (pass != null)
			{
				boolean wasReconciled = authenticatedEvidence.reconciled(slot);
				applyReconciliation(pass, () -> pass.offer(slot, offer, observedAtMs));
				if (!wasReconciled || !binding.get().isRecordingInto(partition))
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
				log.warn("Failed to persist authenticated Offer evidence: {}", e.getClass().getSimpleName());
				stopRecording();
			}
		}
	}

	// Package-private deterministic seam used by the tick tests.
	void onClockTick(long nowMs, GrandExchangeOffer[] offers)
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
}
