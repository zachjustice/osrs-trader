package com.qualityflippingalgorithm.offers;

import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.TradingLog;
import com.qualityflippingalgorithm.api.DetectedCharacter;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executor;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.util.Filepath;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Verifies OfferTracker's recording state: which connected identity and
 * character a partition belongs to, what a login, hop or restart records, and
 * the held buy price. Constructed with null Client/ItemManager -- neither is
 * touched by handleOfferChange, and resolveItemName degrades to "" when
 * itemManager is null.
 *
 * The partitions root is always inside a JUnit TemporaryFolder, so no test
 * writes into the real plugin directory.
 */
public class OfferTrackerTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	/** Two Characters of one Account, as detection names them. */
	private static final DetectedCharacter A = new DetectedCharacter("character-a", "account:1001");
	private static final DetectedCharacter B = new DetectedCharacter("character-b", "account:2002");

	private OfferTracker tracker;

	@Before
	public void setUp()
	{
		tracker = new OfferTracker(null, null, GSON);
	}

	private static FakeOffer offer(GrandExchangeOfferState state, int itemId, long price, int qtySold, int qtyTotal)
	{
		return new FakeOffer(state, itemId, price, qtySold, qtyTotal);
	}

	// The array the client holds while logging in or just after a world hop,
	// before it resends the Grand Exchange slots.
	private static GrandExchangeOffer[] clearedSlots()
	{
		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		for (int slot = 0; slot < offers.length; slot++)
		{
			offers[slot] = offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0);
		}
		return offers;
	}

	/**
	 * A genuine login whose server lists no occupant and whose eight slots
	 * then arrive live: {@code live[slot]}, or EMPTY past its end. The
	 * reconciliation scenarios themselves are in LoginReconciliationTest.
	 */
	private static void login(OfferTracker tracker, DetectedCharacter character, GrandExchangeOffer... live)
	{
		emptyServer(tracker);
		tracker.characterLogin(character);
		for (int slot = 0; slot < 8; slot++)
		{
			tracker.handleOfferChange(slot, slot < live.length && live[slot] != null ? live[slot]
				: offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		}
	}

	/** A server whose Slot occupancy lists no Offer in any slot. */
	private static void emptyServer(OfferTracker tracker)
	{
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			listener.onSlots(emptySlots());
			return () -> { };
		});
	}

	private static OfferObservation.SlotsResponse emptySlots()
	{
		OfferObservation.SlotsResponse view = new OfferObservation.SlotsResponse();
		view.slots = new ArrayList<>();
		for (int slot = 0; slot < 8; slot++)
		{
			OfferObservation.SlotOccupancy occupancy = new OfferObservation.SlotOccupancy();
			occupancy.slot = slot;
			occupancy.offers = new ArrayList<>();
			view.slots.add(occupancy);
		}
		return view;
	}

	/** Slot reads that stay outstanding until the test answers them, in the order they were asked. */
	private static final class PendingSlotReads implements SlotReader
	{
		final List<String> accounts = new ArrayList<>();
		final List<Listener> listeners = new ArrayList<>();
		final List<AtomicBoolean> cancelled = new ArrayList<>();

		@Override
		public com.qualityflippingalgorithm.auth.Scheduler.Cancellable read(String origin, String userId, String deviceId,
			Listener listener)
		{
			AtomicBoolean flag = new AtomicBoolean();
			accounts.add(userId);
			listeners.add(listener);
			cancelled.add(flag);
			return () -> flag.set(true);
		}
	}

	private static void liveEmptySlots(OfferTracker tracker)
	{
		for (int slot = 0; slot < 8; slot++)
		{
			tracker.handleOfferChange(slot, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		}
	}

	private List<OfferObservationOutbox.PendingEvent> recordedIfAny() throws IOException
	{
		Filepath outbox = tracker.authenticatedOutboxPath();
		return outbox.exists() ? new OfferObservationOutbox(GSON).readAll(outbox) : List.of();
	}

	private final ArrayDeque<Runnable> writes = new ArrayDeque<>();
	private final ArrayDeque<Runnable> callbacks = new ArrayDeque<>();

	private Executor recordingWork = writes::add;

	private void startQueuedRecording() throws Exception
	{
		tracker = new OfferTracker(null, null, GSON, task -> recordingWork.execute(task), callbacks::add);
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		emptyServer(tracker);
		tracker.characterLogin(A);
		liveEmptySlots(tracker);
		assertFalse(tracker.characterVerified());
		drainRecording();
		assertTrue(tracker.characterVerified());
	}

	private void drainRecording()
	{
		while (!writes.isEmpty() || !callbacks.isEmpty())
		{
			(writes.isEmpty() ? callbacks : writes).remove().run();
		}
	}

	@Test
	public void blockedRecorderPreservesCallbacksAndPolledProgressInOrder() throws Exception
	{
		startQueuedRecording();
		ExecutorService recorder = Executors.newSingleThreadExecutor();
		CountDownLatch started = new CountDownLatch(1);
		recordingWork = task -> recorder.execute(() -> {
			started.countDown();
			task.run();
		});
		try
		{
			Filepath outbox = tracker.authenticatedOutboxPath();
			try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(outbox.getParent()))
			{
				liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
				assertTrue(started.await(5, TimeUnit.SECONDS));
				FakeOffer partial = offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10);
				tracker.onClockTick(tracker.clock.getAsLong(), polled(0, partial));
				partial.qtySold = 9;
				liveCallback(tracker, 0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10));
				liveCallback(tracker, 0, clearedSlots()[0]);
				assertFalse(outbox.exists());
			}
			recorder.shutdown();
			assertTrue(recorder.awaitTermination(5, TimeUnit.SECONDS));
		}
		finally
		{
			recorder.shutdownNow();
		}
		assertEquals(List.of("posted", "fill_change", "terminal", "departed"), kinds(recorded()));
		assertEquals(Integer.valueOf(3), recorded().get(1).observation.qtyFilled);
	}

	@Test
	public void retiredWritesDrainWithoutPublishingIntoTheNextCharacter() throws Exception
	{
		startQueuedRecording();
		Filepath first = tracker.authenticatedOutboxPath();
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10));
		tracker.characterLogout();
		tracker.characterLogin(B);
		liveEmptySlots(tracker);
		drainRecording();
		assertTrue(tracker.characterVerified());
		assertNull(tracker.heldBuyPrice(554));
		assertTrue(recordedIfAny().isEmpty());
		assertEquals(List.of("posted", "terminal"), kinds(new OfferObservationOutbox(GSON).readAll(first)));

		Filepath second = tracker.authenticatedOutboxPath();
		liveCallback(tracker, 1, offer(GrandExchangeOfferState.BOUGHT, 555, 7, 2, 2));
		EventBus bus = new EventBus();
		tracker.register(bus);
		tracker.unregister(bus);
		drainRecording();
		assertFalse(tracker.characterVerified());
		assertNull(tracker.heldBuyPrice(555));
		assertEquals(List.of("posted", "terminal"), kinds(new OfferObservationOutbox(GSON).readAll(second)));
	}

	@Test
	public void renewedDetectionSettlesTheLatestCheckWithoutReopening() throws Exception
	{
		startQueuedRecording();
		tracker.characterLogout();
		List<Integer> settled = new ArrayList<>();
		tracker.connectedInGame(A, () -> settled.add(1));
		tracker.connectedInGame(A, () -> settled.add(2));
		drainRecording();
		assertEquals(List.of(2), settled);
	}

	@Test
	public void reenableReadsTheLastWriteAcceptedBeforeShutdown() throws Exception
	{
		startQueuedRecording();
		EventBus bus = new EventBus();
		tracker.register(bus);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10));
		tracker.unregister(bus);
		tracker.configureAuthenticated(evidenceRoot());
		tracker.register(bus);
		tracker.connected("https://example.com", "account-a", "device-a");
		tracker.connectedInGame(A);
		drainRecording();
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));
	}

	@Test
	public void lateOpenCannotVerifyAnotherLoginOnTheSameConnection() throws Exception
	{
		startQueuedRecording();
		PendingSlotReads reads = new PendingSlotReads();
		tracker.setSlotReader(reads);
		tracker.characterLogin(A);
		writes.remove().run();
		tracker.characterLogout();
		tracker.characterLogin(B);
		callbacks.remove().run();
		assertFalse(tracker.characterVerified());
		assertTrue(reads.accounts.isEmpty());
		drainRecording();
		assertTrue(tracker.characterVerified());
		assertEquals(1, reads.accounts.size());
	}

	@Test
	public void logoutAndRebindWhileASlotReadIsOutstandingIgnoresTheOldRead() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		PendingSlotReads reads = new PendingSlotReads();
		tracker.setSlotReader(reads);
		tracker.characterLogin(A);
		liveEmptySlots(tracker);
		assertTrue(tracker.characterVerified());

		tracker.characterLogout();
		assertTrue("logout cancels the login's read", reads.cancelled.get(0).get());
		assertFalse(tracker.characterVerified());
		assertFalse(tracker.isRecording());

		tracker.characterLogin(A);
		assertTrue(tracker.characterVerified());
		reads.listeners.get(0).onSlots(emptySlots());
		reads.listeners.get(0).onFailure();
		liveEmptySlots(tracker);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertTrue("the old read reconciles nothing for the new login", recordedIfAny().isEmpty());
		assertFalse(reads.cancelled.get(1).get());

		reads.listeners.get(1).onSlots(emptySlots());
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10), false);
		assertEquals(List.of("snapshot", "fill_change"), kinds(recorded()));
		assertTrue(tracker.characterVerified());
	}

	@Test
	public void aNewIdentityWhileASlotReadIsOutstandingVerifiesOnlyItsOwnBinding() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		PendingSlotReads reads = new PendingSlotReads();
		tracker.setSlotReader(reads);
		tracker.characterLogin(A);
		assertTrue(tracker.characterVerified());

		tracker.connected("https://example.com", "account-b", "device-b");
		assertTrue("the replaced identity's read is cancelled", reads.cancelled.get(0).get());
		assertFalse(tracker.characterVerified());
		assertFalse(tracker.isRecording());
		reads.listeners.get(0).onSlots(emptySlots());
		assertFalse("an old answer cannot verify the new identity", tracker.characterVerified());
		assertFalse(tracker.bindingBusy());

		tracker.connectedInGame(A);
		assertTrue(tracker.characterVerified());
		assertEquals(List.of("account-a", "account-b"), reads.accounts);
		reads.listeners.get(0).onFailure();
		liveEmptySlots(tracker);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertTrue("recording waits for the new identity's own read", recordedIfAny().isEmpty());

		reads.listeners.get(1).onSlots(emptySlots());
		assertEquals(List.of("snapshot"), kinds(recorded()));
		assertEquals("account-b", recorded().get(0).userId);
	}

	@Test
	public void aConnectionReplacedWhileTheSlotReadStartsCancelsItAndVerifiesNothing()
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		AtomicBoolean cancelled = new AtomicBoolean();
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			// The EDT disconnects while the client thread starts the read.
			tracker.disconnected();
			return () -> cancelled.set(true);
		});

		tracker.characterLogin(A);

		assertTrue(cancelled.get());
		assertFalse(tracker.characterVerified());
		assertFalse(tracker.isRecording());
	}

	private static List<String> kinds(List<OfferObservationOutbox.PendingEvent> events)
	{
		return events.stream().map(e -> e.observation.kind).collect(java.util.stream.Collectors.toList());
	}

	@Test
	public void connectedCharacterRecordsCumulativeEvidenceAndDeparture() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath());
		assertEquals(List.of("posted", "fill_change", "terminal", "departed"), kinds(events));
		assertEquals(List.of(0L, 1L, 2L, 3L), events.stream()
			.map(e -> e.observation.offerSeq).collect(java.util.stream.Collectors.toList()));
		assertEquals(10, events.get(3).observation.qtyFilled.intValue());
		assertEquals(events.get(0).parent.uuid, events.get(3).parent.uuid);
		assertEquals("posted", events.get(3).parent.origin);
		com.google.gson.JsonObject stored = new com.google.gson.Gson().fromJson(
			Files.readString(Filepath.Unchecked.getPath(tracker.authenticatedOutboxPath().getParent().joinSegment("offers.json"))),
			com.google.gson.JsonObject.class);
		assertEquals(1, stored.get("format_version").getAsInt());
		assertEquals("account-a", stored.get("user_id").getAsString());
		assertTrue(stored.getAsJsonArray("offers").get(0).getAsJsonObject().get("departed").getAsBoolean());
		com.google.gson.JsonObject checkpoint = new com.google.gson.Gson().fromJson(
			Files.readString(Filepath.Unchecked.getPath(tracker.authenticatedOutboxPath().getParent().joinSegment("offer-observation-sequences.json"))),
			com.google.gson.JsonObject.class);
		assertEquals(1, checkpoint.get("format_version").getAsInt());
		assertEquals("account-a", checkpoint.get("user_id").getAsString());
		assertEquals("https://example.com", checkpoint.get("origin").getAsString());
		assertEquals(3, checkpoint.getAsJsonObject("sequences").get(events.get(0).parent.uuid).getAsLong());
		assertEquals("https://example.com", events.get(0).origin);
		assertEquals("account-a", events.get(0).userId);
	}

	// Regression: break-even vanished for an item being sold once the Plugin
	// session recorded into the authenticated partition, because Holdings read
	// a separate model that the partition never wrote.
	@Test
	public void heldBuyPrice_isKnownFromTheAuthenticatedPartition() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		assertNull(tracker.heldBuyPrice(554));

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SELLING, 554, 7, 0, 10), false);
		assertEquals("still held while the sell is unfilled", Long.valueOf(5), tracker.heldBuyPrice(554));

		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SOLD, 554, 7, 10, 10), false);
		assertNull("fully sold", tracker.heldBuyPrice(554));
	}

	@Test
	public void connectedReportsOnlyANewIdentity()
	{
		tracker.configureAuthenticated(evidenceRoot());
		assertTrue(tracker.connected("https://example.com", "account-a", "device-a"));
		assertFalse(tracker.connected("https://example.com", "account-a", "device-a"));
		assertTrue(tracker.connected("https://example.com", "account-b", "device-a"));
	}

	@Test
	public void isRecordingFollowsTheConnectedLogin()
	{
		tracker.configureAuthenticated(evidenceRoot());
		assertFalse(tracker.isRecording());
		tracker.connected("https://example.com", "account-a", "device-a");
		assertFalse("connected but not yet in the game", tracker.isRecording());
		login(tracker, A);
		assertTrue(tracker.isRecording());
		tracker.characterLogout();
		assertFalse(tracker.isRecording());
		login(tracker, A);
		tracker.disconnected();
		assertFalse(tracker.isRecording());
	}

	@Test
	public void sidebarUsesOnlyReportedSlotsInGameOrderWithinCharacterCapacity()
	{
		liveCallback(tracker, 7, offer(GrandExchangeOfferState.SELLING, 385, 927, 100, 600));
		liveCallback(tracker, 2, offer(GrandExchangeOfferState.BOUGHT, 561, 158, 1232, 1232));
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 4, 0, 1000));
		List<CapturedOffer> rows = tracker.occupiedSlots(8);
		assertEquals(3, rows.size());
		assertEquals(0, rows.get(0).slot);
		assertEquals(2, rows.get(1).slot);
		assertEquals(385, rows.get(2).getItemId());
		assertEquals(rows.subList(0, 2), tracker.occupiedSlots(3));
		tracker.onClockTick(1000, clearedSlots());
		assertEquals(rows, tracker.occupiedSlots(8));
		liveCallback(tracker, 2, clearedSlots()[2]);
		assertEquals(List.of(rows.get(0)), tracker.occupiedSlots(3));
		gameState(tracker, GameState.HOPPING);
		assertTrue(tracker.occupiedSlots(8).isEmpty());
	}

	private static void liveCallback(OfferTracker tracker, int slot, GrandExchangeOffer offer)
	{
		GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
		event.setSlot(slot);
		event.setOffer(offer);
		tracker.onGrandExchangeOfferChanged(event);
	}

	private static void gameState(OfferTracker tracker, GameState state)
	{
		GameStateChanged event = new GameStateChanged();
		event.setGameState(state);
		tracker.onGameStateChanged(event);
	}

	@Test
	public void connectedInGameReconcilesFromTheLoginsLiveCallbacksWithoutAnotherChange() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		// The login's eight live callbacks arrive before any Connect.
		for (int slot = 0; slot < 8; slot++)
		{
			liveCallback(tracker, slot, slot == 0 ? offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10)
				: offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0));
		}
		tracker.connected("https://example.com", "account-a", "device-a");
		emptyServer(tracker);

		tracker.connectedInGame(A);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10));

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath());
		assertTrue(tracker.isRecording());
		assertEquals(List.of("snapshot", "fill_change"), kinds(events));
		assertEquals("adopted", events.get(0).parent.origin);
		assertEquals(4, events.get(1).observation.qtyFilled.intValue());
	}

	@Test
	public void connectedInGameAfterAHopWaitsForTheHopsLiveCallbacks() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		for (int slot = 0; slot < 8; slot++)
		{
			liveCallback(tracker, slot, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0));
		}
		gameState(tracker, GameState.HOPPING);
		tracker.connected("https://example.com", "account-a", "device-a");
		emptyServer(tracker);

		tracker.connectedInGame(A);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));

		assertTrue(new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath()).isEmpty());
	}

	@Test
	public void retiredCharacterCallbacksAreNotReplayedIntoTheNextCharacter() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		emptyServer(tracker);
		for (int slot = 0; slot < 8; slot++)
		{
			liveCallback(tracker, slot, slot == 0 ? offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10)
				: offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0));
		}
		tracker.connectedInGame(A);
		tracker.characterLogout();
		tracker.connectedInGame(B);

		assertTrue(new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath()).isEmpty());
	}

	@Test
	public void connectedInGameDoesNotRestartARecordingLogin() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			throw new AssertionError("a recording login must not be reconciled again");
		});

		tracker.connectedInGame(A);

		assertTrue(tracker.isRecording());
	}

	@Test
	public void watchedOfferFirstSeenTerminalRecordsOpenPostBeforeFinalState() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SOLD, 555, 7, 20, 20), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath());
		assertEquals(List.of("BUYING", "BOUGHT", "SELLING", "SOLD"), events.stream()
			.map(e -> e.observation.state).collect(java.util.stream.Collectors.toList()));
		assertEquals(List.of("posted", "terminal", "posted", "terminal"), kinds(events));
		for (int i = 0; i < 4; i += 2)
		{
			assertNull(events.get(i).parent.completedAtMs);
			assertEquals(events.get(i).parent.uuid, events.get(i + 1).parent.uuid);
			assertEquals(0, events.get(i).observation.offerSeq);
			assertEquals(1, events.get(i + 1).observation.offerSeq);
			assertEquals(events.get(i + 1).observation.qtyFilled, events.get(i).observation.qtyFilled);
		}
	}

	@Test
	public void anotherCharacterRecordsIntoItsOwnPartitionAndNothingIsRecordedBetweenLogins() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Filepath first = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		login(tracker, B);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		Filepath second = tracker.authenticatedOutboxPath();

		assertTrue(tracker.characterVerified());
		assertFalse(first.equals(second));
		List<OfferObservationOutbox.PendingEvent> aEvents = new OfferObservationOutbox(GSON).readAll(first);
		List<OfferObservationOutbox.PendingEvent> bEvents = new OfferObservationOutbox(GSON).readAll(second);
		assertEquals(1, aEvents.size());
		assertEquals(554, aEvents.get(0).parent.itemId);
		assertEquals("character-a", aEvents.get(0).characterId);
		assertEquals(1, bEvents.size());
		assertEquals(555, bEvents.get(0).parent.itemId);
		assertEquals("character-b", bEvents.get(0).characterId);
	}

	@Test
	public void anotherCharactersLoginHoldsNoPriceFromTheFirst() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10));
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));

		tracker.characterLogout();
		login(tracker, B);

		assertNull(tracker.heldBuyPrice(554));
	}

	private Filepath evidenceRoot()
	{
		return Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("offers");
	}

	private static java.util.Map<String, String> storeContents(Filepath directory) throws IOException
	{
		java.util.Map<String, String> files = new java.util.TreeMap<>();
		Path root = Filepath.Unchecked.getPath(directory);
		try (java.util.stream.Stream<Path> walk = Files.walk(root))
		{
			for (Path path : walk.filter(Files::isRegularFile).collect(java.util.stream.Collectors.toList()))
			{
				files.put(root.relativize(path).toString(), Files.readString(path));
			}
		}
		return files;
	}

	private OfferTracker restartedTracker(Filepath root)
	{
		OfferTracker restarted = new OfferTracker(null, null, GSON);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		return restarted;
	}

	@Test
	public void aLoginDetectionHasNotNamedBindsNothing() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");

		tracker.connectedInGame(null);

		assertFalse(tracker.isRecording());
		assertFalse(tracker.characterVerified());
		assertTrue("no Character, no partition files", !root.exists() || storeContents(root).isEmpty());
	}

	@Test
	public void aStorageErrorIdentifiesTheFailedOperationWithoutThePrivatePath() throws Exception
	{
		tracker.configureAuthenticated(Filepath.Unchecked.getRooted(tmp.newFile("item-835219").toPath()));
		tracker.connected("https://example.com", "account-a", "device-a");

		try (TradingLog log = new TradingLog())
		{
			login(tracker, A);
			assertFalse(tracker.isRecording());
			assertTrue(log.text().contains("Failed to bind"));
			log.assertOmits("835219", A.characterId());
		}
	}

	@Test
	public void aCharacterPartitionMarkedForAnotherRecordingKeyIsRefusedAndLeftIntact() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.characterLogout();
		java.util.Map<String, String> store = storeContents(root);

		login(tracker, new DetectedCharacter(A.characterId(), "account:9999"));

		assertFalse(tracker.isRecording());
		assertFalse(tracker.characterVerified());
		assertEquals("nothing is merged into or rewritten in the other key's partition", store, storeContents(root));
	}

	@Test
	public void authenticatedRestartRecoversUuidAndSequenceFromPendingEvidence() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://EXAMPLE.com:443/", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Filepath outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox(GSON).readAll(outbox).get(0).parent.uuid;
		outbox.getParent().joinSegment("offer-observation-sequences.json").delete();
		outbox.getParent().joinSegment("offers.json").delete();

		OfferTracker restarted = new OfferTracker(null, null, GSON);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "snapshot", "fill_change"), kinds(events));
		for (int i = 1; i < 3; i++)
		{
			assertEquals(uuid, events.get(i).parent.uuid);
			assertEquals(i, events.get(i).observation.offerSeq);
		}
		assertEquals("https://example.com", events.get(1).origin);
	}

	@Test
	public void authenticatedOfferSnapshotSurvivesOutboxRemoval() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Filepath outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox(GSON).readAll(outbox).get(0).parent.uuid;
		outbox.delete();

		OfferTracker restarted = new OfferTracker(null, null, GSON);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("snapshot", "fill_change"), kinds(events));
		assertEquals(uuid, events.get(0).parent.uuid);
		assertEquals(1, events.get(0).observation.offerSeq);
		assertEquals(2, events.get(1).observation.offerSeq);
	}

	@Test
	public void authenticatedRestartWithAnEmptySlotDepartsThePriorOfferWithoutInventingItsEnd() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Filepath outbox = tracker.authenticatedOutboxPath();
		String oldUuid = new OfferObservationOutbox(GSON).readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null, GSON);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A);
		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "departed"), kinds(events));
		assertEquals(oldUuid, events.get(1).parent.uuid);
		assertEquals(1, events.get(1).observation.offerSeq);
		assertNull("absence is no fill", events.get(1).observation.qtyFilled);
		assertNull(events.get(1).observation.spent);
		com.google.gson.JsonObject snapshot = new com.google.gson.Gson().fromJson(
			Files.readString(Filepath.Unchecked.getPath(outbox.getParent().joinSegment("offers.json"))), com.google.gson.JsonObject.class);
		assertEquals(0, snapshot.getAsJsonObject("slot_occupants").size());
		assertTrue(snapshot.getAsJsonArray("offers").get(0).getAsJsonObject().get("departed").getAsBoolean());

		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "departed", "posted"), kinds(events));
		assertEquals("posted", events.get(2).parent.origin);
		assertFalse(oldUuid.equals(events.get(2).parent.uuid));
	}

	@Test
	public void authenticatedRestartWithADifferentOfferDepartsTheOldAndAdoptsTheNew() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Filepath outbox = tracker.authenticatedOutboxPath();
		String oldUuid = new OfferObservationOutbox(GSON).readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null, GSON);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20));

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "departed", "snapshot"), kinds(events));
		assertEquals(oldUuid, events.get(1).parent.uuid);
		assertNull(events.get(1).observation.qtyFilled);
		assertEquals("adopted", events.get(2).parent.origin);
		assertFalse(oldUuid.equals(events.get(2).parent.uuid));
		assertEquals(0, events.get(2).observation.offerSeq);
		com.google.gson.JsonObject snapshot = new com.google.gson.Gson().fromJson(
			Files.readString(Filepath.Unchecked.getPath(outbox.getParent().joinSegment("offers.json"))), com.google.gson.JsonObject.class);
		assertEquals(events.get(2).parent.uuid, snapshot.getAsJsonObject("slot_occupants").get("0").getAsString());
	}

	@Test
	public void authenticatedRelogWithClearedLoginSlotsKeepsTheResentOfferUuid() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Filepath outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox(GSON).readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null, GSON);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "snapshot", "fill_change"), kinds(events));
		assertEquals(uuid, events.get(2).parent.uuid);
		assertEquals("posted", events.get(2).parent.origin);
		assertEquals(2, events.get(2).observation.offerSeq);
	}

	@Test
	public void authenticatedPollOfClearedSlotsAfterWorldHopRecordsNothing() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Filepath outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox(GSON).readAll(outbox).get(0).parent.uuid;

		tracker.onClockTick(1_000L, clearedSlots());
		assertEquals(1, new OfferObservationOutbox(GSON).readAll(outbox).size());

		GrandExchangeOffer[] resent = clearedSlots();
		resent[0] = offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10);
		tracker.onClockTick(1_600L, resent);
		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "fill_change"), kinds(events));
		assertEquals(uuid, events.get(1).parent.uuid);
		assertEquals(1, events.get(1).observation.offerSeq);
	}

	@Test
	public void authenticatedLoginWithoutASlotReadAdoptsAndDepartsNothing() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.characterLogout();
		tracker.setSlotReader(null);
		tracker.characterLogin(A);
		for (int slot = 0; slot < 7; slot++)
		{
			tracker.handleOfferChange(slot, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		}
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(7, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20), false);

		assertFalse("with no slot read, nothing is adopted or departed",
			tracker.authenticatedOutboxPath().exists());
		tracker.handleOfferChange(7, offer(GrandExchangeOfferState.SELLING, 555, 7, 1, 20), false);
		assertFalse("an unreconciled slot records nothing live", tracker.authenticatedOutboxPath().exists());
	}

	@Test
	public void authenticatedReplacementDepartsOldOfferThenStartsNewUuid() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath());
		assertEquals(List.of("posted", "departed", "snapshot"), kinds(events));
		assertEquals(2, events.get(1).observation.qtyFilled.intValue());
		assertEquals(events.get(0).parent.uuid, events.get(1).parent.uuid);
		assertFalse(events.get(1).parent.uuid.equals(events.get(2).parent.uuid));
		assertEquals("adopted", events.get(2).parent.origin);
		assertEquals(0, events.get(2).observation.offerSeq);
		com.google.gson.JsonArray offers = new com.google.gson.Gson().fromJson(
			Files.readString(Filepath.Unchecked.getPath(tracker.authenticatedOutboxPath().getParent().joinSegment("offers.json"))),
			com.google.gson.JsonObject.class).getAsJsonArray("offers");
		assertEquals(2, offers.size());
		assertEquals(1, java.util.stream.IntStream.range(0, offers.size())
			.filter(i -> offers.get(i).getAsJsonObject().get("departed").getAsBoolean()).count());
	}

	@Test
	public void aLiveTerminalOfferIsNeverContinuedByAnotherOutcome() throws Exception
	{
		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 4, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 4, 10), false);
		assertEquals("a repeated terminal callback records nothing",
			List.of("posted", "terminal"), kinds(recorded()));

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 6, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);

		List<OfferObservationOutbox.PendingEvent> events = recorded();
		assertEquals(List.of("posted", "terminal", "departed", "terminal", "departed", "terminal"), kinds(events));
		String first = events.get(0).parent.uuid;
		assertEquals(first, events.get(2).parent.uuid);
		assertEquals(4, events.get(2).observation.qtyFilled.intValue());
		assertFalse(first.equals(events.get(3).parent.uuid));
		assertEquals(events.get(3).parent.uuid, events.get(4).parent.uuid);
		assertFalse(events.get(3).parent.uuid.equals(events.get(5).parent.uuid));
		assertEquals("adopted", events.get(5).parent.origin);
	}

	@Test
	public void aRestartedTrackerNeverContinuesATerminalOfferWithAnotherOutcome() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 4, 10), false);
		Filepath outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox(GSON).readAll(outbox).get(0).parent.uuid;

		OfferTracker same = restartedTracker(root);
		login(same, A, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 4, 10));
		same.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 4, 10), false);
		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "terminal", "snapshot"), kinds(events));
		assertEquals(uuid, events.get(2).parent.uuid);
		same.characterLogout();

		OfferTracker other = restartedTracker(root);
		login(other, A, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 6, 10));
		events = new OfferObservationOutbox(GSON).readAll(outbox);
		assertEquals(List.of("posted", "terminal", "snapshot", "departed", "snapshot"), kinds(events));
		assertEquals(uuid, events.get(3).parent.uuid);
		assertFalse(uuid.equals(events.get(4).parent.uuid));
		assertEquals("adopted", events.get(4).parent.origin);
	}

	@Test
	public void aReloadedOfferTakesTerminalFromItsState() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.clock = () -> 1_000L;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.clock = () -> 2_000L;
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SELLING, 554, 7, 0, 10), false);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SOLD, 554, 7, 10, 10), false);
		assertNull(tracker.heldBuyPrice(554));
		// A snapshot whose terminal flag disagrees with the buy's saved state.
		Filepath snapshotPath = tracker.authenticatedOutboxPath().getParent().joinSegment("offers.json");
		com.google.gson.JsonObject snapshot = new com.google.gson.Gson().fromJson(
			Files.readString(Filepath.Unchecked.getPath(snapshotPath)), com.google.gson.JsonObject.class);
		snapshot.getAsJsonArray("offers").forEach(row -> {
			if (row.getAsJsonObject().getAsJsonObject("parent").get("is_buy").getAsBoolean())
			{
				row.getAsJsonObject().addProperty("terminal", false);
			}
		});
		snapshotPath.write(snapshot.toString());
		tracker.authenticatedOutboxPath().delete();

		OfferTracker restarted = restartedTracker(root);
		emptyServer(restarted);
		restarted.characterLogin(A);

		assertNull("the bought Offer is not read as still filling", restarted.heldBuyPrice(554));
	}

	/** One slot polled on a game tick, the rest unreported. */
	private static GrandExchangeOffer[] polled(int slot, GrandExchangeOffer offer)
	{
		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		offers[slot] = offer;
		return offers;
	}

	private List<OfferObservationOutbox.PendingEvent> recorded() throws IOException
	{
		return new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath());
	}

	/** A logged-in recording login with slot 0 seen EMPTY live, so the next Offer there is posted at {@code postedAt}. */
	private void readyToPost(String root, long postedAt)
	{
		tracker.configureAuthenticated(Filepath.Unchecked.getRooted(tmp.getRoot().toPath().resolve(root)));
		tracker.connected("https://example.com", "account-a", "device-a");
		tracker.clock = () -> postedAt;
		login(tracker, A);
	}

	@Test
	public void postedOfferStillUnfilledThreeSecondsLaterRecordsOneSnapshotForEitherSide() throws Exception
	{
		for (GrandExchangeOfferState side : List.of(GrandExchangeOfferState.BUYING, GrandExchangeOfferState.SELLING))
		{
			setUp();
			readyToPost(side.name(), 10_000L);
			GrandExchangeOffer resting = offer(side, 554, 5, 0, 10);
			liveCallback(tracker, 0, resting);
			tracker.onClockTick(10_600L, polled(0, resting));
			tracker.onClockTick(12_999L, polled(0, resting));
			assertEquals(side + ": earlier ticks never qualify", List.of("posted"), kinds(recorded()));

			tracker.onClockTick(13_000L, polled(0, resting));
			liveCallback(tracker, 0, resting);
			tracker.onClockTick(13_800L, polled(0, resting));
			tracker.onClockTick(60_000L, polled(0, resting));

			List<OfferObservationOutbox.PendingEvent> events = recorded();
			assertEquals(side + ": one placement check", List.of("posted", "snapshot"), kinds(events));
			OfferObservationOutbox.PendingEvent check = events.get(1);
			assertEquals(events.get(0).parent.uuid, check.parent.uuid);
			assertEquals(13_000L, check.observation.observedAtMs);
			assertEquals(1L, check.observation.offerSeq);
			assertEquals(0, check.observation.qtyFilled.intValue());
			assertEquals(0L, check.observation.spent.longValue());
			assertEquals(side.name(), check.observation.state);
			assertEquals("posted", check.parent.origin);
			assertEquals(Long.valueOf(10_000L), check.parent.postedAtMs);
		}
	}

	@Test
	public void anyChangeBeforeTheCheckLeavesNoFalseZero() throws Exception
	{
		readyToPost("immediate-partial", 10_000L);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		tracker.onClockTick(14_000L, polled(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10)));
		assertEquals("posted already filling is marketable, not checked", List.of("posted"), kinds(recorded()));

		setUp();
		readyToPost("fill-then-wait", 10_000L);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 10));
		tracker.onClockTick(11_000L, polled(0, offer(GrandExchangeOfferState.SELLING, 554, 5, 3, 10)));
		tracker.onClockTick(14_000L, polled(0, offer(GrandExchangeOfferState.SELLING, 554, 5, 3, 10)));
		assertEquals(List.of("posted", "fill_change"), kinds(recorded()));

		setUp();
		readyToPost("cancelled", 10_000L);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 0, 10));
		tracker.onClockTick(14_000L, polled(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 0, 10)));
		assertEquals(List.of("posted", "terminal"), kinds(recorded()));

		setUp();
		readyToPost("replaced", 10_000L);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 555, 9, 0, 10));
		tracker.onClockTick(14_000L, polled(0, offer(GrandExchangeOfferState.BUYING, 555, 9, 0, 10)));
		assertEquals("a replacement seen without EMPTY is adopted, with no placement to check",
			List.of("posted", "departed", "snapshot"), kinds(recorded()));
		assertEquals(10_000L, recorded().get(2).observation.observedAtMs);
	}

	@Test
	public void aHopOrLostConnectionBeforeTheCheckVouchesForNoWait() throws Exception
	{
		for (GameState interruption : List.of(GameState.HOPPING, GameState.CONNECTION_LOST))
		{
			setUp();
			readyToPost(interruption.name(), 10_000L);
			GrandExchangeOffer resting = offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10);
			liveCallback(tracker, 0, resting);
			tracker.onClockTick(11_000L, polled(0, resting));
			gameState(tracker, interruption);
			gameState(tracker, GameState.LOADING);
			gameState(tracker, GameState.LOGGED_IN);
			liveCallback(tracker, 0, resting);
			tracker.onClockTick(14_000L, polled(0, resting));
			assertEquals(interruption + ": the wait was not watched", List.of("posted"), kinds(recorded()));
		}
	}

	@Test
	public void aSceneLoadAloneKeepsTheCheck() throws Exception
	{
		readyToPost("loading", 10_000L);
		GrandExchangeOffer resting = offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 10);
		liveCallback(tracker, 0, resting);
		gameState(tracker, GameState.LOADING);
		gameState(tracker, GameState.LOGGED_IN);
		tracker.onClockTick(13_000L, polled(0, resting));
		assertEquals(List.of("posted", "snapshot"), kinds(recorded()));
	}

	@Test
	public void aReloginAdoptsWithoutAPlacementCheck() throws Exception
	{
		readyToPost("relogin", 10_000L);
		GrandExchangeOffer resting = offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10);
		liveCallback(tracker, 0, resting);
		tracker.characterLogout();
		login(tracker, A, resting);
		tracker.onClockTick(14_000L, polled(0, resting));
		tracker.onClockTick(15_000L, polled(0, resting));

		List<OfferObservationOutbox.PendingEvent> events = recorded();
		assertEquals("the login's continuation snapshot only", List.of("posted", "snapshot"), kinds(events));
		assertEquals(10_000L, events.get(1).observation.observedAtMs);
	}

	@Test
	public void aLostPluginSessionVouchesForNoWait() throws Exception
	{
		readyToPost("plugin-session", 10_000L);
		GrandExchangeOffer resting = offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 10);
		liveCallback(tracker, 0, resting);
		tracker.disconnected();
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A, resting);
		tracker.onClockTick(14_000L, polled(0, resting));

		List<OfferObservationOutbox.PendingEvent> events = recorded();
		assertEquals("the login's continuation snapshot only", List.of("posted", "snapshot"), kinds(events));
		assertEquals(10_000L, events.get(1).observation.observedAtMs);
	}

	@Test
	public void aNewOfferInTheSameSlotHasItsOwnClock() throws Exception
	{
		readyToPost("reuse", 10_000L);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 0, 10));
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0));
		tracker.clock = () -> 12_000L;
		GrandExchangeOffer second = offer(GrandExchangeOfferState.SELLING, 554, 6, 0, 10);
		liveCallback(tracker, 0, second);
		tracker.onClockTick(13_500L, polled(0, second));
		assertEquals("three seconds from the first post is not enough for the second",
			List.of("posted", "terminal", "departed", "posted"), kinds(recorded()));

		tracker.onClockTick(15_000L, polled(0, second));
		List<OfferObservationOutbox.PendingEvent> events = recorded();
		assertEquals(List.of("posted", "terminal", "departed", "posted", "snapshot"), kinds(events));
		assertEquals(events.get(3).parent.uuid, events.get(4).parent.uuid);
		assertFalse(events.get(0).parent.uuid.equals(events.get(4).parent.uuid));
		assertEquals(15_000L, events.get(4).observation.observedAtMs);
	}

	/** A five-minute UTC boundary (2027-01-15T08:00:00Z); the boundary tests count from it. */
	private static final long BOUNDARY = 1_800_000_000_000L;

	/** One slot per entry polled on a game tick. */
	private static GrandExchangeOffer[] polled(GrandExchangeOffer... offers)
	{
		return java.util.Arrays.copyOf(offers, 8);
	}

	/** {@code uuid}'s observations as kind@ms-after-BOUNDARY=filled. */
	private static List<String> series(List<OfferObservationOutbox.PendingEvent> events, String uuid)
	{
		return events.stream().filter(e -> e.parent.uuid.equals(uuid))
			.map(e -> e.observation.kind + "@" + (e.observation.observedAtMs - BOUNDARY) + "=" + e.observation.qtyFilled)
			.collect(java.util.stream.Collectors.toList());
	}

	@Test
	public void activeOffersRecordOneSnapshotAtEachFiveMinuteBoundaryForEitherSide() throws Exception
	{
		for (GrandExchangeOfferState side : List.of(GrandExchangeOfferState.BUYING, GrandExchangeOfferState.SELLING))
		{
			setUp();
			GrandExchangeOffer active = offer(side, 555, 7, 4, 10);
			tracker.configureAuthenticated(Filepath.Unchecked.getRooted(tmp.getRoot().toPath().resolve("boundary-" + side)));
			tracker.connected("https://example.com", "account-a", "device-a");
			tracker.clock = () -> BOUNDARY + 60_000;
			login(tracker, A, null, active);
			GrandExchangeOffer resting = offer(side, 554, 5, 0, 10);
			liveCallback(tracker, 0, resting);
			tracker.onClockTick(BOUNDARY + 63_000, polled(resting, active));
			tracker.onClockTick(BOUNDARY + 299_999, polled(resting, active));
			tracker.onClockTick(BOUNDARY + 300_600, polled(resting, active));
			tracker.onClockTick(BOUNDARY + 301_200, polled(resting, active));
			liveCallback(tracker, 0, resting);
			tracker.clock = () -> BOUNDARY + 301_500;
			liveCallback(tracker, 1, active);
			tracker.onClockTick(BOUNDARY + 600_600, polled(resting, active));

			List<OfferObservationOutbox.PendingEvent> events = recorded();
			String posted = events.stream().filter(e -> "posted".equals(e.observation.kind)).findFirst().get().parent.uuid;
			String adopted = events.get(0).parent.uuid;
			assertEquals(side + ": zero filled", List.of("posted@60000=0", "snapshot@63000=0",
				"snapshot@300600=0", "snapshot@600600=0"), series(events, posted));
			assertEquals(side + ": reconciled on login, partly filled", List.of("snapshot@60000=4",
				"snapshot@300600=4", "snapshot@600600=4"), series(events, adopted));
			OfferObservationOutbox.PendingEvent last = events.get(events.size() - 1);
			assertEquals(side.name(), last.observation.state);
			assertEquals(28L, last.observation.spent.longValue());
			assertEquals(2L, last.observation.offerSeq);
		}
	}

	/** A recording login at {@code atMs} with every slot seen EMPTY live, so the next Offer in one is posted. */
	private void loggedInAt(String root, long atMs)
	{
		tracker.configureAuthenticated(Filepath.Unchecked.getRooted(tmp.getRoot().toPath().resolve(root)));
		tracker.connected("https://example.com", "account-a", "device-a");
		tracker.clock = () -> atMs;
		login(tracker, A);
	}

	@Test
	public void anObservationRecordedInThePeriodStandsInForItsSnapshot() throws Exception
	{
		loggedInAt("coincident-fill", BOUNDARY + 290_000);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		tracker.onClockTick(BOUNDARY + 293_000, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10)));
		tracker.onClockTick(BOUNDARY + 300_600, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10)));
		tracker.onClockTick(BOUNDARY + 301_200, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10)));
		tracker.clock = () -> BOUNDARY + 450_000;
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10));
		tracker.onClockTick(BOUNDARY + 600_000, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10)));
		List<OfferObservationOutbox.PendingEvent> events = recorded();
		assertEquals(List.of("posted@290000=0", "snapshot@293000=0", "fill_change@300600=3", "snapshot@600000=3"),
			series(events, events.get(0).parent.uuid));

		setUp();
		loggedInAt("boundary-before-check", BOUNDARY + 299_000);
		GrandExchangeOffer resting = offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 10);
		liveCallback(tracker, 0, resting);
		tracker.onClockTick(BOUNDARY + 300_000, polled(resting));
		tracker.onClockTick(BOUNDARY + 302_000, polled(resting));
		tracker.onClockTick(BOUNDARY + 303_000, polled(resting));
		events = recorded();
		assertEquals("the boundary does not wait for the placement check, nor end it",
			List.of("posted@299000=0", "snapshot@300000=0", "snapshot@302000=0"), series(events, events.get(0).parent.uuid));
	}

	@Test
	public void aTerminalOfferRecordsNoBoundarySnapshot() throws Exception
	{
		loggedInAt("terminal", BOUNDARY + 60_000);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		liveCallback(tracker, 1, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 10));
		tracker.onClockTick(BOUNDARY + 100_000, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10),
			offer(GrandExchangeOfferState.SELLING, 555, 7, 2, 10)));
		tracker.onClockTick(BOUNDARY + 120_000, polled(offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10),
			offer(GrandExchangeOfferState.SELLING, 555, 7, 2, 10)));
		GrandExchangeOffer[] terminal = polled(offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10),
			offer(GrandExchangeOfferState.CANCELLED_SELL, 555, 7, 2, 10));
		tracker.onClockTick(BOUNDARY + 200_000, terminal);
		tracker.onClockTick(BOUNDARY + 300_600, terminal);
		tracker.onClockTick(BOUNDARY + 600_600, terminal);
		tracker.clock = () -> BOUNDARY + 601_000;
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0));
		tracker.onClockTick(BOUNDARY + 900_600, polled(null, terminal[1]));

		List<OfferObservationOutbox.PendingEvent> events = recorded();
		assertEquals("the placement check, then nothing after completion",
			List.of("posted@60000=0", "snapshot@100000=0", "terminal@120000=10", "departed@601000=10"),
			series(events, events.get(0).parent.uuid));
		assertEquals(List.of("posted@60000=0", "fill_change@100000=2", "terminal@200000=2"),
			series(events, events.get(1).parent.uuid));
	}

	@Test
	public void aHopOrLostConnectionResumesAtTheFirstObservationWithoutBackfilling() throws Exception
	{
		for (GameState interruption : List.of(GameState.HOPPING, GameState.CONNECTION_LOST))
		{
			for (int filledDuring : new int[]{0, 3})
			{
				setUp();
				loggedInAt(interruption + "-" + filledDuring, BOUNDARY + 60_000);
				liveCallback(tracker, 0, offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 10));
				tracker.onClockTick(BOUNDARY + 100_000, polled(offer(GrandExchangeOfferState.SELLING, 554, 5, 2, 10)));
				tracker.onClockTick(BOUNDARY + 250_000, polled(offer(GrandExchangeOfferState.SELLING, 554, 5, 2, 10)));
				gameState(tracker, interruption);
				gameState(tracker, GameState.LOADING);
				gameState(tracker, GameState.LOGGED_IN);
				// The first tick polls the cleared slots before the client resends them.
				tracker.onClockTick(BOUNDARY + 609_400, polled(offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0)));
				GrandExchangeOffer resumed = offer(GrandExchangeOfferState.SELLING, 554, 5, 2 + filledDuring, 10);
				tracker.clock = () -> BOUNDARY + 610_000;
				liveCallback(tracker, 0, resumed);
				tracker.onClockTick(BOUNDARY + 610_600, polled(resumed));
				tracker.onClockTick(BOUNDARY + 900_600, polled(resumed));

				List<OfferObservationOutbox.PendingEvent> events = recorded();
				String resumedAt = (filledDuring == 0 ? "snapshot" : "fill_change") + "@610000=" + (2 + filledDuring);
				assertEquals(interruption + " filling " + filledDuring + ": once, at its own time, across two boundaries",
					List.of("posted@60000=0", "fill_change@100000=2", resumedAt, "snapshot@900600=" + (2 + filledDuring)),
					series(events, events.get(0).parent.uuid));
			}
		}
	}

	@Test
	public void aLoginResumesFromTheReconciledStateWithoutBackfillingOrLeaking() throws Exception
	{
		loggedInAt("offline-gap", BOUNDARY + 60_000);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		tracker.onClockTick(BOUNDARY + 100_000, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10)));
		Filepath characterA = tracker.authenticatedOutboxPath();
		tracker.characterLogout();

		tracker.clock = () -> BOUNDARY + 200_000;
		login(tracker, B, offer(GrandExchangeOfferState.SELLING, 556, 9, 1, 4));
		tracker.onClockTick(BOUNDARY + 300_600, polled(offer(GrandExchangeOfferState.SELLING, 556, 9, 1, 4)));
		List<OfferObservationOutbox.PendingEvent> other = recorded();
		assertEquals("another Character's Offer in the same Slot", List.of("snapshot@200000=1", "snapshot@300600=1"),
			series(other, other.get(0).parent.uuid));
		tracker.characterLogout();

		tracker.clock = () -> BOUNDARY + 1_000_000;
		login(tracker, A, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10));
		tracker.onClockTick(BOUNDARY + 1_000_600, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10)));
		tracker.onClockTick(BOUNDARY + 1_200_000, polled(offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10)));
		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox(GSON).readAll(characterA);
		assertEquals(List.of("posted@60000=0", "fill_change@100000=2", "snapshot@1000000=6", "snapshot@1200000=6"),
			series(events, events.get(0).parent.uuid));
		assertEquals(4, events.size());
	}

	@Test
	public void partitionsDoNotShareFiles() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertFalse(root.exists());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Filepath first = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		tracker.connected("https://example.com", "account-b", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		Filepath second = tracker.authenticatedOutboxPath();

		assertFalse(first.equals(second));
		assertEquals(1, new OfferObservationOutbox(GSON).readAll(first).size());
		assertEquals(1, new OfferObservationOutbox(GSON).readAll(second).size());
	}

	// Re-linking issues a new Linked device. The Character's history must come
	// with it: an empty partition would drop the operator's held buy, and with
	// it break-even, for items bought before the re-link.
	@Test
	public void reLinkedDeviceResumesTheCharactersPartitionAndHeldBuy() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		assertTrue(tracker.characterVerified());
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		Filepath first = tracker.authenticatedOutboxPath();
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));

		tracker.connected("https://example.com", "account-a", "device-b");
		login(tracker, A);
		assertTrue(tracker.characterVerified());
		assertEquals(first, tracker.authenticatedOutboxPath());
		assertEquals("the buy made on the earlier device is still held", Long.valueOf(5), tracker.heldBuyPrice(554));
	}

	@Test
	public void oneAccountKeepsSeveralCharactersApart() throws Exception
	{
		Filepath root = evidenceRoot();
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Filepath first = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		login(tracker, B);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 5, 0, 10), false);

		assertFalse(first.equals(tracker.authenticatedOutboxPath()));
		assertEquals(List.of("character-a", "character-b"), characterIds(PartitionedOfferEvidence.selectAll(GSON, root,
			"https://example.com", "account-a")));
		assertEquals(List.of(), characterIds(PartitionedOfferEvidence.selectAll(GSON, root,
			"https://example.com", "account-b")));
	}

	private static List<String> characterIds(List<PartitionedOfferEvidence.Partition> partitions)
	{
		return partitions.stream().map(partition -> partition.characterId).collect(java.util.stream.Collectors.toList());
	}

	@Test
	public void concurrentClientsOpenTheirOwnCharactersPartitions() throws Exception
	{
		ExecutorService clients = Executors.newFixedThreadPool(2);
		try
		{
			for (int round = 0; round < 8; round++)
			{
				Filepath root = Filepath.Unchecked.getRooted(tmp.getRoot().toPath()).joinSegment("concurrent-" + round);
				PartitionedOfferEvidence first = new PartitionedOfferEvidence(GSON, root);
				PartitionedOfferEvidence second = new PartitionedOfferEvidence(GSON, root);
				first.connected("https://example.com", "account-a");
				second.connected("https://example.com", "account-a");
				CountDownLatch ready = new CountDownLatch(2);
				CountDownLatch start = new CountDownLatch(1);
				Future<Boolean> a = clients.submit(() -> {
					ready.countDown();
					start.await();
					return loginOrBusy(first, A);
				});
				Future<Boolean> b = clients.submit(() -> {
					ready.countDown();
					start.await();
					return loginOrBusy(second, B);
				});
				assertTrue(ready.await(5, TimeUnit.SECONDS));
				start.countDown();
				Boolean boundA = a.get(10, TimeUnit.SECONDS);
				Boolean boundB = b.get(10, TimeUnit.SECONDS);
				// A nonblocking loser retries after both first attempts have released the lock.
				if (boundA == null)
				{
					boundA = first.login(A);
				}
				if (boundB == null)
				{
					boundB = second.login(B);
				}
				assertTrue("each Character opens its own partition", boundA && boundB);
				assertEquals(List.of("character-a", "character-b"), characterIds(PartitionedOfferEvidence.selectAll(GSON,
					root, "https://example.com", "account-a")));
			}
		}
		finally
		{
			clients.shutdownNow();
		}
	}

	private static Boolean loginOrBusy(PartitionedOfferEvidence evidence, DetectedCharacter character) throws IOException
	{
		try
		{
			return evidence.login(character);
		}
		catch (PartitionedOfferEvidence.BindingBusyException e)
		{
			return null;
		}
	}

	@Test
	public void recordingLeavesLegacyHistoryAndAuthenticatedQueuesUntouched() throws Exception
	{
		Path data = tmp.getRoot().toPath().resolve("flipcopilot");
		Files.createDirectories(data);
		java.util.Map<String, String> legacy = new java.util.LinkedHashMap<>();
		legacy.put("trades.json", "legacy-history");
		legacy.put("trades.backup.json", "legacy-backup");
		legacy.put("trades.wal.jsonl", "legacy-wal");
		legacy.put("offer-observations.outbox.jsonl", "legacy-outbox");
		legacy.put("offer-observations.dead-letter.jsonl", "legacy-dead-letter");
		legacy.put("offer-observation-sequences.json", "legacy-sequences");
		for (java.util.Map.Entry<String, String> file : legacy.entrySet())
		{
			Files.writeString(data.resolve(file.getKey()), file.getValue());
		}

		Filepath legacyRoot = Filepath.Unchecked.getRooted(data).joinSegment("authenticated");
		OfferTracker old = restartedTracker(legacyRoot);
		login(old, A);
		old.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 5, 0, 10), false);
		assertFalse(new OfferObservationOutbox(GSON).readAll(old.authenticatedOutboxPath()).isEmpty());
		java.util.Map<String, String> before = storeContents(legacyRoot);

		tracker.configureAuthenticated(evidenceRoot());
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		assertEquals(2, new OfferObservationOutbox(GSON).readAll(tracker.authenticatedOutboxPath()).size());
		tracker.characterLogout();
		tracker.register(new EventBus());
		tracker.unregister(new EventBus());

		java.util.Set<String> expected = new java.util.TreeSet<>(legacy.keySet());
		expected.add("authenticated");
		java.util.Set<String> found = new java.util.TreeSet<>();
		try (java.util.stream.Stream<Path> children = Files.list(data))
		{
			children.forEach(child -> found.add(child.getFileName().toString()));
		}
		assertEquals(expected, found);
		assertEquals(before, storeContents(legacyRoot));
		for (java.util.Map.Entry<String, String> file : legacy.entrySet())
		{
			assertEquals(file.getKey(), file.getValue(), Files.readString(data.resolve(file.getKey())));
		}
	}

	/** Without a configured partition there is nowhere to record: nothing is kept and nothing throws. */
	@Test
	public void anUnconfiguredTrackerRecordsNothing()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.characterLogin(A);
		tracker.characterLogout();
		assertFalse(tracker.isRecording());
		assertNull(tracker.heldBuyPrice(554));
	}

	private static class FakeOffer implements GrandExchangeOffer
	{
		private final GrandExchangeOfferState state;
		private final int itemId;
		private final long price;
		private int qtySold;
		private final int qtyTotal;
		private final long spent;

		FakeOffer(GrandExchangeOfferState state, int itemId, long price, int qtySold, int qtyTotal)
		{
			this(state, itemId, price, qtySold, qtyTotal, price * qtySold);
		}

		FakeOffer(GrandExchangeOfferState state, int itemId, long price, int qtySold, int qtyTotal, long spent)
		{
			this.state = state;
			this.itemId = itemId;
			this.price = price;
			this.qtySold = qtySold;
			this.qtyTotal = qtyTotal;
			this.spent = spent;
		}

		@Override
		public int getQuantitySold()
		{
			return qtySold;
		}

		@Override
		public int getItemId()
		{
			return itemId;
		}

		@Override
		public int getTotalQuantity()
		{
			return qtyTotal;
		}

		@Override
		public long getPrice()
		{
			return price;
		}

		@Override
		public long getSpent()
		{
			return spent;
		}

		@Override
		public GrandExchangeOfferState getState()
		{
			return state;
		}
	}
}
