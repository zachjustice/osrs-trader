package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.highlight.LastBuyPriceCache;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.Executor;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.eventbus.EventBus;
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
 * writes into the real ~/.runelite/flipcopilot.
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
		tracker = new OfferTracker(null, null);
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
	}

	private static List<String> kinds(List<OfferObservationOutbox.PendingEvent> events)
	{
		return events.stream().map(e -> e.observation.kind).collect(java.util.stream.Collectors.toList());
	}

	@Test
	public void connectedCharacterRecordsCumulativeEvidenceAndDeparture() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath());
		assertEquals(List.of("posted", "fill_change", "terminal", "departed"), kinds(events));
		assertEquals(List.of(0L, 1L, 2L, 3L), events.stream()
			.map(e -> e.observation.offerSeq).collect(java.util.stream.Collectors.toList()));
		assertEquals(10, events.get(3).observation.qtyFilled.intValue());
		assertEquals(events.get(0).parent.uuid, events.get(3).parent.uuid);
		assertEquals("posted", events.get(3).parent.origin);
		com.google.gson.JsonObject stored = new com.google.gson.Gson().fromJson(
			Files.readString(tracker.authenticatedOutboxPath().getParent().resolve("offers.json")),
			com.google.gson.JsonObject.class);
		assertEquals(1, stored.get("format_version").getAsInt());
		assertEquals("account-a", stored.get("user_id").getAsString());
		assertTrue(stored.getAsJsonArray("offers").get(0).getAsJsonObject().get("departed").getAsBoolean());
		com.google.gson.JsonObject checkpoint = new com.google.gson.Gson().fromJson(
			Files.readString(tracker.authenticatedOutboxPath().getParent().resolve("offer-observation-sequences.json")),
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
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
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
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		assertTrue(tracker.connected("https://example.com", "account-a", "device-a"));
		assertFalse(tracker.connected("https://example.com", "account-a", "device-a"));
		assertTrue(tracker.connected("https://example.com", "account-b", "device-a"));
	}

	@Test
	public void isRecordingFollowsTheConnectedLogin()
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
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
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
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

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath());
		assertTrue(tracker.isRecording());
		assertEquals(List.of("snapshot", "fill_change"), kinds(events));
		assertEquals("adopted", events.get(0).parent.origin);
		assertEquals(4, events.get(1).observation.qtyFilled.intValue());
	}

	@Test
	public void connectedInGameAfterAHopWaitsForTheHopsLiveCallbacks() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		for (int slot = 0; slot < 8; slot++)
		{
			liveCallback(tracker, slot, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0));
		}
		gameState(tracker, GameState.HOPPING);
		tracker.connected("https://example.com", "account-a", "device-a");
		emptyServer(tracker);

		tracker.connectedInGame(A);
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));

		assertTrue(new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath()).isEmpty());
	}

	@Test
	public void retiredCharacterCallbacksAreNotReplayedIntoTheNextCharacter() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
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

		assertTrue(new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath()).isEmpty());
	}

	@Test
	public void connectedInGameDoesNotRestartARecordingLogin() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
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
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SOLD, 555, 7, 20, 20), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath());
		assertEquals(4, events.size());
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
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path first = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		login(tracker, B);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		Path second = tracker.authenticatedOutboxPath();

		assertTrue(tracker.characterVerified());
		assertFalse(first.equals(second));
		List<OfferObservationOutbox.PendingEvent> aEvents = new OfferObservationOutbox().readAll(first);
		List<OfferObservationOutbox.PendingEvent> bEvents = new OfferObservationOutbox().readAll(second);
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
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10));
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));

		tracker.characterLogout();
		login(tracker, B);

		assertNull(tracker.heldBuyPrice(554));
	}

	/** Every file under {@code root}, by relative path, with its bytes: the store as it stands on disk. */
	private static java.util.Map<String, String> storeContents(Path root) throws IOException
	{
		java.util.Map<String, String> files = new java.util.TreeMap<>();
		try (java.util.stream.Stream<Path> walk = Files.walk(root))
		{
			for (Path path : walk.filter(Files::isRegularFile).collect(java.util.stream.Collectors.toList()))
			{
				files.put(root.relativize(path).toString(), Files.readString(path));
			}
		}
		return files;
	}

	private OfferTracker restartedTracker(Path root)
	{
		OfferTracker restarted = new OfferTracker(null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		return restarted;
	}

	@Test
	public void aLoginDetectionHasNotNamedBindsNothing() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");

		tracker.connectedInGame(null);

		assertFalse(tracker.isRecording());
		assertFalse(tracker.characterVerified());
		assertTrue("no Character, no partition files", !Files.exists(root) || storeContents(root).isEmpty());
	}

	@Test
	public void aCharacterPartitionMarkedForAnotherRecordingKeyIsRefusedAndLeftIntact() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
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
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://EXAMPLE.com:443/", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;
		Files.delete(outbox.getParent().resolve("offer-observation-sequences.json"));
		Files.delete(outbox.getParent().resolve("offers.json"));

		OfferTracker restarted = new OfferTracker(null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(outbox);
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
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;
		Files.delete(outbox);

		OfferTracker restarted = new OfferTracker(null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(outbox);
		assertEquals(List.of("snapshot", "fill_change"), kinds(events));
		assertEquals(uuid, events.get(0).parent.uuid);
		assertEquals(1, events.get(0).observation.offerSeq);
		assertEquals(2, events.get(1).observation.offerSeq);
	}

	@Test
	public void authenticatedRestartWithAnEmptySlotDepartsThePriorOfferWithoutInventingItsEnd() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String oldUuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A);
		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(outbox);
		assertEquals(List.of("posted", "departed"), kinds(events));
		assertEquals(oldUuid, events.get(1).parent.uuid);
		assertEquals(1, events.get(1).observation.offerSeq);
		assertNull("absence is no fill", events.get(1).observation.qtyFilled);
		assertNull(events.get(1).observation.spent);
		com.google.gson.JsonObject snapshot = new com.google.gson.Gson().fromJson(
			Files.readString(outbox.getParent().resolve("offers.json")), com.google.gson.JsonObject.class);
		assertEquals(0, snapshot.getAsJsonObject("slot_occupants").size());
		assertTrue(snapshot.getAsJsonArray("offers").get(0).getAsJsonObject().get("departed").getAsBoolean());

		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		events = new OfferObservationOutbox().readAll(outbox);
		assertEquals(List.of("posted", "departed", "posted"), kinds(events));
		assertEquals("posted", events.get(2).parent.origin);
		assertFalse(oldUuid.equals(events.get(2).parent.uuid));
	}

	@Test
	public void authenticatedRestartWithADifferentOfferDepartsTheOldAndAdoptsTheNew() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String oldUuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20));

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(outbox);
		assertEquals(List.of("posted", "departed", "snapshot"), kinds(events));
		assertEquals(oldUuid, events.get(1).parent.uuid);
		assertNull(events.get(1).observation.qtyFilled);
		assertEquals("adopted", events.get(2).parent.origin);
		assertFalse(oldUuid.equals(events.get(2).parent.uuid));
		assertEquals(0, events.get(2).observation.offerSeq);
		com.google.gson.JsonObject snapshot = new com.google.gson.Gson().fromJson(
			Files.readString(outbox.getParent().resolve("offers.json")), com.google.gson.JsonObject.class);
		assertEquals(events.get(2).parent.uuid, snapshot.getAsJsonObject("slot_occupants").get("0").getAsString());
	}

	@Test
	public void authenticatedRelogWithClearedLoginSlotsKeepsTheResentOfferUuid() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, A, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(outbox);
		assertEquals(List.of("posted", "snapshot", "fill_change"), kinds(events));
		assertEquals(uuid, events.get(2).parent.uuid);
		assertEquals("posted", events.get(2).parent.origin);
		assertEquals(2, events.get(2).observation.offerSeq);
	}

	@Test
	public void authenticatedPollOfClearedSlotsAfterWorldHopRecordsNothing() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;

		tracker.onClockTick(1_000L, clearedSlots());
		assertEquals(1, new OfferObservationOutbox().readAll(outbox).size());

		GrandExchangeOffer[] resent = clearedSlots();
		resent[0] = offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10);
		tracker.onClockTick(1_600L, resent);
		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(outbox);
		assertEquals(List.of("posted", "fill_change"), kinds(events));
		assertEquals(uuid, events.get(1).parent.uuid);
		assertEquals(1, events.get(1).observation.offerSeq);
	}

	@Test
	public void authenticatedLoginWithoutASlotReadAdoptsAndDepartsNothing() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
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
			Files.exists(tracker.authenticatedOutboxPath()));
		tracker.handleOfferChange(7, offer(GrandExchangeOfferState.SELLING, 555, 7, 1, 20), false);
		assertFalse("an unreconciled slot records nothing live", Files.exists(tracker.authenticatedOutboxPath()));
	}

	@Test
	public void authenticatedReplacementDepartsOldOfferThenStartsNewUuid() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20), false);

		List<OfferObservationOutbox.PendingEvent> events = new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath());
		assertEquals(List.of("posted", "departed", "snapshot"), kinds(events));
		assertEquals(2, events.get(1).observation.qtyFilled.intValue());
		assertEquals(events.get(0).parent.uuid, events.get(1).parent.uuid);
		assertFalse(events.get(1).parent.uuid.equals(events.get(2).parent.uuid));
		assertEquals("adopted", events.get(2).parent.origin);
		assertEquals(0, events.get(2).observation.offerSeq);
		com.google.gson.JsonArray offers = new com.google.gson.Gson().fromJson(
			Files.readString(tracker.authenticatedOutboxPath().getParent().resolve("offers.json")),
			com.google.gson.JsonObject.class).getAsJsonArray("offers");
		assertEquals(2, offers.size());
		assertEquals(1, java.util.stream.IntStream.range(0, offers.size())
			.filter(i -> offers.get(i).getAsJsonObject().get("departed").getAsBoolean()).count());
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
		return new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath());
	}

	/** A logged-in recording login with slot 0 seen EMPTY live, so the next Offer there is posted at {@code postedAt}. */
	private void readyToPost(String root, long postedAt)
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve(root));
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

	@Test
	public void partitionsDoNotShareFiles() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertFalse(Files.exists(root));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path first = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		tracker.connected("https://example.com", "account-b", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		Path second = tracker.authenticatedOutboxPath();

		assertFalse(first.equals(second));
		assertEquals(1, new OfferObservationOutbox().readAll(first).size());
		assertEquals(1, new OfferObservationOutbox().readAll(second).size());
	}

	// Re-linking issues a new Linked device. The Character's history must come
	// with it: an empty partition would drop the operator's held buy, and with
	// it break-even, for items bought before the re-link.
	@Test
	public void reLinkedDeviceResumesTheCharactersPartitionAndHeldBuy() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		assertTrue(tracker.characterVerified());
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		Path first = tracker.authenticatedOutboxPath();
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
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path first = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		login(tracker, B);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 5, 0, 10), false);

		assertFalse(first.equals(tracker.authenticatedOutboxPath()));
		assertEquals(List.of("character-a", "character-b"), characterIds(PartitionedOfferEvidence.selectAll(root,
			"https://example.com", "account-a")));
		assertEquals(List.of(), characterIds(PartitionedOfferEvidence.selectAll(root,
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
				Path root = tmp.getRoot().toPath().resolve("concurrent-" + round);
				PartitionedOfferEvidence first = new PartitionedOfferEvidence(root, id -> "");
				PartitionedOfferEvidence second = new PartitionedOfferEvidence(root, id -> "");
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
				assertEquals(List.of("character-a", "character-b"), characterIds(PartitionedOfferEvidence.selectAll(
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

	/**
	 * The files the removed no-login mode kept sit beside the partitions root,
	 * where an old install left them. A full recording cycle neither reads nor
	 * rewrites nor adds to them, and creates none of their siblings.
	 */
	@Test
	public void recordingNeverTouchesTheFilesTheRemovedLocalModeKept() throws Exception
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

		tracker.configureAuthenticated(data.resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, A);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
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
		assertEquals("nothing is created beside the partitions root", expected, found);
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
		private final int qtySold;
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
