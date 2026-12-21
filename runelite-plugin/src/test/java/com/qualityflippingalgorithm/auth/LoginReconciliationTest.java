package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_A;
import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.PersonalRecommendations;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.PluginCredential;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.offers.EvidenceDelivery;
import com.qualityflippingalgorithm.offers.OfferObservation;
import com.qualityflippingalgorithm.offers.OfferObservationOutbox;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.offers.SessionSlotReader;
import com.qualityflippingalgorithm.offers.SlotReader;
import com.google.gson.Gson;
import com.google.gson.JsonArray;
import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import java.io.IOException;
import java.lang.reflect.Field;
import java.lang.reflect.Proxy;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.LongSupplier;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GrandExchangeOfferChanged;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Login reconciliation of the eight Grand Exchange slots, end to end: the
 * real Plugin session through {@link SessionHarness}, a real {@link
 * OfferTracker} recording into durable partition files, a real {@link
 * SessionSlotReader} reading a scripted {@code GET /api/slots} over OkHttp,
 * and the real {@link EvidenceDelivery}. The test thread plays the client
 * thread; the reader's answers queue on {@code client} until the test runs
 * them. The game {@link Client} is a stand-in that answers only the game
 * state and fails the scenario on any other call, so reconciliation provably
 * never reads or writes a Grand Exchange prompt.
 *
 * <p>Single-device scenarios answer {@code POST /api/offer-observations} with
 * 503, so every observation recorded stays in the queue for the assertions;
 * the two-installation scenarios run a small server stand-in that keeps
 * Slot occupancy from the evidence it accepts (it never pairs duplicates:
 * that is the server's merge, covered on the Go side).
 */
public class LoginReconciliationTest
{
	private static final String SLOTS = SessionHarness.portfolio("/slots");

	private static String slotsPath(DetectedCharacter character)
	{
		return "/api/characters/" + character.characterId() + "/slots";
	}
	private static final String OBSERVATIONS = SessionHarness.portfolio("/offer-observations");
	private static final String DECISIONS = SessionHarness.portfolio("/decisions");
	private static final Duration WAIT = Duration.ofSeconds(20);
	private static final long NOW = 1_700_000_000_000L;
	private static final Reply UNAVAILABLE = new Reply(503, "{\"detail\":\"later\",\"code\":\"unavailable\"}");

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private final Gson gson = new Gson();
	private final List<Installation> installations = new ArrayList<>();
	private Installation device;

	@Before
	public void setUp() throws Exception
	{
		device = install("a", new SessionHarness(temp.getRoot().toPath().resolve("a.properties")));
		device.h.server.byDefault(OBSERVATIONS, UNAVAILABLE);
		device.serverLists(Map.of());
		device.connect(DEVICE_A);
	}

	@After
	public void tearDown()
	{
		for (int i = installations.size() - 1; i >= 0; i--)
		{
			installations.get(i).close();
		}
	}

	// --- continuing ---------------------------------------------------------------

	@Test
	public void continuesAServerListedPartialOffer() throws Exception
	{
		device.serverLists(Map.of(2, List.of(listed("offer-1", "posted", 554, true, 5, 3, 10, 2, "BUYING",
			1_600_000_000_000L, null, 15L))));

		device.login(slots(Map.of(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(1, events.size());
		OfferObservationOutbox.PendingEvent snapshot = events.get(0);
		assertObservation(snapshot, "snapshot", "offer-1", 0, 4, "BUYING");
		assertEquals(20L, snapshot.observation.spent.longValue());
		assertEquals(NOW, snapshot.observation.observedAtMs);
		assertEquals("the server's origin and first-seen time are kept", "posted", snapshot.parent.origin);
		assertEquals(1_600_000_000_000L, snapshot.parent.postedAtMs.longValue());
		assertEquals(2, snapshot.parent.slot.intValue());
		assertNull(snapshot.parent.completedAtMs);

		device.clock.addAndGet(1_000);
		device.change(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10));
		events = device.recorded();
		assertEquals(2, events.size());
		assertObservation(events.get(1), "fill_change", "offer-1", 1, 6, "BUYING");

		assertEquals("one slot read, with the bearer", 1, device.h.server.requests(SLOTS).size());
		assertEquals("Bearer " + device.bearer, device.h.server.requests(SLOTS).get(0).authorization);
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void continuesATerminalButUncollectedOffer() throws Exception
	{
		device.serverLists(Map.of(0, List.of(listed("offer-2", "adopted", 555, false, 7, 20, 20, 0, "SOLD",
			null, 1_650_000_000_000L, 140L))));

		device.login(slots(Map.of(0, offer(GrandExchangeOfferState.SOLD, 555, 7, 20, 20))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals("an uncollected Offer is an occupant, not a departure", 1, events.size());
		assertObservation(events.get(0), "snapshot", "offer-2", 0, 20, "SOLD");
		assertEquals("adopted", events.get(0).parent.origin);
		assertEquals(1_650_000_000_000L, events.get(0).parent.completedAtMs.longValue());

		device.change(0, empty());
		events = device.recorded();
		assertEquals(2, events.size());
		assertObservation(events.get(1), "departed", "offer-2", 1, 20, "SOLD");
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void aContinuedOffersCumulativeAdvanceKeepsTheRawRegressingDeviceClock() throws Exception
	{
		device.clock.set(2_000_000_000_000L);
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		String uuid = device.recorded().get(0).parent.uuid;
		device.logout();

		device.clock.set(1_900_000_000_000L);
		device.serverLists(Map.of(0, List.of(listed(uuid, "posted", 554, true, 5, 2, 10, 0, "BUYING",
			2_000_000_000_000L, null, 10L))));
		device.login(slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(3, events.size());
		assertObservation(events.get(0), "posted", uuid, 0, 0, "BUYING");
		assertObservation(events.get(1), "fill_change", uuid, 1, 2, "BUYING");
		assertObservation(events.get(2), "snapshot", uuid, 2, 6, "BUYING");
		assertEquals("the device clock is never corrected", 1_900_000_000_000L,
			events.get(2).observation.observedAtMs);
		assertTrue(events.get(2).observation.observedAtMs < events.get(1).observation.observedAtMs);
		assertEquals(2_000_000_000_000L, events.get(2).parent.postedAtMs.longValue());

		device.clock.addAndGet(1);
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 7, 10));
		assertObservation(device.recorded().get(3), "fill_change", uuid, 3, 7, "BUYING");
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void aReturningDeviceContinuesItsOwnLocalUuid() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		String uuid = device.recorded().get(0).parent.uuid;
		Long postedAt = device.recorded().get(0).parent.postedAtMs;
		device.restart();

		device.serverLists(Map.of());
		device.login(slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 5, 10))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals("no adoption, no departure", 3, events.size());
		assertObservation(events.get(2), "snapshot", uuid, 2, 5, "BUYING");
		assertEquals("posted", events.get(2).parent.origin);
		assertEquals(postedAt, events.get(2).parent.postedAtMs);
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void returningAfterThePluginWasAbsentRecordsOnlyWhatTheGameStillShows() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		OfferObservationOutbox.PendingEvent before = device.recorded().get(0);
		device.restart();
		device.clock.addAndGet(60_000);
		device.serverLists(Map.of(0, List.of(listed(before.parent.uuid, "posted", 554, true, 5, 2, 10,
			0, "BUYING", before.parent.postedAtMs, null, 10L))));
		device.login(slots(Map.of(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(2, events.size());
		assertObservation(events.get(1), "snapshot", before.parent.uuid, 1, 10, "BOUGHT");
		assertEquals(NOW + 60_000, events.get(1).observation.observedAtMs);
		assertNull("the Plugin did not see when the offer filled", events.get(1).parent.completedAtMs);
		assertEquals(before.parent.postedAtMs, events.get(1).parent.postedAtMs);
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void returningToACharacterAfterAnotherWasPlayedHereReconcilesOnlyItsOwnEvidence() throws Exception
	{
		DetectedCharacter other = new DetectedCharacter("character-b", "account:2002");
		device.h.server.byDefault(slotsPath(other), new Reply(200, slotsBody(Map.of())));
		device.h.server.byDefault("/api/characters/character-b/offer-observations", UNAVAILABLE);
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		String uuid = device.recorded(SessionHarness.CHARACTER).get(0).parent.uuid;
		device.logout();

		// Another Character uses slot 0 on this device; then the first plays on mobile.
		device.login(other, slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.SELLING, 995, 9, 0, 50));
		List<OfferObservationOutbox.PendingEvent> otherBefore = device.recorded(other);
		device.logout();
		device.clock.addAndGet(3_600_000);
		device.serverLists(Map.of(0, List.of(listed(uuid, "posted", 554, true, 5, 2, 10, 0, "BUYING",
			NOW, null, 10L))));
		device.login(SessionHarness.CHARACTER, slots(Map.of(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded(SessionHarness.CHARACTER);
		assertEquals("the other Character's Offer is neither continued nor departed here", 2, events.size());
		assertObservation(events.get(1), "snapshot", uuid, 1, 10, "BOUGHT");
		assertEquals(NOW + 3_600_000, events.get(1).observation.observedAtMs);
		assertNull("the Plugin did not see when the offer filled", events.get(1).parent.completedAtMs);
		assertEquals(otherBefore.size(), device.recorded(other).size());
		for (OfferObservationOutbox.PendingEvent event : device.recorded(other))
		{
			assertFalse(OfferObservation.KIND_DEPARTED.equals(event.observation.kind));
		}
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void twoCompatibleCandidatesResolveToTheFurthestProgress() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(4, offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10));
		String local = device.recorded().get(0).parent.uuid;
		device.logout();

		device.serverLists(Map.of(4, List.of(
			listed("offer-p", "posted", 554, true, 5, 2, 10, 4, "BUYING", 1_600_000_000_000L, null, 10L),
			listed("offer-q", "adopted", 554, true, 5, 5, 10, 4, "BUYING", null, null, 25L))));
		device.login(slots(Map.of(4, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(4, events.size());
		assertObservation(events.get(1), "departed", "offer-p", 0, null, "BUYING");
		assertObservation(events.get(2), "departed", local, 1, null, "BUYING");
		assertObservation(events.get(3), "snapshot", "offer-q", 0, 6, "BUYING");
		assertEquals("a listed Offer outranks this device's own", "adopted", events.get(3).parent.origin);
		device.assertNoGrandExchangeInteraction();
	}

	// --- departing and adopting ------------------------------------------------------

	@Test
	public void anIncompatibleListedOfferDepartsAndTheGameOfferIsAdopted() throws Exception
	{
		device.serverLists(Map.of(
			1, List.of(listed("offer-x", "posted", 555, false, 7, 0, 20, 1, "SELLING", 1_600_000_000_000L, null, 0L)),
			5, List.of(listed("offer-r", "posted", 554, true, 5, 8, 10, 5, "BUYING", 1_600_000_000_000L, null, 40L))));

		device.login(slots(Map.of(
			1, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10),
			5, offer(GrandExchangeOfferState.BUYING, 554, 5, 5, 10))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(4, events.size());
		assertObservation(events.get(0), "departed", "offer-x", 0, null, "SELLING");
		assertEquals("the departure carries the listed Parent", 555, events.get(0).parent.itemId);
		assertObservation(events.get(1), "snapshot", events.get(1).parent.uuid, 0, 0, "BUYING");
		assertObservation(events.get(2), "departed", "offer-r", 0, null, "BUYING");
		assertObservation(events.get(3), "snapshot", events.get(3).parent.uuid, 0, 5, "BUYING");
		for (int i : new int[]{1, 3})
		{
			assertEquals(OfferObservation.ORIGIN_ADOPTED, events.get(i).parent.origin);
			assertNull("nobody saw it posted", events.get(i).parent.postedAtMs);
		}
		Set<String> uuids = events.stream().map(e -> e.parent.uuid).collect(Collectors.toSet());
		assertEquals("never merged: four Offers", 4, uuids.size());
		for (int i : new int[]{0, 2})
		{
			String wire = gson.toJson(events.get(i).observation);
			assertFalse("a departure from absence has no cumulative fields: " + wire,
				wire.contains("qty_filled") || wire.contains("spent"));
		}
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void anEmptySlotDepartsEveryListedAndLocalOffer() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(3, offer(GrandExchangeOfferState.BUYING, 556, 9, 0, 5));
		String local = device.recorded().get(0).parent.uuid;
		device.logout();

		device.serverLists(Map.of(3, List.of(
			listed("offer-a", "adopted", 556, true, 9, 1, 5, 3, "BUYING", null, null, 9L),
			listed("offer-b", "posted", 557, false, 4, 0, 3, 3, "SELLING", 1_600_000_000_000L, null, 0L))));
		device.login(slots(Map.of()));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(4, events.size());
		assertObservation(events.get(1), "departed", "offer-a", 0, null, "BUYING");
		assertObservation(events.get(2), "departed", "offer-b", 0, null, "SELLING");
		assertObservation(events.get(3), "departed", local, 1, null, "BUYING");

		device.change(3, offer(GrandExchangeOfferState.BUYING, 558, 2, 0, 1));
		OfferObservationOutbox.PendingEvent placed = device.recorded().get(4);
		assertEquals("a slot found empty is watched for the next placement", "posted", placed.observation.kind);
		assertEquals(OfferObservation.ORIGIN_POSTED, placed.parent.origin);
		device.assertNoGrandExchangeInteraction();
	}

	// --- waiting for the game and for the server ---------------------------------------

	@Test
	public void loadingPlaceholdersAreNotEmptySlotsAndAllEightAreAwaited() throws Exception
	{
		device.serverLists(Map.of(2, List.of(listed("offer-1", "posted", 554, true, 5, 3, 10, 2, "BUYING",
			1_600_000_000_000L, null, 15L))));
		device.tracker.characterLogin(SessionHarness.CHARACTER);
		device.answerRead();

		device.gameState.set(GameState.LOADING);
		device.tracker.onGameStateChanged(gameState(GameState.LOADING));
		for (int slot = 0; slot < 8; slot++)
		{
			device.change(slot, empty());
		}
		device.gameState.set(GameState.LOGGED_IN);
		device.tracker.onGameStateChanged(gameState(GameState.LOGGED_IN));
		assertTrue("placeholders depart nothing", device.recorded().isEmpty());

		GrandExchangeOffer[] game = slots(Map.of(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10)));
		for (int slot = 0; slot < 7; slot++)
		{
			device.change(slot, game[slot]);
		}
		assertTrue("seven slots are not all eight", device.recorded().isEmpty());
		device.change(7, game[7]);

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(1, events.size());
		assertObservation(events.get(0), "snapshot", "offer-1", 0, 4, "BUYING");
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void aFailedReadDefersAdoptionAndDeparturesUntilTheRetriedReadSucceeds() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10));
		device.change(2, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20));
		String l = device.recorded().get(0).parent.uuid;
		String m = device.recorded().get(1).parent.uuid;
		device.logout();
		int before = device.recorded().size();

		device.h.server.script(SLOTS, UNAVAILABLE);
		device.h.server.script(SLOTS, UNAVAILABLE);
		device.serverLists(Map.of(
			1, List.of(listed("offer-y", "posted", 560, false, 3, 0, 9, 1, "SELLING", 1_600_000_000_000L, null, 0L)),
			2, List.of(listed("offer-z", "adopted", 561, true, 8, 0, 2, 2, "BUYING", null, null, 0L))));
		device.login(slots(Map.of(
			0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10),
			1, offer(GrandExchangeOfferState.BUYING, 562, 11, 1, 4))));

		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals("only the compatible local Offer is continued", before + 1, events.size());
		assertObservation(events.get(before), "snapshot", l, 1, 3, "BUYING");
		int firstRetry = device.retries.tasks.size() - 1;
		assertEquals(Duration.ofMillis(SessionSlotReader.FIRST_RETRY_MS), device.retries.delays.get(firstRetry));

		device.change(1, offer(GrandExchangeOfferState.BUYING, 562, 11, 2, 4));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10));
		events = device.recorded();
		assertEquals("a deferred slot records nothing; a continued one records live", before + 2, events.size());
		assertObservation(events.get(before + 1), "fill_change", l, 2, 4, "BUYING");

		device.retries.fireLast();
		device.answerRead();
		assertEquals("a second failure still adopts nothing", before + 2, device.recorded().size());
		assertEquals(Duration.ofMillis(2 * SessionSlotReader.FIRST_RETRY_MS),
			device.retries.delays.get(device.retries.delays.size() - 1));

		device.retries.fireLast();
		device.answerRead();
		events = device.recorded();
		assertEquals(before + 6, events.size());
		assertObservation(events.get(before + 2), "departed", "offer-y", 0, null, "SELLING");
		assertObservation(events.get(before + 3), "snapshot", events.get(before + 3).parent.uuid, 0, 2, "BUYING");
		assertEquals(OfferObservation.ORIGIN_ADOPTED, events.get(before + 3).parent.origin);
		assertObservation(events.get(before + 4), "departed", "offer-z", 0, null, "BUYING");
		assertObservation(events.get(before + 5), "departed", m, 1, null, "SELLING");
		assertEquals("one adoption", 1, events.stream()
			.filter(e -> OfferObservation.ORIGIN_ADOPTED.equals(e.parent.origin) && e.parent.slot == 1)
			.map(e -> e.parent.uuid).distinct().count());
		assertEquals("one read for the first login, three for this one", 4, device.h.server.requests(SLOTS).size());
		int scheduled = device.retries.tasks.size();

		device.change(1, offer(GrandExchangeOfferState.BUYING, 562, 11, 3, 4));
		assertObservation(device.recorded().get(before + 6), "fill_change",
			events.get(before + 3).parent.uuid, 1, 3, "BUYING");
		assertEquals("no read after success", scheduled, device.retries.tasks.size());
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void aReadStartedBeforeDetectionReadsAsSoonAsACharacterIsDetected() throws Exception
	{
		FlipApiClient undetected = new FlipApiClient(device.h.http, new Gson());
		SessionSlotReader reader = new SessionSlotReader(undetected, device.h.session, device.client,
			device.retries);
		device.tracker.setSlotReader(reader);
		device.serverLists(Map.of(2, List.of(listed("offer-1", "posted", 554, true, 5, 3, 10, 2, "BUYING",
			1_600_000_000_000L, null, 15L))));

		device.tracker.characterLogin(SessionHarness.CHARACTER);
		device.client.runAll();
		device.h.settle();
		assertEquals("nothing is sent before a Character is detected", 0, device.h.server.requests(SLOTS).size());
		assertEquals("the failure waits out the first retry", 1, device.retries.tasks.size());
		assertEquals(Duration.ofMillis(SessionSlotReader.FIRST_RETRY_MS), device.retries.delays.get(0));

		undetected.setDetectedCharacter(SessionHarness.CHARACTER);
		reader.characterDetected();
		device.answerRead();

		assertTrue("the retry was replaced, not left to fire", device.retries.cancelled.get(0));
		assertEquals(1, device.h.server.requests(SLOTS).size());
		GrandExchangeOffer[] game = slots(Map.of(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10)));
		for (int slot = 0; slot < game.length; slot++)
		{
			device.change(slot, game[slot]);
		}
		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(1, events.size());
		assertObservation(events.get(0), "snapshot", "offer-1", 0, 4, "BUYING");

		reader.characterDetected();
		device.h.settle();
		assertEquals("a finished read is not read again", 1, device.h.server.requests(SLOTS).size());
	}

	@Test
	public void detectionDuringTheGateStartsAReadAndOldRepliesCannotWin() throws Exception
	{
		SessionSlotReader[] active = new SessionSlotReader[1];
		List<FlipApiClient.SlotsCallback> fetches = new ArrayList<>();
		FlipApiClient held = new FlipApiClient(device.h.http, new Gson())
		{
			@Override
			public DetectedCharacter detectedCharacter()
			{
				if (super.detectedCharacter() == null)
				{
					setDetectedCharacter(SessionHarness.CHARACTER);
					active[0].characterDetected();
					return null;
				}
				return super.detectedCharacter();
			}

			@Override
			public void fetchSlots(PluginCredential credential, SlotsCallback callback)
			{
				fetches.add(callback);
			}
		};
		SessionSlotReader reader = new SessionSlotReader(held, device.h.session, device.client, device.retries);
		RecordingListener listener = new RecordingListener();
		SessionView view = device.h.last();
		active[0] = reader;
		reader.read(view.origin(), view.accountId(), view.deviceId(), listener);
		assertEquals("detection bypasses the wait", 1, fetches.size());
		fetches.get(0).onFailure(new IOException("retry"));
		reader.characterDetected();
		assertEquals(2, fetches.size());
		OfferObservation.SlotsResponse slots = new Gson().fromJson(slotsBody(Map.of()),
			OfferObservation.SlotsResponse.class);
		fetches.get(0).onSuccess(null);
		fetches.get(0).onFailure(new IOException("late"));
		fetches.get(1).onSuccess(slots);
		device.client.runAll();
		assertEquals(List.of(slots), listener.answers);
		assertEquals(1, device.retries.tasks.size());
	}

	@Test
	public void aRetryTimerThatFiresAsDetectionRetriesStartsNoSecondAttempt() throws Exception
	{
		List<FlipApiClient.SlotsCallback> fetches = new ArrayList<>();
		FlipApiClient held = new FlipApiClient(device.h.http, new Gson())
		{
			@Override
			public void fetchSlots(PluginCredential credential, SlotsCallback callback)
			{
				fetches.add(callback);
			}
		};
		SessionSlotReader reader = new SessionSlotReader(held, device.h.session, device.client, device.retries);
		RecordingListener listener = new RecordingListener();
		SessionView view = device.h.last();
		reader.read(view.origin(), view.accountId(), view.deviceId(), listener);
		device.client.runAll();
		assertEquals("the undetected attempt fails and waits", 1, listener.failures);
		assertEquals(1, device.retries.tasks.size());

		held.setDetectedCharacter(SessionHarness.CHARACTER);
		reader.characterDetected();
		// The timer had already dispatched when detection cancelled it.
		device.retries.forceFire(0);
		OfferObservation.SlotsResponse slots = new Gson().fromJson(slotsBody(Map.of()),
			OfferObservation.SlotsResponse.class);
		fetches.get(0).onSuccess(slots);
		for (FlipApiClient.SlotsCallback late : fetches.subList(1, fetches.size()))
		{
			late.onFailure(new IOException("late"));
		}
		fetches.get(0).onFailure(new IOException("late"));
		device.client.runAll();

		assertEquals("one attempt for the detected Character", 1, fetches.size());
		assertEquals(List.of(slots), listener.answers);
		assertEquals("no failure after the answer", 1, listener.failures);
		assertEquals("no retry after the answer", 1, device.retries.tasks.size());
	}

	private static final class RecordingListener implements SlotReader.Listener
	{
		final List<OfferObservation.SlotsResponse> answers = new ArrayList<>();
		int failures;

		@Override
		public void onSlots(OfferObservation.SlotsResponse slots)
		{
			answers.add(slots);
		}

		@Override
		public void onFailure()
		{
			failures++;
		}
	}

	@Test
	public void aRetriedReadDepartsOtherListedOccupantsOfALocallyContinuedSlot() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10));
		String local = device.recorded().get(0).parent.uuid;
		device.logout();
		int before = device.recorded().size();

		device.h.server.script(SLOTS, UNAVAILABLE);
		device.serverLists(Map.of(0, List.of(listed("other-device", "posted", 555, true, 7, 0, 10,
			0, "BUYING", 1_600_000_000_000L, null, 0L))));
		device.login(slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10))));
		assertEquals(before + 1, device.recorded().size());
		assertObservation(device.recorded().get(before), "snapshot", local, 1, 2, "BUYING");

		device.retries.fireLast();
		device.answerRead();
		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(before + 2, events.size());
		assertObservation(events.get(before + 1), "departed", "other-device", 0, null, "BUYING");
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10));
		assertObservation(device.recorded().get(before + 2), "fill_change", local, 2, 3, "BUYING");
	}

	@Test
	public void aLocalContinuationStillFeedsFreshCallbacksToThePendingPassAfterAHop() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10));
		String local = device.recorded().get(0).parent.uuid;
		device.logout();
		int before = device.recorded().size();

		device.h.server.script(SLOTS, UNAVAILABLE);
		device.serverLists(Map.of(
			0, List.of(listed("other-device", "posted", 555, true, 7, 0, 10,
				0, "BUYING", 1_600_000_000_000L, null, 0L)),
			1, List.of(listed("departed-after-hop", "posted", 560, false, 3, 0, 9,
				1, "SELLING", 1_600_000_000_000L, null, 0L))));
		device.login(slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 2, 10))));
		assertObservation(device.recorded().get(before), "snapshot", local, 1, 2, "BUYING");

		device.gameState.set(GameState.HOPPING);
		device.tracker.onGameStateChanged(gameState(GameState.HOPPING));
		device.gameState.set(GameState.LOADING);
		device.tracker.onGameStateChanged(gameState(GameState.LOADING));
		device.retries.fireLast();
		device.answerRead();
		assertEquals(before + 1, device.recorded().size());

		device.gameState.set(GameState.LOGGED_IN);
		device.tracker.onGameStateChanged(gameState(GameState.LOGGED_IN));
		GrandExchangeOffer[] afterHop = slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10)));
		for (int slot = 0; slot < 7; slot++)
		{
			device.change(slot, afterHop[slot]);
		}
		assertEquals("the pass still awaits the eighth fresh callback", before + 2, device.recorded().size());
		assertObservation(device.recorded().get(before + 1), "fill_change", local, 2, 3, "BUYING");
		device.change(7, afterHop[7]);
		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals(before + 4, events.size());
		assertObservation(events.get(before + 2), "departed", "other-device", 0, null, "BUYING");
		assertObservation(events.get(before + 3), "departed", "departed-after-hop", 0, null, "SELLING");
	}

	@Test
	public void aDelayedReadWaitsForFreshSlotsAfterAWorldHop() throws Exception
	{
		device.serverLists(Map.of(0, List.of(listed("server-offer", "posted", 554, true, 5, 4, 10,
			0, "BUYING", 1_600_000_000_000L, null, 20L))));
		device.tracker.characterLogin(SessionHarness.CHARACTER);
		GrandExchangeOffer[] beforeHop = slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10)));
		for (int slot = 0; slot < 8; slot++)
		{
			device.change(slot, beforeHop[slot]);
		}
		assertTrue(device.recorded().isEmpty());

		device.gameState.set(GameState.HOPPING);
		device.tracker.onGameStateChanged(gameState(GameState.HOPPING));
		device.gameState.set(GameState.LOADING);
		device.tracker.onGameStateChanged(gameState(GameState.LOADING));
		device.answerRead();
		assertTrue("the delayed read cannot use pre-hop snapshots", device.recorded().isEmpty());
		device.gameState.set(GameState.LOGGED_IN);
		device.tracker.onGameStateChanged(gameState(GameState.LOGGED_IN));
		GrandExchangeOffer[] afterHop = slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10)));
		for (int slot = 0; slot < 7; slot++)
		{
			device.change(slot, afterHop[slot]);
		}
		assertTrue("all eight fresh callbacks are required", device.recorded().isEmpty());
		device.change(7, afterHop[7]);
		assertEquals(1, device.recorded().size());
		assertObservation(device.recorded().get(0), "snapshot", "server-offer", 0, 6, "BUYING");
		assertEquals("a hop does not start a second read", 1, device.h.server.requests(SLOTS).size());
	}

	@Test
	public void aMalformedSlotsResponseDefersDeparturesAndAdoptionUntilRetry() throws Exception
	{
		String valid = listed("server-offer", "posted", 554, true, 5, 2, 10,
			0, "BUYING", 1_600_000_000_000L, null, 10L);
		JsonObject malformed = gson.fromJson(valid, JsonObject.class);
		malformed.remove("price");
		device.h.server.script(SLOTS, new Reply(200, slotsBody(Map.of(0, List.of(gson.toJson(malformed))))));
		device.serverLists(Map.of(0, List.of(valid)));
		device.login(slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10))));
		assertTrue("a malformed 200 is not an occupancy answer", device.recorded().isEmpty());

		device.retries.fireLast();
		device.answerRead();
		assertEquals(1, device.recorded().size());
		assertObservation(device.recorded().get(0), "snapshot", "server-offer", 0, 3, "BUYING");
	}

	@Test
	public void outOfBoundsParentsInSuccessfulSlotReadsWaitForAValidRetry() throws Exception
	{
		String valid = listed("server-offer", "posted", 554, true, 5, 2, 10,
			0, "BUYING", 1_600_000_000_000L, null, 10L);
		String[][] invalidFields = {
			{"item_name", ""},
			{"item_name", "é".repeat(129)},
			{"uuid", "u".repeat(129)},
			{"price", "9007199254740992"},
			{"spent", "9007199254740992"},
			{"posted_at_ms", "9007199254740992"},
			{"completed_at_ms", "9007199254740992"}
		};
		for (String[] invalid : invalidFields)
		{
			JsonObject parent = gson.fromJson(valid, JsonObject.class);
			if ("item_name".equals(invalid[0]) || "uuid".equals(invalid[0]))
			{
				parent.addProperty(invalid[0], invalid[1]);
			}
			else
			{
				parent.addProperty(invalid[0], Long.parseLong(invalid[1]));
			}
			device.h.server.script(SLOTS, new Reply(200, slotsBody(Map.of(0, List.of(gson.toJson(parent))))));
		}
		device.serverLists(Map.of(0, List.of(valid)));
		device.tracker.characterLogin(SessionHarness.CHARACTER);
		for (String[] invalid : invalidFields)
		{
			device.answerRead();
			for (int slot = 0; slot < 8; slot++)
			{
				device.change(slot, slot == 0 ? offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10) : empty());
			}
			assertTrue(invalid[0] + " must wait for retry", device.recorded().isEmpty());
			device.retries.fireLast();
		}
		device.answerRead();
		assertEquals(1, device.recorded().size());
		assertObservation(device.recorded().get(0), "snapshot", "server-offer", 0, 3, "BUYING");
	}

	@Test
	public void deliveryStartsForThisPartitionAndTheReadDoesNotWaitForIt() throws Exception
	{
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		device.logout();
		device.h.untilRequested(OBSERVATIONS, 1);
		int posts = 1;

		CountDownLatch hold = new CountDownLatch(1);
		Reply held = new Reply(503, "{\"detail\":\"later\",\"code\":\"unavailable\"}");
		held.hold = hold;
		device.h.server.script(OBSERVATIONS, held);
		device.serverLists(Map.of());
		device.tracker.characterLogin(SessionHarness.CHARACTER);
		device.h.untilRequested(OBSERVATIONS, posts + 1);
		device.answerRead();
		for (int slot = 0; slot < 8; slot++)
		{
			device.change(slot, slot == 0 ? offer(GrandExchangeOfferState.BUYING, 554, 5, 1, 10) : empty());
		}

		assertEquals("the delivery reply is still held", posts + 1, device.h.server.requests(OBSERVATIONS).size());
		Seen post = device.h.server.requests(OBSERVATIONS).get(posts);
		assertEquals("Bearer " + device.bearer, post.authorization);
		assertTrue(post.body.contains(device.recorded().get(0).observation.eventId));
		assertObservation(device.recorded().get(1), "snapshot", device.recorded().get(0).parent.uuid, 1, 1, "BUYING");
		hold.countDown();
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void onlyAGenuineLoginReconciles() throws Exception
	{
		device.login(slots(Map.of()));
		assertEquals(1, device.h.server.requests(SLOTS).size());

		for (GameState state : new GameState[]{GameState.HOPPING, GameState.LOADING})
		{
			device.gameState.set(state);
			device.tracker.onGameStateChanged(gameState(state));
			for (int slot = 0; slot < 8; slot++)
			{
				device.change(slot, empty());
			}
		}
		device.gameState.set(GameState.LOGGED_IN);
		device.tracker.onGameStateChanged(gameState(GameState.LOGGED_IN));
		for (int slot = 0; slot < 8; slot++)
		{
			device.change(slot, empty());
		}
		SessionView view = device.h.last();
		device.tracker.connected(view.origin(), view.accountId(), view.deviceId());
		device.tracker.disconnected();
		device.tracker.connected(view.origin(), view.accountId(), view.deviceId());
		device.delivery.deliver();
		device.h.settle();
		device.client.runAll();
		assertEquals("a world hop, an identity result and a delivery read nothing",
			1, device.h.server.requests(SLOTS).size());
		assertTrue(device.recorded().isEmpty());

		device.logout();
		device.login(slots(Map.of()));
		assertEquals(2, device.h.server.requests(SLOTS).size());
		device.assertNoGrandExchangeInteraction();
	}

	// --- an in-place renewal while in the game ---------------------------------------------

	@Test
	public void anInGameRenewalThroughAnOutageKeepsRecordingReadsNoSlotsAgainAndSendsTheHeldDecision()
		throws Exception
	{
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		assertEquals(1, device.recorded().size());
		assertTrue(device.tracker.isRecording());

		// The plugin's EDT side: every snapshot goes to the Offer Tracker, and a connected
		// one lets held Decisions go out (QfaPlugin.onSessionView).
		PersonalRecommendations feed = new PersonalRecommendations(device.h.detectedApi(), device.h.session, device.h.ui, new AuthorizationHarness.ManualScheduler(),
			new PersonalRecommendations.Context()
			{
				@Override
				public long generation()
				{
					return 1;
				}

				@Override
				public long liveRevision()
				{
					return 0;
				}

				@Override
				public int horizonMinutes()
				{
					return 240;
				}
			}, new PersonalRecommendations.Listener()
			{
				@Override
				public void onRecommendations(RecommendationSet set)
				{
				}

				@Override
				public void onUnavailable()
				{
				}

				@Override
				public void onDecisionRefused(DecisionSubmission decision, TransportException why)
				{
					throw new AssertionError("the Decision was refused: " + why);
				}
			});
		int[] routed = {device.h.views.size()};
		Runnable route = () -> {
			for (; routed[0] < device.h.views.size(); routed[0]++)
			{
				SessionView view = device.h.views.get(routed[0]);
				assertFalse("the renewal is not a new identity", device.tracker.sessionChanged(view));
				if (view.phase() == Phase.CONNECTED)
				{
					feed.resumePending();
				}
			}
		};

		device.h.server.script(DECISIONS, new Reply(401, "{\"detail\":\"expired\",\"code\":\"invalid_token\"}"));
		device.h.server.byDefault(DECISIONS, new Reply(200, "{\"recorded\":true}"));
		device.h.server.script(OkHttpTokenExchange.TOKEN_PATH, UNAVAILABLE);
		DecisionSubmission decision = new DecisionSubmission("0d4c3b2a-1f0e-4d9c-8b7a-6f5e4d3c2b1a", 42, 554,
			DecisionSubmission.ACCEPT, 5, 7, 10, 1.5);
		feed.decide(decision);
		device.h.untilRequested(DECISIONS, 1);
		SessionView waiting = device.h.until(Phase.UNREACHABLE);
		route.run();
		assertTrue(waiting.renewing());
		assertNull(device.h.session.authorization());

		assertTrue("recording goes on during the outage", device.tracker.isRecording());
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10));
		assertEquals(2, device.recorded().size());
		assertObservation(device.recorded().get(1), "fill_change", device.recorded().get(0).parent.uuid, 1, 3,
			"BUYING");

		device.h.scheduler.fireLast();
		device.h.until(Phase.CONNECTED);
		route.run();
		device.h.untilRequested(DECISIONS, 2);
		device.h.settle();
		device.client.runAll();

		List<Seen> sent = device.h.server.requests(DECISIONS);
		assertEquals("the original decision_id, once more", sent.get(0).body, sent.get(1).body);
		assertTrue(sent.get(1).body.contains(decision.decisionId()));
		assertNotEquals(sent.get(0).authorization, sent.get(1).authorization);
		assertEquals("no second slot read", 1, device.h.server.requests(SLOTS).size());
		assertTrue(device.tracker.isRecording());
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10));
		assertEquals("the same recording continues", 3, device.recorded().size());
		device.assertNoGrandExchangeInteraction();
	}

	// --- a Connect made while already in the game (OfferTracker.connectedInGame) ----------
	// The tracker is connected from setUp and has seen no login transition, as after
	// RuneLite's Sidebar Connect completes mid-game. OfferTrackerTest holds the
	// fixture-light cases of the same contract.

	@Test
	public void aMidGameConnectInitializesEachSlotFromItsLatestLiveCallbackAndIsNotRepeated() throws Exception
	{
		device.serverLists(Map.of(2, List.of(listed("offer-1", "posted", 554, true, 5, 3, 10, 2, "BUYING",
			1_600_000_000_000L, null, 15L))));
		// Slot 2 changed twice since the login: only the latest counts. The stand-in client
		// throws on getGrandExchangeOffers, so the stale array cannot be the source.
		for (int slot = 0; slot < 8; slot++)
		{
			device.change(slot, slot == 2 ? offer(GrandExchangeOfferState.BUYING, 554, 5, 3, 10) : empty());
		}
		device.change(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10));
		assertTrue("nothing records before the Connect", device.recorded().isEmpty());

		device.tracker.connectedInGame(SessionHarness.CHARACTER);
		device.answerRead();

		assertTrue(device.tracker.isRecording());
		assertEquals(1, device.recorded().size());
		assertObservation(device.recorded().get(0), "snapshot", "offer-1", 0, 6, "BUYING");

		SessionView view = device.h.last();
		assertFalse("a repeated authentication result is not a new identity",
			device.tracker.connected(view.origin(), view.accountId(), view.deviceId()));
		device.tracker.connectedInGame(SessionHarness.CHARACTER);
		device.change(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 7, 10));
		device.h.settle();
		device.client.runAll();

		assertEquals("a repeated Connect does not read the slots again", 1, device.h.server.requests(SLOTS).size());
		assertTrue(device.tracker.isRecording());
		List<OfferObservationOutbox.PendingEvent> events = device.recorded();
		assertEquals("the recording kept going; it did not restart", 2, events.size());
		assertObservation(events.get(1), "fill_change", "offer-1", 1, 7, "BUYING");
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void aMidGameConnectNeverInitializesFromLoadingPlaceholders() throws Exception
	{
		device.serverLists(Map.of(2, List.of(listed("offer-1", "posted", 554, true, 5, 3, 10, 2, "BUYING",
			1_600_000_000_000L, null, 15L))));
		// The game is still loading: its EMPTY callbacks are placeholders, not empty slots.
		device.gameState.set(GameState.LOADING);
		device.tracker.onGameStateChanged(gameState(GameState.LOADING));
		for (int slot = 0; slot < 8; slot++)
		{
			device.change(slot, empty());
		}
		device.gameState.set(GameState.LOGGED_IN);
		device.tracker.onGameStateChanged(gameState(GameState.LOGGED_IN));

		device.tracker.connectedInGame(SessionHarness.CHARACTER);
		device.answerRead();

		assertTrue("the Connect recording started", device.tracker.isRecording());
		assertTrue("placeholders depart nothing", device.recorded().isEmpty());
		GrandExchangeOffer[] game = slots(Map.of(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10)));
		for (int slot = 0; slot < 8; slot++)
		{
			assertTrue("slot " + slot + " is still uninitialized", device.recorded().isEmpty());
			device.change(slot, game[slot]);
		}
		assertEquals(1, device.recorded().size());
		assertObservation(device.recorded().get(0), "snapshot", "offer-1", 0, 4, "BUYING");
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void aMidGameConnectAfterAWorldHopOnlyUsesTheHopsLiveCallbacks() throws Exception
	{
		device.serverLists(Map.of(2, List.of(listed("offer-1", "posted", 554, true, 5, 3, 10, 2, "BUYING",
			1_600_000_000_000L, null, 15L))));
		for (int slot = 0; slot < 8; slot++)
		{
			device.change(slot, slot == 2 ? offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10) : empty());
		}
		for (GameState state : new GameState[]{GameState.HOPPING, GameState.LOADING, GameState.LOGGED_IN})
		{
			device.gameState.set(state);
			device.tracker.onGameStateChanged(gameState(state));
		}
		// Only slots 0 to 2 have reported again since the hop, slot 2 further along.
		device.change(0, empty());
		device.change(1, empty());
		device.change(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10));

		device.tracker.connectedInGame(SessionHarness.CHARACTER);
		device.answerRead();

		assertTrue(device.tracker.isRecording());
		assertTrue("five slots have no callback since the hop", device.recorded().isEmpty());
		for (int slot = 3; slot < 7; slot++)
		{
			device.change(slot, empty());
			assertTrue("slot 7 has still not reported", device.recorded().isEmpty());
		}
		device.change(7, empty());
		assertEquals(1, device.recorded().size());
		assertObservation(device.recorded().get(0), "snapshot", "offer-1", 0, 6, "BUYING");
		device.assertNoGrandExchangeInteraction();
	}

	@Test
	public void aPluginEnabledMidSessionHasNoCallbackHistoryToReplay() throws Exception
	{
		device.serverLists(Map.of(2, List.of(listed("offer-1", "posted", 554, true, 5, 3, 10, 2, "BUYING",
			1_600_000_000_000L, null, 15L))));
		// A fresh tracker: the game logged in before it existed, so it saw no callback.
		device.restart();

		device.tracker.connectedInGame(SessionHarness.CHARACTER);
		device.answerRead();

		assertTrue(device.tracker.isRecording());
		assertTrue("no slot is initialized by the Connect itself", device.recorded().isEmpty());
		device.change(2, offer(GrandExchangeOfferState.BUYING, 554, 5, 5, 10));
		for (int slot = 0; slot < 7; slot++)
		{
			if (slot != 2)
			{
				device.change(slot, empty());
			}
		}
		assertTrue("seven live callbacks are not all eight", device.recorded().isEmpty());
		device.change(7, empty());
		assertEquals(1, device.recorded().size());
		assertObservation(device.recorded().get(0), "snapshot", "offer-1", 0, 5, "BUYING");
		device.assertNoGrandExchangeInteraction();
	}

	// --- two installations: #7's flows from the Plugin side ---------------------------

	@Test
	public void crashAndReturnBothQueuesDrainWithWhatEachDeviceSaw() throws Exception
	{
		Portfolio server = serve(device);
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		String offer = device.recorded().get(0).parent.uuid;
		device.deliverAndWait();
		assertTrue("A uploaded the posted Offer open", device.recorded().isEmpty());
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 6, 10));
		device.change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10));
		device.change(0, empty());
		assertEquals("A saw it fill, end and leave, and crashed before uploading", 3, device.recorded().size());
		device.crash();

		Installation b = install("b", new SessionHarness(temp.getRoot().toPath().resolve("b.properties"),
			device.h.server));
		b.connect(DEVICE_B);
		b.login(slots(Map.of()));
		assertEquals(1, b.recorded().size());
		assertObservation(b.recorded().get(0), "departed", offer, 0, null, "BUYING");
		b.change(1, offer(GrandExchangeOfferState.SELLING, 555, 7, 0, 20));
		String bOffer = b.recorded().get(1).parent.uuid;
		b.logout();
		b.awaitDelivered();
		assertTrue(b.recorded().isEmpty());

		Installation returned = install("a", new SessionHarness(temp.getRoot().toPath().resolve("a.properties"),
			device.h.server));
		returned.connect(DEVICE_A);
		returned.awaitDelivered();
		assertTrue(returned.recorded().isEmpty());

		assertEquals(List.of("posted " + offer + " 0 0", "fill_change " + offer + " 1 6",
			"terminal " + offer + " 2 10", "departed " + offer + " 3 10"),
			server.seenBy(device.bearer, returned.bearer));
		assertEquals(List.of("departed " + offer + " 0 -", "posted " + bOffer + " 0 0"), server.seenBy(b.bearer));
		assertTrue(server.departed.contains(offer));
		assertEquals("BOUGHT", server.parents.get(offer).get("state").getAsString());
		assertEquals(10, server.parents.get(offer).get("qty_filled").getAsInt());
	}

	@Test
	public void adoptionBothQueuesDrainUnderTheirOwnUuids() throws Exception
	{
		Portfolio server = serve(device);
		device.login(slots(Map.of()));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 10));
		device.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10));
		String posted = device.recorded().get(0).parent.uuid;
		assertTrue("A uploaded nothing", server.parents.isEmpty());
		device.crash();

		Installation b = install("b", new SessionHarness(temp.getRoot().toPath().resolve("b.properties"),
			device.h.server));
		b.connect(DEVICE_B);
		b.login(slots(Map.of(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 4, 10))));
		String adopted = b.recorded().get(0).parent.uuid;
		assertNotEquals("never merged with an Offer B did not see", posted, adopted);
		assertEquals(OfferObservation.ORIGIN_ADOPTED, b.recorded().get(0).parent.origin);
		b.change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 7, 10));
		b.change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 10, 10));
		b.logout();
		b.awaitDelivered();
		assertTrue(b.recorded().isEmpty());

		Installation returned = install("a", new SessionHarness(temp.getRoot().toPath().resolve("a.properties"),
			device.h.server));
		returned.connect(DEVICE_A);
		returned.awaitDelivered();
		assertTrue(returned.recorded().isEmpty());

		assertEquals(List.of("snapshot " + adopted + " 0 4", "fill_change " + adopted + " 1 7",
			"terminal " + adopted + " 2 10"), server.seenBy(b.bearer));
		assertEquals(List.of("posted " + posted + " 0 0", "fill_change " + posted + " 1 4"),
			server.seenBy(returned.bearer));
		assertEquals("adopted", server.parents.get(adopted).get("origin").getAsString());
		assertEquals("posted", server.parents.get(posted).get("origin").getAsString());
	}

	// --- helpers ------------------------------------------------------------------------

	private Installation install(String name, SessionHarness h) throws Exception
	{
		Installation installed = new Installation(h, temp.getRoot().toPath().resolve("authenticated-" + name));
		installations.add(installed);
		return installed;
	}

	private Portfolio serve(Installation installation) throws Exception
	{
		Portfolio portfolio = new Portfolio();
		installation.h.server.respond(OBSERVATIONS, portfolio::observations);
		installation.h.server.respond(SLOTS, portfolio::slots);
		return portfolio;
	}

	private static void assertObservation(OfferObservationOutbox.PendingEvent event, String kind, String uuid,
		long seq, Integer filled, String state)
	{
		assertEquals(kind, event.observation.kind);
		assertEquals(uuid, event.observation.offerUuid);
		assertEquals(uuid, event.parent.uuid);
		assertEquals(seq, event.observation.offerSeq);
		assertEquals(filled, event.observation.qtyFilled);
		assertEquals(state, event.observation.state);
		if (filled == null)
		{
			assertNull(event.observation.spent);
		}
	}

	private static GameStateChanged gameState(GameState state)
	{
		GameStateChanged event = new GameStateChanged();
		event.setGameState(state);
		return event;
	}

	private static String listed(String uuid, String origin, int itemId, boolean buy, long price, int filled,
		int total, int slot, String state, Long postedAt, Long completedAt, Long spent)
	{
		JsonObject parent = new JsonObject();
		parent.addProperty("uuid", uuid);
		parent.addProperty("origin", origin);
		parent.addProperty("item_id", itemId);
		parent.addProperty("item_name", "Item " + itemId);
		parent.addProperty("is_buy", buy);
		parent.addProperty("price", price);
		parent.addProperty("qty_filled", filled);
		parent.addProperty("qty_total", total);
		parent.addProperty("slot", slot);
		parent.addProperty("state", state);
		parent.add("completed_at_ms", completedAt == null ? com.google.gson.JsonNull.INSTANCE
			: new com.google.gson.JsonPrimitive(completedAt));
		parent.add("posted_at_ms", postedAt == null ? com.google.gson.JsonNull.INSTANCE
			: new com.google.gson.JsonPrimitive(postedAt));
		if (spent != null)
		{
			parent.addProperty("spent", spent);
		}
		return new Gson().newBuilder().serializeNulls().create().toJson(parent);
	}

	private static String slotsBody(Map<Integer, List<String>> listed)
	{
		StringBuilder body = new StringBuilder("{\"slots\":[");
		for (int slot = 0; slot < 8; slot++)
		{
			body.append(slot == 0 ? "" : ",").append("{\"slot\":").append(slot).append(",\"offers\":[")
				.append(String.join(",", listed.getOrDefault(slot, List.of()))).append("]}");
		}
		return body.append("]}").toString();
	}

	private static GrandExchangeOffer[] slots(Map<Integer, GrandExchangeOffer> occupied)
	{
		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		for (int slot = 0; slot < offers.length; slot++)
		{
			offers[slot] = occupied.getOrDefault(slot, empty());
		}
		return offers;
	}

	private static GrandExchangeOffer empty()
	{
		return offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0);
	}

	private static GrandExchangeOffer offer(GrandExchangeOfferState state, int itemId, long price, int sold, int total)
	{
		return new GrandExchangeOffer()
		{
			@Override
			public int getQuantitySold()
			{
				return sold;
			}

			@Override
			public int getItemId()
			{
				return itemId;
			}

			@Override
			public int getTotalQuantity()
			{
				return total;
			}

			@Override
			public long getPrice()
			{
				return price;
			}

			@Override
			public long getSpent()
			{
				return price * sold;
			}

			@Override
			public GrandExchangeOfferState getState()
			{
				return state;
			}
		};
	}

	/**
	 * One RuneLite installation: its own session, evidence root, Offer
	 * Tracker, deliverer and slot reader, and a game client stand-in.
	 */
	private final class Installation
	{
		final SessionHarness h;
		final Path root;
		final SessionHarness.QueueExecutor client = new SessionHarness.QueueExecutor();
		final AuthorizationHarness.ManualScheduler scheduler = new AuthorizationHarness.ManualScheduler();
		/** The slot reader's retries, apart from the deliverer's timeouts. */
		final AuthorizationHarness.ManualScheduler retries = new AuthorizationHarness.ManualScheduler();
		final List<EvidenceDelivery.Status> statuses = new CopyOnWriteArrayList<>();
		final AtomicLong clock = new AtomicLong(NOW);
		final AtomicReference<GameState> gameState = new AtomicReference<>(GameState.LOGGED_IN);
		final List<String> clientCalls = new CopyOnWriteArrayList<>();
		final Client game;
		OfferTracker tracker;
		EvidenceDelivery delivery;
		/** This installation's transport; detection names {@link SessionHarness#CHARACTER} until a test says otherwise. */
		FlipApiClient api;
		String bearer;
		private final Map<String, Integer> reads = new HashMap<>();
		private int consumed;

		Installation(SessionHarness h, Path root) throws Exception
		{
			this.h = h;
			this.root = root;
			game = (Client) Proxy.newProxyInstance(Client.class.getClassLoader(), new Class<?>[]{Client.class},
				(proxy, method, args) -> {
					switch (method.getName())
					{
						case "getGameState":
							return gameState.get();
						case "hashCode":
							return System.identityHashCode(proxy);
						case "equals":
							return proxy == args[0];
						case "toString":
							return "game client stand-in";
						default:
							clientCalls.add(method.getName());
							throw new AssertionError("touched the game client: " + method.getName());
					}
				});
			h.start();
			api = h.detectedApi();
			delivery = new EvidenceDelivery(api, GSON, h.session, SessionHarness.pluginPath(root), h.work,
				scheduler, h.ui, h.clock, EvidenceDelivery.Limits.SERVER, statuses::add);
			tracker = newTracker();
		}

		private OfferTracker newTracker() throws Exception
		{
			OfferTracker built = new OfferTracker(game, null, GSON);
			Field field = OfferTracker.class.getDeclaredField("clock");
			field.setAccessible(true);
			field.set(built, (LongSupplier) clock::get);
			built.configureAuthenticated(SessionHarness.pluginPath(root));
			built.setEvidenceDelivery(delivery);
			built.setSlotReader(new SessionSlotReader(api, h.session, client, retries));
			return built;
		}

		void serverLists(Map<Integer, List<String>> listed)
		{
			h.server.byDefault(SLOTS, new Reply(200, slotsBody(listed)));
		}

		void connect(String deviceId) throws Exception
		{
			h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active",
				deviceId)));
			h.connectAndApprove(Phase.CONNECTED);
			bearer = "bearer-" + h.server.tokens.get();
			SessionView view = h.last();
			tracker.connected(view.origin(), view.accountId(), view.deviceId());
			h.settle();
		}

		/** A genuine game login whose eight slots then arrive live, and the slot read lands. */
		void login(GrandExchangeOffer[] game) throws Exception
		{
			login(SessionHarness.CHARACTER, game);
		}

		/** A login that detection resolves to {@code character}, which reads that Character's Slots. */
		void login(DetectedCharacter character, GrandExchangeOffer[] game) throws Exception
		{
			api.setDetectedCharacter(character);
			tracker.characterLogin(character);
			answerRead(slotsPath(character));
			for (int slot = 0; slot < game.length; slot++)
			{
				change(slot, game[slot]);
			}
		}

		/** Waits for the next slot read to be answered and runs its hop onto the client thread. */
		void answerRead() throws Exception
		{
			answerRead(SLOTS);
		}

		void answerRead(String path) throws Exception
		{
			h.untilRequested(path, reads.merge(path, 1, Integer::sum));
			long giveUp = System.nanoTime() + WAIT.toNanos();
			while (!client.runNext(Duration.ofMillis(50)))
			{
				h.settle();
				if (System.nanoTime() > giveUp)
				{
					throw new AssertionError("the slot read never answered");
				}
			}
			client.runAll();
			h.settle();
		}

		void change(int slot, GrandExchangeOffer offer)
		{
			GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
			event.setSlot(slot);
			event.setOffer(offer);
			tracker.onGrandExchangeOfferChanged(event);
		}

		void logout() throws Exception
		{
			gameState.set(GameState.LOGIN_SCREEN);
			tracker.onGameStateChanged(gameState(GameState.LOGIN_SCREEN));
			gameState.set(GameState.LOGGED_IN);
			h.settle();
		}

		/** The plugin and its session restart; the evidence files stay. */
		void restart() throws Exception
		{
			tracker.characterLogout();
			h.settle();
			tracker = newTracker();
			SessionView view = h.last();
			tracker.connected(view.origin(), view.accountId(), view.deviceId());
			h.settle();
		}

		/** The client dies: nothing more is delivered or recorded. */
		void crash()
		{
			delivery.shutdown();
			h.session.shutdown();
			h.settle();
		}

		void deliverAndWait() throws Exception
		{
			delivery.deliver();
			awaitDelivered();
		}

		/** Runs passes until one ends with the partition's queue empty. */
		void awaitDelivered() throws Exception
		{
			long giveUp = System.nanoTime() + WAIT.toNanos();
			for (;;)
			{
				h.settle();
				while (statuses.size() > consumed)
				{
					EvidenceDelivery.Status status = statuses.get(consumed++);
					if (status.outcome() == EvidenceDelivery.Outcome.DELIVERED)
					{
						return;
					}
				}
				if (System.nanoTime() > giveUp)
				{
					throw new AssertionError("nothing was delivered; statuses " + statuses);
				}
				h.work.runNext(Duration.ofMillis(50));
			}
		}

		/** The observations queued for {@code character}, in recorded order. */
		List<OfferObservationOutbox.PendingEvent> recorded(DetectedCharacter character) throws Exception
		{
			return recorded().stream().filter(event -> character.characterId().equals(event.characterId))
				.collect(Collectors.toList());
		}

		/** Every observation queued in this installation's partitions, in recorded order. */
		List<OfferObservationOutbox.PendingEvent> recorded() throws Exception
		{
			if (!Files.exists(root))
			{
				return List.of();
			}
			List<OfferObservationOutbox.PendingEvent> events = new ArrayList<>();
			try (Stream<Path> files = Files.walk(root))
			{
				for (Path outbox : files.filter(p -> p.getFileName().toString()
					.equals("offer-observations.outbox.jsonl")).collect(Collectors.toList()))
				{
					events.addAll(new OfferObservationOutbox(GSON).readAll(SessionHarness.pluginPath(outbox)));
				}
			}
			return events;
		}

		void assertNoGrandExchangeInteraction()
		{
			assertEquals("reconciliation only reads the game state", List.of(), clientCalls);
		}

		void close()
		{
			delivery.shutdown();
			h.close();
		}
	}

	/**
	 * A server stand-in for the two-installation scenarios: it acknowledges
	 * every event, keeps each Offer's furthest Parent and its departure, lists
	 * the Offers with no departure as Slot occupancy, and remembers which
	 * bearer sent each observation.
	 */
	private final class Portfolio
	{
		final Map<String, JsonObject> parents = new LinkedHashMap<>();
		final Set<String> departed = new HashSet<>();
		final Map<String, List<String>> observationsByBearer = new HashMap<>();

		synchronized Reply observations(Seen seen)
		{
			JsonObject body = gson.fromJson(seen.body, JsonObject.class);
			for (JsonElement element : body.getAsJsonArray("offers"))
			{
				JsonObject parent = element.getAsJsonObject();
				String uuid = parent.get("uuid").getAsString();
				JsonObject known = parents.get(uuid);
				if (known == null || parent.get("qty_filled").getAsInt() >= known.get("qty_filled").getAsInt())
				{
					if (known != null)
					{
						parent.add("origin", known.get("origin"));
					}
					parents.put(uuid, parent);
				}
			}
			JsonArray ids = new JsonArray();
			for (JsonElement element : body.getAsJsonArray("observations"))
			{
				JsonObject observation = element.getAsJsonObject();
				String uuid = observation.get("offer_uuid").getAsString();
				if ("departed".equals(observation.get("kind").getAsString()))
				{
					departed.add(uuid);
				}
				observationsByBearer.computeIfAbsent(seen.authorization, k -> new ArrayList<>())
					.add(observation.get("kind").getAsString() + " " + uuid + " "
						+ observation.get("offer_seq").getAsLong() + " "
						+ (observation.has("qty_filled") ? observation.get("qty_filled").getAsString() : "-"));
				ids.add(observation.get("event_id"));
			}
			JsonObject answer = new JsonObject();
			answer.add("batch_id", body.get("batch_id"));
			answer.add("acknowledged_event_ids", ids);
			answer.add("unresolved_events", new JsonArray());
			answer.add("rejected_events", new JsonArray());
			return new Reply(200, gson.toJson(answer));
		}

		synchronized Reply slots(Seen seen)
		{
			Map<Integer, List<String>> listed = new HashMap<>();
			parents.forEach((uuid, parent) -> {
				if (!departed.contains(uuid) && !parent.get("slot").isJsonNull())
				{
					// This harness has no RuneLite ItemManager. Serve a valid
					// normalized Parent so slot reads exercise occupancy.
					JsonObject listedParent = parent.deepCopy();
					if (listedParent.get("item_name").getAsString().isEmpty())
					{
						listedParent.addProperty("item_name", "Item " + parent.get("item_id").getAsInt());
					}
					listed.computeIfAbsent(parent.get("slot").getAsInt(), k -> new ArrayList<>())
						.add(new Gson().newBuilder().serializeNulls().create().toJson(listedParent));
				}
			});
			return new Reply(200, slotsBody(listed));
		}

		synchronized List<String> seenBy(String... bearers)
		{
			List<String> seen = new ArrayList<>();
			for (String bearer : bearers)
			{
				seen.addAll(observationsByBearer.getOrDefault("Bearer " + bearer, List.of()));
			}
			return seen;
		}
	}
}
