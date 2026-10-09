package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.highlight.LastBuyPriceCache;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.Executor;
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
 * Verifies OfferTracker's per-slot state machine: uuid assignment, which
 * transitions get persisted, and how posted/completed times are recorded.
 * Constructed with null Client/ItemManager -- neither is touched by
 * handleOfferChange (only adoptActiveOffers touches Client, exercised here
 * via the testable adoptOffers(GrandExchangeOffer[]) seam instead, and
 * loadModel() for register()'s WAL-replay logic), and resolveItemName
 * degrades to "" when itemManager is null.
 *
 * livePath is always redirected into a JUnit TemporaryFolder -- the field
 * defaults to the real ~/.runelite/flipcopilot/trades.json, and leaving that
 * default in place here would make every test run write a fake trade record
 * into the same file the production plugin and `flip web` treat as real
 * account history.
 */
public class OfferTrackerTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	private OfferTracker tracker;

	@Before
	public void setUp()
	{
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		// Synchronous by default so assertions can run immediately after a
		// handleOfferChange call without waiting on a real background thread.
		tracker.writeExecutor = Runnable::run;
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
	private static void login(OfferTracker tracker, String character, GrandExchangeOffer... live)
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
	public void connectedCharacterRecordsCumulativeEvidenceAndDepartureWithoutLegacyWrites() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, "Character A");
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
		assertEquals("device-a", checkpoint.get("device_id").getAsString());
		assertEquals("https://example.com", checkpoint.get("origin").getAsString());
		assertEquals(3, checkpoint.getAsJsonObject("sequences").get(events.get(0).parent.uuid).getAsLong());
		assertEquals("https://example.com", events.get(0).origin);
		assertEquals("account-a", events.get(0).userId);
		assertEquals("device-a", events.get(0).deviceId);
		assertFalse(Files.exists(tracker.livePath));
		assertFalse(Files.exists(tracker.walPath));
	}

	// Regression: break-even vanished for an item being sold once the Plugin
	// session recorded into the authenticated partition, because Holdings read
	// only the legacy trades.json model that mode never writes.
	@Test
	public void heldBuyPrice_isKnownFromTheAuthenticatedPartition() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, "Character A");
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
		login(tracker, "Character A");
		assertTrue(tracker.isRecording());
		tracker.characterLogout();
		assertFalse(tracker.isRecording());
		login(tracker, "Character A");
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

		tracker.connectedInGame("Character A");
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

		tracker.connectedInGame("Character A");
		liveCallback(tracker, 0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));

		assertTrue(new OfferObservationOutbox().readAll(tracker.authenticatedOutboxPath()).isEmpty());
	}

	@Test
	public void connectedInGameDoesNotRestartARecordingLogin() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, "Character A");
		tracker.setSlotReader((origin, userId, deviceId, listener) -> {
			throw new AssertionError("a recording login must not be reconciled again");
		});

		tracker.connectedInGame("Character A");

		assertTrue(tracker.isRecording());
	}

	@Test
	public void watchedOfferFirstSeenTerminalRecordsOpenPostBeforeFinalState() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, "Character A");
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
	public void connectedRecorderStopsAtLogoutAndRejectsDifferentCharacter() throws Exception
	{
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path path = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		login(tracker, "Character B");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		assertEquals(1, new OfferObservationOutbox().readAll(path).size());
		assertTrue(tracker.characterMismatch());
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
		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		restarted.livePath = tmp.getRoot().toPath().resolve("trades.json");
		restarted.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		restarted.writeExecutor = Runnable::run;
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		return restarted;
	}

	@Test
	public void aUsernameBoundStoreMismatchesTheAccountHashIdentityAndIsLeftIntact() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");
		// Before the account-hash change the character key was the username.
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		List<OfferObservationOutbox.PendingEvent> before = new OfferObservationOutbox().readAll(outbox);
		java.util.Map<String, String> store = storeContents(root);
		assertEquals(List.of("posted"), kinds(before));

		// The same Account and device now name the character by account hash.
		OfferTracker updated = restartedTracker(root);
		login(updated, "account:42", offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10));
		updated.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10), false);

		assertTrue("a different character key is a mismatch", updated.characterMismatch());
		assertFalse("and records nothing", updated.isRecording());
		assertEquals("the old evidence and the binding are untouched; nothing is migrated, relabeled or added",
			store, storeContents(root));
		assertEquals(before.size(), new OfferObservationOutbox().readAll(outbox).size());

		// The old key still owns its partition; the mismatch is not sticky.
		updated.characterLogout();
		login(updated, "Character A", offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10));
		assertFalse(updated.characterMismatch());
		assertTrue(updated.isRecording());
	}

	@Test
	public void aLoginWithNeitherAnAccountHashNorAUsernameBindsNothingAndIsNotAMismatch() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://example.com", "account-a", "device-a");

		tracker.characterLogin("");
		tracker.characterLogin(null);

		assertFalse(tracker.isRecording());
		assertFalse(tracker.characterMismatch());
		assertTrue("no character, no partition files", !Files.exists(root) || storeContents(root).isEmpty());
	}

	@Test
	public void authenticatedRestartRecoversUuidAndSequenceFromPendingEvidence() throws Exception
	{
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.connected("https://EXAMPLE.com:443/", "account-a", "device-a");
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;
		Files.delete(outbox.getParent().resolve("offer-observation-sequences.json"));
		Files.delete(outbox.getParent().resolve("offers.json"));

		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, "character a", offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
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
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;
		Files.delete(outbox);

		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, "Character A", offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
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
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String oldUuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, "Character A");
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
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String oldUuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, "Character A", offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20));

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
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), false);
		Path outbox = tracker.authenticatedOutboxPath();
		String uuid = new OfferObservationOutbox().readAll(outbox).get(0).parent.uuid;

		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		restarted.configureAuthenticated(root);
		restarted.connected("https://example.com", "account-a", "device-a");
		login(restarted, "Character A", offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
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
		login(tracker, "Character A");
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
		login(tracker, "Character A");
		tracker.characterLogout();
		tracker.setSlotReader(null);
		tracker.characterLogin("Character A");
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
		login(tracker, "Character A");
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

	@Test
	public void authenticatedPartitionsDoNotShareFilesOrReadLegacyEvidence() throws Exception
	{
		OfferPusher legacyPusher = new OfferPusher(null);
		legacyPusher.outboxPath = tmp.getRoot().toPath().resolve("legacy-observations.outbox.jsonl");
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, legacyPusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("legacy-offer-observation-sequences.json");
		tracker.writeExecutor = Runnable::run;
		Files.writeString(tracker.livePath, "legacy-history");
		Files.writeString(tracker.walPath, "legacy-wal");
		Files.writeString(legacyPusher.outboxPath, "legacy-outbox");
		Files.writeString(tracker.sequencePath, "legacy-sequences");
		Path root = tmp.getRoot().toPath().resolve("authenticated");
		tracker.configureAuthenticated(root);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertFalse(Files.exists(root));
		tracker.connected("https://example.com", "account-a", "device-a");
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		Path first = tracker.authenticatedOutboxPath();
		tracker.characterLogout();
		tracker.connected("https://example.com", "account-b", "device-a");
		login(tracker, "Character A");
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 555, 7, 0, 20), false);
		Path second = tracker.authenticatedOutboxPath();

		assertFalse(first.equals(second));
		assertEquals(1, new OfferObservationOutbox().readAll(first).size());
		assertEquals(1, new OfferObservationOutbox().readAll(second).size());
		assertEquals("legacy-history", Files.readString(tracker.livePath));
		assertEquals("legacy-wal", Files.readString(tracker.walPath));
		assertEquals("legacy-outbox", Files.readString(legacyPusher.outboxPath));
		assertEquals("legacy-sequences", Files.readString(tracker.sequencePath));
	}

	// Builds an offer whose getSpent() diverges from price * qtySold, so a
	// test can prove OfferTracker.persist() reads getSpent() directly
	// rather than deriving it from price and quantity itself.
	private static FakeOffer offerWithSpent(GrandExchangeOfferState state, int itemId, long price, int qtySold, int qtyTotal, long spent)
	{
		return new FakeOffer(state, itemId, price, qtySold, qtyTotal, spent);
	}

	// This test used to assert a non-null tradeStartedAt here, on the
	// assumption that a live GrandExchangeOfferChanged for an untracked slot
	// means "the operator just placed this". That assumption was the bug
	// (OfferTracker class doc, rule 1): login replays the same event for
	// offers that were already on the book, so the tracker was stamping
	// hour-old orders with the login time. The offer is still recorded in
	// full -- only the claim about WHEN it was placed is withdrawn.
	@Test
	public void firstSeenBuyingOffer_onSlotNeverSeenEmpty_recordsUnknownPostedTime()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertTrue(record.uuid != null && !record.uuid.isEmpty());
		assertEquals(true, record.buy);
		assertEquals("BUYING", record.state);
		assertNull(record.completedAtMs);
		assertNull(record.tradeStartedAt);
	}

	// The other half of rule 1: once the tracker has watched a slot go
	// empty, an offer appearing there IS one it saw placed, and the posted
	// time is real. Without this case the fix above would look like "never
	// record a posted time", which would be its own bug.
	@Test
	public void buyingOfferOnSlotSeenEmpty_recordsPostedTime()
	{
		long before = System.currentTimeMillis();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertTrue(record.tradeStartedAt != null);
		assertTrue(record.tradeStartedAt >= before);
	}

	// A slot reported EMPTY by adoptOffers at login counts as observed too,
	// which is the common real path: the operator logs in with some slots
	// free and places an offer into one of them a minute later.
	@Test
	public void slotSeenEmptyDuringAdoption_laterOfferRecordsPostedTime()
	{
		tracker.adoptOffers(new GrandExchangeOffer[]{offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0)});
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		assertTrue(onlyRecord().tradeStartedAt != null);
	}

	// Rule 1 must not fire on a genuinely observed placement that fills
	// inside the same tick. The tracker saw the slot empty, so the posted
	// time is real even though units are already sold -- see the comment in
	// handleOfferChange for why quantity is deliberately not a signal here.
	@Test
	public void offerFilledOnTheTickItAppears_stillRecordsPostedTime()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);

		assertTrue(onlyRecord().tradeStartedAt != null);
	}

	@Test
	public void intermediatePartialFillTick_isNotPersistedAsANewRecord()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		String uuidAfterFirst = onlyRecord().uuid;

		// Same slot, still BUYING, quantity progressed -- an intermediate
		// tick, not a new post or a terminal state.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 400, 1000), false);

		assertEquals(1, tracker.model.trades.get(0).h.offers.size());
		assertEquals(uuidAfterFirst, onlyRecord().uuid);
		// Confirms the intermediate tick's quantity was NOT written --
		// only post and terminal events persist.
		assertEquals(0, onlyRecord().qtyFilled);
	}

	@Test
	public void terminalStateReusesSameUuidAndRecordsCompletion()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		String postedUuid = onlyRecord().uuid;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);

		assertEquals(1, tracker.model.trades.get(0).h.offers.size());
		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals(postedUuid, record.uuid);
		assertEquals("BOUGHT", record.state);
		assertEquals(1000, record.qtyFilled);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void persistedRecord_readsSpentFromOfferNotDerivedFromPriceTimesQty()
	{
		// Regression test for Change 6: the GE can fill a buy below the
		// operator's typed price and refund the difference, so getSpent()
		// (900) can legitimately differ from price * quantitySold (5 * 1000
		// = 5000). persist() must read getSpent() directly rather than
		// deriving it.
		tracker.handleOfferChange(0, offerWithSpent(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000, 900), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals(5, record.price);
		assertEquals(900, record.spent);
	}

	@Test
	public void largeOfferValues_surviveHistoryAndObservation() throws IOException
	{
		StubPusher pusher = useObservationTracker();
		long price = 3_000_000_000L;
		long spent = 6_000_000_000L;
		tracker.handleOfferChange(0, offerWithSpent(GrandExchangeOfferState.BOUGHT, 554, price, 2, 2, spent), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals(price, record.price);
		assertEquals(spent, record.spent);
		assertEquals(price, pusher.enqueued.get(0).parent.price);
		assertEquals(Long.valueOf(spent), pusher.enqueued.get(0).observation.spent);
		OfferHistoryFile.OfferRecord persisted = new OfferHistoryWal().readAll(tracker.walPath).get(0).offer;
		assertEquals(price, persisted.price);
		assertEquals(spent, persisted.spent);
	}

	@Test
	public void terminalBuy_updatesLastBuyPriceCacheImmediately()
	{
		// Regression test: SellOfferHighlighter's break-even coloring reads
		// LastBuyPriceCache, which never re-fetches an item once it's been
		// looked up once. Without OfferTracker pushing the fresh price the
		// moment a buy completes, the highlight would keep using whatever
		// price (or lack of one) happened to be cached before this trade,
		// for the rest of the session.
		LastBuyPriceCache cache = new LastBuyPriceCache(null, null);
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, cache);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		// A posted (not yet filled) offer must not touch the cache -- only
		// checked implicitly, since a premature get(554) here would trigger
		// a real fetch attempt against the null FlipApiClient above.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 2074162, 0, 1000), false);

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 2074162, 1000, 1000), false);
		assertEquals(Long.valueOf(2074162), cache.get(554));
	}

	@Test
	public void largeBuyPrice_updatesCacheWithoutTruncation()
	{
		LastBuyPriceCache cache = new LastBuyPriceCache(null, null);
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, cache);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offerWithSpent(GrandExchangeOfferState.BOUGHT, 554, 3_000_000_000L, 1, 1, 3_000_000_000L), false);
		assertEquals(Long.valueOf(3_000_000_000L), cache.get(554));
	}

	@Test
	public void partiallyFilledBuy_updatesLastBuyPriceCacheBeforeTheOfferCompletes()
	{
		// Regression test: an operator can sell units bought by an offer
		// that has not yet fully filled (e.g. bought 2 of a 5-item buy
		// order). Before this fix, LastBuyPriceCache was only pushed to on
		// the terminal BOUGHT/CANCELLED_BUY event, so the break-even
		// highlight kept coloring against whatever price was cached from an
		// earlier, unrelated completed flip until this offer finished too.
		LastBuyPriceCache cache = new LastBuyPriceCache(null, null);
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, cache);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		// An earlier, already-completed flip for the same item at a
		// different price -- must not linger once the new buy starts filling.
		cache.set(554, 200);

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 100, 0, 5), false);
		assertEquals(Long.valueOf(200), cache.get(554));

		// Still BUYING (not terminal), but 2 of 5 have filled.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 100, 2, 5), false);
		assertEquals(Long.valueOf(100), cache.get(554));
	}

	// The Sidebar shows break-even only while the operator still holds part
	// of what they bought (issue #151). heldBuyPrice() answers that, and
	// which buy to break even on, from the operator's own offers -- never
	// from market prices.

	@Test
	public void heldBuyPrice_nothingBeforeAnyBuyFills()
	{
		useSteppingClock();
		assertNull(tracker.heldBuyPrice(554));

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertNull(tracker.heldBuyPrice(554));
	}

	@Test
	public void heldBuyPrice_whileBoughtAndNotYetSold()
	{
		useSteppingClock();
		boughtTen(554, 5);

		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));
		assertNull(tracker.heldBuyPrice(555));
	}

	@Test
	public void heldBuyPrice_unitsFromAStillFillingBuy()
	{
		useSteppingClock();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10), false);

		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));
	}

	@Test
	public void heldBuyPrice_afterAPartialSell_butNotAfterTheRestSells()
	{
		useSteppingClock();
		boughtTen(554, 5);

		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SELLING, 554, 7, 0, 10), false);
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SELLING, 554, 7, 4, 10), false);
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));

		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SOLD, 554, 7, 10, 10), false);
		assertNull(tracker.heldBuyPrice(554));
	}

	// The price comes from the client the moment the new buy fills. The
	// server's last buy price lags until the next outbox drain.
	@Test
	public void heldBuyPrice_isTheNewBuyWhenOneFollowsACompletedFlip()
	{
		useSteppingClock();
		boughtTen(554, 5);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.SOLD, 554, 7, 10, 10), false);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		assertNull(tracker.heldBuyPrice(554));

		tracker.handleOfferChange(2, offer(GrandExchangeOfferState.BOUGHT, 554, 9, 5, 5), false);
		assertEquals(Long.valueOf(9), tracker.heldBuyPrice(554));
	}

	// A sale of units the operator never bought through the GE (loot) is
	// not part of a flip. It must not cancel out a later buy.
	@Test
	public void heldBuyPrice_aBuyThatFollowsASaleOfLoot()
	{
		useSteppingClock();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SOLD, 554, 7, 50, 50), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		assertNull(tracker.heldBuyPrice(554));

		boughtTen(554, 5);
		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));
	}

	@Test
	public void heldBuyPrice_nothingFromACancelledBuyThatNeverFilled()
	{
		useSteppingClock();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 0, 10), false);

		assertNull(tracker.heldBuyPrice(554));
	}

	// A buy cancelled with nothing filled cost nothing, so the units still
	// held keep the earlier buy's price.
	@Test
	public void heldBuyPrice_ignoresALaterBuyCancelledWithNothingFilled()
	{
		useSteppingClock();
		boughtTen(554, 5);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.BUYING, 554, 9, 0, 10), false);
		tracker.handleOfferChange(1, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 9, 0, 10), false);

		assertEquals(Long.valueOf(5), tracker.heldBuyPrice(554));
	}

	// An unfinished row that is in no GE slot (frozen by an older build, or
	// ended while the plugin was off) keeps its own time, so a later sell
	// still clears it instead of it counting as the latest offer forever.
	@Test
	public void heldBuyPrice_aStaleUnfinishedBuyIsClearedByALaterSell()
	{
		OfferHistoryFile.OfferRecord stale = new OfferHistoryFile.OfferRecord();
		stale.uuid = "stale-buy";
		stale.id = 554;
		stale.buy = true;
		stale.price = 5;
		stale.qtyFilled = 4;
		stale.qtyTotal = 10;
		stale.state = "BUYING";
		tracker.model.upsert(554, "Water rune", stale);

		useSteppingClock();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SOLD, 554, 7, 4, 4), false);

		assertNull(tracker.heldBuyPrice(554));
	}

	@Test
	public void heldBuyPrice_survivesARestartFromTheSavedHistory()
	{
		useSteppingClock();
		boughtTen(554, 5);
		tracker.unregister(new EventBus());

		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		restarted.livePath = tracker.livePath;
		restarted.walPath = tracker.walPath;
		restarted.writeExecutor = Runnable::run;
		restarted.loadModel();

		assertEquals(Long.valueOf(5), restarted.heldBuyPrice(554));
	}

	/** A strictly increasing clock, so every completion has its own time. */
	private void useSteppingClock()
	{
		long[] now = {1_000L};
		tracker.clock = () -> now[0]++;
	}

	/** Buys ten of `itemId` at `price` in slot 0 and collects them. */
	private void boughtTen(int itemId, long price)
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, itemId, price, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, itemId, price, 10, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
	}

	@Test
	public void repeatedTerminalEvent_isNotPersistedASecondTime()
	{
		// Regression test: a slot can, in principle, report the same
		// terminal state more than once before it next reports EMPTY (e.g.
		// RuneLite refiring while a filled offer sits uncollected). The
		// second such event must be dropped -- otherwise completedAtMs
		// would be overwritten with a later, wrong timestamp on every
		// refire.
		// Below COMPACT_EVERY_N_EVENTS, every persist() call appends to the
		// WAL (never a full trades.json rewrite) -- count WAL appends as the
		// proxy for "was persist() called".
		CountingWal counting = new CountingWal();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), counting, null, null, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);
		assertEquals(2, counting.appendCount);
		OfferHistoryFile.OfferRecord firstCompletion = onlyRecord();

		// Same terminal state, same slot, offer not yet cleared to EMPTY.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);

		assertEquals(2, counting.appendCount);
		assertEquals(1, tracker.model.trades.get(0).h.offers.size());
		assertEquals(firstCompletion.completedAtMs, onlyRecord().completedAtMs);
	}

	@Test
	public void eventsBelowThreshold_onlyAppendToWal_snapshotUntouched() throws IOException
	{
		for (int i = 0; i < 19; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}
		// 19 posts persisted (the paired EMPTY events aren't persisted
		// events at all), well under COMPACT_EVERY_N_EVENTS (20).

		assertFalse("trades.json must not be written until the compaction threshold",
			Files.exists(tracker.livePath));
		assertTrue("the WAL is where events land below the threshold",
			Files.exists(tracker.walPath));
	}

	@Test
	public void reachingThreshold_writesFullSnapshotAndClearsWal() throws IOException
	{
		for (int i = 0; i < 20; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}

		assertTrue("the 20th persisted event compacts into a full snapshot",
			Files.exists(tracker.livePath));
		assertFalse("compaction clears the WAL it just folded in",
			Files.exists(tracker.walPath));
	}

	@Test
	public void callbackDurablyEnqueuesObservationButDoesNotPushImmediately() throws IOException
	{
		DurableTrackingPusher pusher = durableTrackingPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		assertEquals(1, pusher.pending().size());
		assertEquals("an offer callback must not cause an immediate request", 0, pusher.drainCount);
	}

	@Test
	public void tradesCompactionCannotClearObservationOutbox() throws IOException
	{
		// Parent history and observation delivery have independent durable
		// files. Rewriting trades.json and clearing trades.wal.jsonl must not
		// affect observations waiting for their shared boundary batch.
		DurableTrackingPusher pusher = durableTrackingPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;

		for (int i = 0; i < 20; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}

		assertEquals("all 20 observations remain independent of offer-history compaction",
			20, pusher.pending().size());
		assertEquals(0, pusher.drainCount);
		assertTrue("trades.json is rewritten on compaction as before",
			Files.exists(tracker.livePath));
		assertFalse("the WAL is still cleared on compaction, independent of push status",
			Files.exists(tracker.walPath));
	}

	@Test
	public void offerHistoryWalReplayDoesNotDuplicateObservationOutbox() throws IOException
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = "recovered-uuid";
		record.id = 554;
		record.buy = true;
		record.price = 5;
		record.state = "BOUGHT";
		record.completedAtMs = 1000L;

		StubPusher pusher = new StubPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;
		new OfferHistoryWal().append(tracker.walPath, new OfferHistoryWal.Entry(554, "Fire rune", record));

		tracker.loadModel();

		assertEquals("the compact parent WAL is not the observation outbox", 0, pusher.enqueued.size());
		assertEquals(0, pusher.drainCount);
	}

	@Test
	public void compactionWriteFailure_fallsBackToAppendingTheTriggeringEventToWal() throws IOException
	{
		// Regression test for buildCompactionTask's onWriteFailure callback:
		// if the threshold-triggered trades.json rewrite itself fails (disk
		// full, permission error, ...), the event that triggered it must not
		// be silently dropped -- it has to land in the WAL instead, same as
		// every event below the threshold. Nothing else in this test file
		// exercises that fallback.
		OfferHistoryFile failingHistoryFile = new OfferHistoryFile()
		{
			@Override
			public void writeJson(Path path, String json) throws IOException
			{
				throw new IOException("simulated disk failure");
			}
		};
		tracker = new OfferTracker(null, null, failingHistoryFile, new OfferHistoryWal(), null, null, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		for (int i = 0; i < 20; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}

		assertFalse("a failed snapshot write must not leave a partial/corrupt trades.json",
			Files.exists(tracker.livePath));
		assertTrue("the 20th event must survive in the WAL when the compaction that would"
			+ " have folded it in fails", Files.exists(tracker.walPath));
		assertEquals("all 20 persisted events (19 pre-threshold appends plus the 20th"
			+ " triggering event) must be recoverable from the WAL after a failed compaction",
			20, new OfferHistoryWal().readAll(tracker.walPath).size());
	}

	@Test
	public void unregister_forcesCompactionBelowThreshold()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		tracker.unregister(new EventBus());

		assertTrue("unregister() must flush a fresh snapshot even below the threshold",
			Files.exists(tracker.livePath));
		assertFalse(Files.exists(tracker.walPath));
	}

	@Test
	public void unregister_blocksUntilTheSnapshotActuallyReachesDiskOnARealExecutor() throws Exception
	{
		// Regression test: unregister()'s compaction used to be pure
		// fire-and-forget (writeExecutor.execute(...) without waiting), so a
		// client process exiting right after unregister() returned could
		// beat the background write to disk -- defeating the "guaranteed
		// checkpoint" the WAL crash-recovery design relies on. A synchronous
		// stand-in executor (Runnable::run, used by every other test in this
		// file) can't catch that race since it always finishes "in time" by
		// construction, so this test uses a real background thread with an
		// artificial delay instead.
		java.util.concurrent.ExecutorService realExecutor = java.util.concurrent.Executors.newSingleThreadExecutor();
		try
		{
			tracker.writeExecutor = command -> realExecutor.execute(() -> {
				try
				{
					Thread.sleep(50);
				}
				catch (InterruptedException e)
				{
					Thread.currentThread().interrupt();
				}
				command.run();
			});

			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.unregister(new EventBus());

			assertTrue("unregister() must not return before the snapshot write it triggered lands on disk",
				Files.exists(tracker.livePath));
		}
		finally
		{
			realExecutor.shutdownNow();
		}
	}

	@Test
	public void register_replaysPendingWalEntriesFromPriorCrash() throws IOException
	{
		// Simulate a crash: an event was appended to the WAL but the
		// tracker never reached the compaction threshold or a clean
		// unregister(), so trades.json (missing here) predates it.
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = "recovered-uuid";
		record.id = 554;
		record.buy = true;
		record.price = 5;
		record.state = "BOUGHT";
		record.completedAtMs = 1000L;
		new OfferHistoryWal().append(tracker.walPath, new OfferHistoryWal.Entry(554, "Fire rune", record));

		tracker.loadModel();

		assertEquals(1, tracker.model.trades.size());
		assertEquals("recovered-uuid", onlyRecord().uuid);
		// Recovery folds the replayed entry into a fresh snapshot immediately.
		assertTrue(Files.exists(tracker.livePath));
		assertFalse(Files.exists(tracker.walPath));
	}

	@Test
	public void slotReturningToEmptyThenReused_getsANewUuid()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);
		String firstUuid = onlyRecord().uuid;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 555, 10, 0, 500), false);

		assertEquals(2, tracker.model.trades.size());
		String secondUuid = tracker.model.trades.get(1).h.offers.get(0).uuid;
		assertTrue(!firstUuid.equals(secondUuid));
	}

	@Test
	public void adoptedOffer_hasNullPostedTime()
	{
		// adopted=true simulates a slot already active before the tracker
		// started watching it (plugin startup / login snapshot).
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 1000), true);

		assertNull(onlyRecord().tradeStartedAt);
	}

	@Test
	public void cancelledBuyIsTerminalAndClassifiedAsBuy()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 300, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals("CANCELLED_BUY", record.state);
		assertEquals(true, record.buy);
		assertEquals(300, record.qtyFilled);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void cancelledSellIsTerminalAndClassifiedAsSell()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_SELL, 554, 5, 700, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals("CANCELLED_SELL", record.state);
		assertEquals(false, record.buy);
		assertEquals(700, record.qtyFilled);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void itemNameResolution_degradesToEmptyStringWithoutItemManager()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		assertEquals("", tracker.model.trades.get(0).name);
	}

	@Test
	public void adoptOffers_nullArray_doesNothing()
	{
		tracker.adoptOffers(null);

		assertTrue(tracker.model.trades.isEmpty());
	}

	@Test
	public void adoptOffers_slotAlreadyTerminalAtStartup_isRecordedOnceWithUnknownPostedTime()
	{
		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		offers[3] = offer(GrandExchangeOfferState.SOLD, 555, 20, 500, 500);

		tracker.adoptOffers(offers);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals("SOLD", record.state);
		assertEquals(3, record.slot);
		assertNull(record.tradeStartedAt);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void adoptOffers_skipsSlotsAlreadyTracked()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		String uuidBeforeAdopt = onlyRecord().uuid;

		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		offers[0] = offer(GrandExchangeOfferState.BUYING, 999, 1, 0, 1);
		tracker.adoptOffers(offers);

		// Slot 0 is already tracked -- adoptOffers must not touch it.
		assertEquals(1, tracker.model.trades.size());
		assertEquals(uuidBeforeAdopt, onlyRecord().uuid);
	}

	// Builds the history a previous session left behind for an offer still
	// on the book: one non-terminal record in the given slot.
	private void seedOpenRecord(String uuid, int slot, int itemId, boolean buy, int price, int qtyFilled, int qtyTotal, Long postedAtMs, String state)
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = uuid;
		record.id = itemId;
		record.buy = buy;
		record.price = price;
		record.qtyFilled = qtyFilled;
		record.qtyTotal = qtyTotal;
		record.slot = slot;
		record.state = state;
		record.tradeStartedAt = postedAtMs;
		tracker.model.upsert(itemId, "Seeded", record);
	}

	private List<OfferHistoryFile.OfferRecord> recordsFor(int itemId)
	{
		for (OfferHistoryFile.TradeEntry entry : tracker.model.trades)
		{
			if (entry.id == itemId)
			{
				return entry.h.offers;
			}
		}
		return java.util.Collections.emptyList();
	}

	// The ghost-row case, end to end (OfferTracker class doc, rule 2). A
	// previous session recorded a buy at 16:55 and then the client
	// restarted mid-fill. The offer coming back must reuse that row, not
	// start a second one -- otherwise the first row is orphaned in a
	// non-terminal state forever, and every consumer reading "open offers"
	// sees a phantom order stuck at its pre-restart fill count.
	@Test
	public void offerStillOnTheBookAfterRestart_reusesItsPreviousRowAndPostedTime()
	{
		seedOpenRecord("ghost-uuid", 3, 565, true, 335, 0, 22544, 1000L, "BUYING");

		// Same offer, seen fresh (no tracked state), now 18,117 filled.
		tracker.adoptOffers(new GrandExchangeOffer[]{null, null, null,
			offer(GrandExchangeOfferState.BUYING, 565, 335, 18117, 22544)});
		tracker.handleOfferChange(3, offer(GrandExchangeOfferState.CANCELLED_BUY, 565, 335, 18117, 22544), false);

		List<OfferHistoryFile.OfferRecord> records = recordsFor(565);
		assertEquals("one real order must stay one row", 1, records.size());
		OfferHistoryFile.OfferRecord record = records.get(0);
		assertEquals("ghost-uuid", record.uuid);
		assertEquals(Long.valueOf(1000L), record.tradeStartedAt);
		assertEquals("CANCELLED_BUY", record.state);
		assertEquals(18117, record.qtyFilled);
	}

	// A FINISHED offer must never lend its uuid to a later one that happens
	// to match on item, price and quantity -- re-attaching there would
	// overwrite a real historical row via PluginJson.upsert. A duplicate row
	// costs an analysis a ghost; an overwrite costs the operator a record
	// they cannot rebuild.
	@Test
	public void completedOfferDoesNotLendItsUuidToAnIdenticalLaterOffer()
	{
		seedOpenRecord("finished-uuid", 3, 565, true, 335, 22544, 22544, 1000L, "BOUGHT");

		tracker.handleOfferChange(3, offer(GrandExchangeOfferState.BUYING, 565, 335, 0, 22544), false);

		List<OfferHistoryFile.OfferRecord> records = recordsFor(565);
		assertEquals(2, records.size());
		assertFalse("finished-uuid".equals(records.get(1).uuid));
	}

	// Re-attach is keyed on the offer's identity, not on how far it has
	// filled -- the fill count is exactly what moved while nobody watched.
	// But a DIFFERENT offer in the same slot (here, a different price) must
	// not match.
	@Test
	public void offerWithADifferentPriceDoesNotReuseTheOpenRow()
	{
		seedOpenRecord("ghost-uuid", 3, 565, true, 335, 0, 22544, 1000L, "BUYING");

		tracker.handleOfferChange(3, offer(GrandExchangeOfferState.BUYING, 565, 340, 0, 22544), false);

		assertEquals(2, recordsFor(565).size());
	}

	@Test
	public void observationsPreserveEveryCumulativeChangeAndIncreaseSequence()
	{
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offerWithSpent(GrandExchangeOfferState.BUYING, 554, 5, 0, 10, 0), false);
		// Several units arrived in one cumulative callback. It remains one
		// observed cumulative change, not three invented unit timestamps.
		tracker.handleOfferChange(0, offerWithSpent(GrandExchangeOfferState.BUYING, 554, 5, 3, 10, 14), false);
		tracker.handleOfferChange(0, offerWithSpent(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10, 48), false);

		assertEquals(3, pusher.enqueued.size());
		assertEquals("posted", pusher.enqueued.get(0).observation.kind);
		assertEquals(0, pusher.enqueued.get(0).observation.offerSeq);
		assertEquals("fill_change", pusher.enqueued.get(1).observation.kind);
		assertEquals(Integer.valueOf(3), pusher.enqueued.get(1).observation.qtyFilled);
		assertEquals(Long.valueOf(14), pusher.enqueued.get(1).observation.spent);
		assertEquals(1, pusher.enqueued.get(1).observation.offerSeq);
		assertEquals("terminal", pusher.enqueued.get(2).observation.kind);
		assertEquals(2, pusher.enqueued.get(2).observation.offerSeq);
	}

	@Test
	public void identicalRepeatedCallbackCreatesNoObservation()
	{
		StubPusher pusher = useObservationTracker();
		GrandExchangeOffer partial = offerWithSpent(GrandExchangeOfferState.BUYING, 554, 5, 3, 10, 14);
		tracker.handleOfferChange(0, partial, true);
		tracker.handleOfferChange(0, partial, false);

		assertEquals(1, pusher.enqueued.size());
	}

	@Test
	public void cancelledOfferCreatesTerminalObservation()
	{
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 4, 10), false);

		assertEquals(2, pusher.enqueued.size());
		assertEquals("terminal", pusher.enqueued.get(1).observation.kind);
		assertEquals("CANCELLED_BUY", pusher.enqueued.get(1).observation.state);
		assertEquals(Integer.valueOf(4), pusher.enqueued.get(1).observation.qtyFilled);
	}

	@Test
	public void postAndTerminalParentUpdatesWaitForSharedBatch()
	{
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);

		assertEquals(2, pusher.enqueued.size());
		assertEquals("BUYING", pusher.enqueued.get(0).parent.state);
		assertEquals("BOUGHT", pusher.enqueued.get(1).parent.state);
		assertEquals(0, pusher.drainCount);
	}

	@Test
	public void unchangedActiveOfferGetsOneSnapshotOnEachUtcBoundary()
	{
		StubPusher pusher = useObservationTracker();
		GrandExchangeOffer active = offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10);
		tracker.onClockTick(299_999L, new GrandExchangeOffer[]{active});
		tracker.handleOfferChange(0, active, true);
		tracker.onClockTick(300_001L, new GrandExchangeOffer[]{active});
		tracker.onClockTick(599_999L, new GrandExchangeOffer[]{active});
		tracker.onClockTick(600_001L, new GrandExchangeOffer[]{active});

		assertEquals("adoption plus two boundary snapshots", 3, pusher.enqueued.size());
		assertEquals("snapshot", pusher.enqueued.get(1).observation.kind);
		assertEquals(300_001L, pusher.enqueued.get(1).observation.observedAtMs);
		assertEquals(600_001L, pusher.enqueued.get(2).observation.observedAtMs);
		assertEquals("one shared drain per crossed boundary", 2, pusher.drainCount);
	}

	@Test
	public void queuedBoundaryDrainPersistsCallbackAppendedBeforeItRuns() throws Exception
	{
		DurableTrackingPusher pusher = durableTrackingPusher();
		QueuedExecutor queued = new QueuedExecutor();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = queued;
		GrandExchangeOffer active = offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10);

		tracker.handleOfferChange(0, active, true);
		String uuid = pusher.pending().get(0).observation.offerUuid;
		tracker.onClockTick(299_999L, null);
		tracker.onClockTick(300_001L, null); // queues, but does not yet drain
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10), false);

		queued.runAll();

		assertEquals(Long.valueOf(1), new OfferObservationSequences().load(tracker.sequencePath).get(uuid));
		assertEquals(1, pusher.drainCount);
	}

	@Test
	public void adoptedOfferGetsObservationButNoFabricatedPost()
	{
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(2, offer(GrandExchangeOfferState.SELLING, 554, 5, 2, 10), true);

		assertNull(onlyRecord().tradeStartedAt);
		assertEquals("snapshot", pusher.enqueued.get(0).observation.kind);
		assertNull(pusher.enqueued.get(0).parent.postedAtMs);
	}

	@Test
	public void slotReplacementCannotAttachObservationToOldUuid()
	{
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		String oldUuid = pusher.enqueued.get(0).observation.offerUuid;
		// Simulate a missed EMPTY event followed by a different slot occupant.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20), false);

		assertEquals(2, pusher.enqueued.size());
		assertFalse(oldUuid.equals(pusher.enqueued.get(1).observation.offerUuid));
		assertEquals("snapshot", pusher.enqueued.get(1).observation.kind);
	}

	@Test
	public void terminalOfferThenSameIdentityReplacementGetsNewUuidAndTerminal()
	{
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		String oldUuid = pusher.enqueued.get(0).observation.offerUuid;

		// The EMPTY callback between these two identical orders was missed.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		String replacementUuid = pusher.enqueued.get(2).observation.offerUuid;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);

		assertFalse(oldUuid.equals(replacementUuid));
		assertEquals("the replacement terminal must not be mistaken for a duplicate of the old one",
			"terminal", pusher.enqueued.get(3).observation.kind);
		assertEquals(replacementUuid, pusher.enqueued.get(3).observation.offerUuid);
	}

	@Test
	public void failedOutboxAppendDoesNotAdvanceStateAndExactCallbackRetries() throws Exception
	{
		FailingPusher pusher = new FailingPusher();
		pusher.failEnqueue = true;
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertEquals(0, pusher.enqueued.size());

		pusher.failEnqueue = false;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);

		assertEquals(1, pusher.enqueued.size());
		assertEquals("posted", pusher.enqueued.get(0).observation.kind);
		assertEquals(0, pusher.enqueued.get(0).observation.offerSeq);

		// A failed terminal append must not set terminalPersisted: the same
		// terminal callback retries it once, then later duplicate terminals
		// remain suppressed.
		pusher.failEnqueue = true;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		assertEquals(1, pusher.enqueued.size());
		pusher.failEnqueue = false;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		assertEquals(2, pusher.enqueued.size());
		assertEquals("terminal", pusher.enqueued.get(1).observation.kind);
		assertEquals(1, pusher.enqueued.get(1).observation.offerSeq);
	}

	@Test
	public void failedTerminalAppendSurvivesEmptyAndRetriesAtBoundary() throws Exception
	{
		FailingPusher pusher = new FailingPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		pusher.failEnqueue = true;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		assertEquals(1, pusher.enqueued.size());

		pusher.failEnqueue = false;
		tracker.onClockTick(299_999L, null);
		tracker.onClockTick(300_001L, null);

		assertEquals(2, pusher.enqueued.size());
		assertEquals("terminal", pusher.enqueued.get(1).observation.kind);
		assertEquals(1, pusher.drainCount);
	}

	@Test
	public void sequenceWriteFailureKeepsOutboxEventAndBlocksDrainUntilRetry() throws Exception
	{
		DurableTrackingPusher pusher = durableTrackingPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.sequenceFile = new FailOnceSequences();
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		assertEquals("append precedes sequence persistence, so a crash remains recoverable", 1, pusher.pending().size());

		tracker.onClockTick(299_999L, null);
		tracker.onClockTick(300_001L, null);
		assertEquals(1, pusher.pending().size());
		assertEquals(0, pusher.pending().get(0).observation.offerSeq);
		assertEquals("failed high-water persistence blocks the shared request", 0, pusher.drainCount);

		tracker.onClockTick(600_001L, null);
		assertEquals(1, pusher.drainCount);
	}

	@Test
	public void crashAfterOutboxAppendRecoversHighWaterBeforeFirstDrain() throws Exception
	{
		DurableTrackingPusher firstPusher = durableTrackingPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, firstPusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		OfferObservationOutbox.PendingEvent original = firstPusher.pending().get(0);

		// Simulate process loss in the intentional interval after the outbox
		// fsync and before any five-minute high-water checkpoint.
		DurableTrackingPusher restartedPusher = durableTrackingPusher();
		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, restartedPusher, null);
		restarted.livePath = tracker.livePath;
		restarted.walPath = tracker.walPath;
		restarted.sequencePath = tracker.sequencePath;
		restarted.writeExecutor = Runnable::run;
		restarted.loadObservationState();

		assertEquals(Long.valueOf(0), new OfferObservationSequences().load(restarted.sequencePath)
			.get(original.observation.offerUuid));
		restarted.onClockTick(299_999L, null);
		restarted.onClockTick(300_001L, null);
		assertEquals(1, restartedPusher.drainCount);
		assertEquals(original.observation.eventId, restartedPusher.pending().get(0).observation.eventId);
	}

	@Test
	public void unreadableSequenceFileStillRecoversPendingOutboxHighWater()
	{
		RecoveryPusher pusher = new RecoveryPusher("open-uuid", 7);
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.sequenceFile = new FailingLoadSequences();
		tracker.writeExecutor = Runnable::run;
		seedOpenRecord("open-uuid", 3, 565, true, 335, 0, 22544, null, "BUYING");

		tracker.loadObservationState();
		tracker.handleOfferChange(3, offer(GrandExchangeOfferState.BUYING, 565, 335, 1, 22544), true);

		assertEquals(1, pusher.enqueued.size());
		assertEquals(8, pusher.enqueued.get(0).observation.offerSeq);
	}

	@Test
	public void observationSequenceSurvivesRestartAfterAcknowledgedEventLeavesOutbox() throws Exception
	{
		DurableTrackingPusher firstPusher = durableTrackingPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, firstPusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);
		// Acknowledge only after the boundary gate has persisted sequence 0.
		tracker.onClockTick(299_999L, null);
		tracker.onClockTick(300_001L, null);
		OfferObservationOutbox.PendingEvent first = firstPusher.pending().get(0);
		Files.delete(firstPusher.outboxPath); // Simulates the server acknowledging sequence 0.

		OfferPusher restartedPusher = new OfferPusher(null);
		restartedPusher.outboxPath = firstPusher.outboxPath;
		restartedPusher.deadLetterPath = firstPusher.deadLetterPath;
		OfferTracker restarted = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, restartedPusher, null);
		restarted.livePath = tracker.livePath;
		restarted.walPath = tracker.walPath;
		restarted.sequencePath = tracker.sequencePath;
		restarted.writeExecutor = Runnable::run;
		restarted.model = tracker.model;
		restarted.loadObservationState();
		restarted.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10), true);

		List<OfferObservationOutbox.PendingEvent> pending = restartedPusher.pending();
		assertEquals(1, pending.size());
		assertFalse(first.observation.eventId.equals(pending.get(0).observation.eventId));
		assertEquals(1, pending.get(0).observation.offerSeq);
	}

	@Test
	public void flushBeforeExitDeliversTheLocalOutboxWhileStillRegistered()
	{
		// RuneLite never stops plugins when its window closes, so unregister's
		// flush does not run then; the plugin calls this on ClientShutdown.
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);

		tracker.flushBeforeExit();

		assertEquals(1, pusher.shutdownFlushCount);
		assertTrue(Files.exists(tracker.livePath));
	}

	@Test
	public void flushBeforeExitLeavesAuthenticatedEvidenceQueued()
	{
		StubPusher pusher = useObservationTracker();
		tracker.configureAuthenticated(tmp.getRoot().toPath().resolve("authenticated"));

		tracker.flushBeforeExit();

		assertEquals(0, pusher.shutdownFlushCount);
	}

	@Test
	public void unregisterAttemptsOneFinalSharedFlush()
	{
		StubPusher pusher = useObservationTracker();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);

		tracker.unregister(new EventBus());

		assertEquals(1, pusher.shutdownFlushCount);
	}

	@Test
	public void flushBeforeExitGivesDeliveryOnlyWhatCompactionLeft()
	{
		StubPusher pusher = useObservationTracker();
		AtomicLong nanos = useExitClock();
		Executor inner = tracker.writeExecutor;
		tracker.writeExecutor = command -> {
			inner.execute(command);
			nanos.addAndGet(TimeUnit.SECONDS.toNanos(3));
		};
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);

		tracker.flushBeforeExit();

		assertEquals(1, pusher.shutdownFlushCount);
		assertEquals(OfferTracker.EXIT_FLUSH_BUDGET.toNanos() - TimeUnit.SECONDS.toNanos(3), pusher.lastTimeoutNanos);
	}

	@Test
	public void flushBeforeExitUsesThePositiveDeliveryBudgetItChecked()
	{
		StubPusher pusher = useObservationTracker();
		AtomicInteger reads = new AtomicInteger();
		long start = 1_000L;
		long deadline = start + OfferTracker.EXIT_FLUSH_BUDGET.toNanos();
		tracker.nanoClock = () -> {
			int read = reads.incrementAndGet();
			// The old second delivery read would see an expired deadline.
			return read < 5 ? start : read == 5 ? deadline - 1 : deadline;
		};
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);

		tracker.flushBeforeExit();

		assertEquals(1, pusher.shutdownFlushCount);
		assertEquals(1, pusher.lastTimeoutNanos);
		assertEquals(5, reads.get());
	}

	@Test
	public void flushBeforeExitSkipsEverythingAfterCompactionExhaustsTheBudget() throws Exception
	{
		StubPusher pusher = useObservationTracker();
		AtomicLong nanos = useExitClock();
		Executor inner = tracker.writeExecutor;
		tracker.writeExecutor = command -> {
			inner.execute(command);
			nanos.addAndGet(OfferTracker.EXIT_FLUSH_BUDGET.toNanos());
		};
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);
		tracker.sequenceFile = new CountingSequences();

		tracker.flushBeforeExit();

		assertTrue("compaction already started, so it still lands", Files.exists(tracker.livePath));
		assertEquals(0, ((CountingSequences) tracker.sequenceFile).writes);
		assertEquals(0, pusher.shutdownFlushCount);
	}

	@Test
	public void flushBeforeExitSkipsPersistenceAndDeliveryWhenPreparationConsumesTheRemainder() throws Exception
	{
		FailingPusher pusher = new FailingPusher();
		prepareTracker(pusher);
		AtomicLong nanos = useExitClock();
		tracker.sequenceFile = new CountingSequences();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);
		pusher.failEnqueue = true;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		pusher.failEnqueue = false;
		pusher.onEnqueue = () -> nanos.addAndGet(OfferTracker.EXIT_FLUSH_BUDGET.toNanos());

		tracker.flushBeforeExit();

		assertEquals("the deferred terminal was still prepared once", 2, pusher.enqueued.size());
		assertEquals(0, ((CountingSequences) tracker.sequenceFile).writes);
		assertEquals(0, pusher.shutdownFlushCount);
	}

	@Test
	public void flushBeforeExitSkipsDeliveryWhenSequencePersistenceConsumesTheRemainder() throws Exception
	{
		StubPusher pusher = useObservationTracker();
		AtomicLong nanos = useExitClock();
		CountingSequences sequences = new CountingSequences();
		sequences.onWrite = () -> nanos.addAndGet(OfferTracker.EXIT_FLUSH_BUDGET.toNanos());
		tracker.sequenceFile = sequences;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);

		tracker.flushBeforeExit();

		assertEquals(1, sequences.writes);
		assertEquals(0, pusher.shutdownFlushCount);
	}

	@Test
	public void flushBeforeExitDoesNotDeliverWhenSequencePersistenceFailsAndKeepsTheOutboxEvent() throws Exception
	{
		DurableTrackingPusher pusher = durableTrackingPusher();
		prepareTracker(pusher);
		useExitClock();
		tracker.sequenceFile = new FailOnceSequences();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), false);

		tracker.flushBeforeExit();

		assertEquals(0, pusher.flushCount);
		assertEquals(1, pusher.pending().size());
		assertEquals(0, pusher.pending().get(0).observation.offerSeq);
	}

	@Test
	public void flushBeforeExitSkipsPreparationPersistenceAndDeliveryWhenInterrupted() throws Exception
	{
		StubPusher pusher = useObservationTracker();
		useExitClock();
		CountingSequences sequences = new CountingSequences();
		tracker.sequenceFile = sequences;
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10), true);

		Thread.currentThread().interrupt();
		try
		{
			tracker.flushBeforeExit();
			assertTrue("the interrupt is preserved", Thread.currentThread().isInterrupted());
		}
		finally
		{
			Thread.interrupted();
		}

		assertEquals(0, sequences.writes);
		assertEquals(0, pusher.shutdownFlushCount);
		assertEquals("the event stays queued for the next session", 1, pusher.enqueued.size());
	}

	private AtomicLong useExitClock()
	{
		AtomicLong nanos = new AtomicLong(1_000L);
		tracker.nanoClock = nanos::get;
		return nanos;
	}

	private void prepareTracker(OfferPusher pusher)
	{
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.sequencePath = tmp.getRoot().toPath().resolve("sequences.json");
		tracker.writeExecutor = Runnable::run;
	}

	private StubPusher useObservationTracker()
	{
		StubPusher pusher = new StubPusher();
		prepareTracker(pusher);
		return pusher;
	}

	private DurableTrackingPusher durableTrackingPusher()
	{
		DurableTrackingPusher pusher = new DurableTrackingPusher();
		pusher.outboxPath = tmp.getRoot().toPath().resolve("observation-outbox.jsonl");
		pusher.deadLetterPath = tmp.getRoot().toPath().resolve("dead-letter.jsonl");
		return pusher;
	}

	private OfferHistoryFile.OfferRecord onlyRecord()
	{
		return tracker.model.trades.get(tracker.model.trades.size() - 1).h.offers.get(0);
	}

	private static class CountingWal extends OfferHistoryWal
	{
		int appendCount;

		@Override
		public void append(Path path, Entry entry) throws IOException
		{
			appendCount++;
			super.append(path, entry);
		}
	}

	/** A pusher stub with no real FlipApiClient -- enqueue/drainPending are
	 * overridden so it never touches it, only records what it was given. */
	private static class StubPusher extends OfferPusher
	{
		List<OfferObservationOutbox.PendingEvent> enqueued = new java.util.ArrayList<>();
		int drainCount;
		int shutdownFlushCount;
		long lastTimeoutNanos;

		StubPusher()
		{
			super(null);
		}

		@Override
		void enqueue(OfferObservationOutbox.PendingEvent entry) throws IOException
		{
			enqueued.add(entry);
		}

		@Override
		void drainPending(Executor callbackExecutor)
		{
			drainCount++;
		}

		@Override
		void flushAndAwait(Executor executor, long timeout, java.util.concurrent.TimeUnit unit)
		{
			shutdownFlushCount++;
			lastTimeoutNanos = unit.toNanos(timeout);
		}
	}

	/** Uses the production fsynced queue while retaining a no-network drain seam. */
	private static class DurableTrackingPusher extends OfferPusher
	{
		int drainCount;
		int flushCount;

		DurableTrackingPusher()
		{
			super(null);
		}

		@Override
		void drainPending(Executor callbackExecutor)
		{
			drainCount++;
		}

		@Override
		void flushAndAwait(Executor executor, long timeout, java.util.concurrent.TimeUnit unit)
		{
			flushCount++;
		}
	}

	private static class FailingPusher extends StubPusher
	{
		boolean failEnqueue;
		Runnable onEnqueue = () -> { };

		@Override
		void enqueue(OfferObservationOutbox.PendingEvent entry) throws IOException
		{
			if (failEnqueue)
			{
				throw new IOException("simulated outbox append failure");
			}
			super.enqueue(entry);
			onEnqueue.run();
		}
	}

	private static class CountingSequences extends OfferObservationSequences
	{
		int writes;
		Runnable onWrite = () -> { };

		@Override
		public void write(Path path, java.util.Map<String, Long> sequences) throws IOException
		{
			writes++;
			super.write(path, sequences);
			onWrite.run();
		}
	}

	private static class FailOnceSequences extends OfferObservationSequences
	{
		boolean fail = true;

		@Override
		public void write(Path path, java.util.Map<String, Long> sequences) throws IOException
		{
			if (fail)
			{
				fail = false;
				throw new IOException("simulated sequence write failure");
			}
			super.write(path, sequences);
		}
	}

	private static class FailingLoadSequences extends OfferObservationSequences
	{
		@Override
		public java.util.Map<String, Long> load(Path path) throws IOException
		{
			throw new IOException("simulated unreadable sequence file");
		}
	}

	private static class RecoveryPusher extends StubPusher
	{
		private final String uuid;
		private final long sequence;

		RecoveryPusher(String uuid, long sequence)
		{
			this.uuid = uuid;
			this.sequence = sequence;
		}

		@Override
		java.util.Map<String, Long> pendingMaxSequences()
		{
			return java.util.Map.of(uuid, sequence);
		}
	}

	private static class QueuedExecutor implements Executor
	{
		private final List<Runnable> queued = new java.util.ArrayList<>();

		@Override
		public void execute(Runnable command)
		{
			queued.add(command);
		}

		void runAll()
		{
			while (!queued.isEmpty())
			{
				queued.remove(0).run();
			}
		}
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
