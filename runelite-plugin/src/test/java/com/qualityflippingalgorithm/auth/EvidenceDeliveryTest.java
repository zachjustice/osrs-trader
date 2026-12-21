package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.TradingLog;
import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.offers.EvidenceDelivery;
import com.qualityflippingalgorithm.offers.EvidenceDelivery.Outcome;
import com.qualityflippingalgorithm.offers.OfferObservation;
import com.qualityflippingalgorithm.offers.OfferObservationOutbox;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.offers.SlotReader;
import com.google.gson.Gson;
import com.google.gson.JsonArray;
import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.time.Duration;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Random;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.Function;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.util.Filepath;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Delivery of each partition's Offer evidence, end to end: the real Plugin
 * session through {@link SessionHarness}, a real {@link OfferTracker}
 * recording into durable partition files, real JSON and OkHttp calls to a
 * scripted {@code POST /api/offer-observations}, and the clock, executors and
 * timeouts under the test's hand. The test thread plays the client thread.
 * Small batch limits (3 Parents, 5 Observations) make bounded batches cheap
 * to reach; {@code EvidenceBatchTest} holds the server's real limits.
 */
public class EvidenceDeliveryTest
{
	private static final String PATH = SessionHarness.portfolio("/offer-observations");
	/** Other Characters of the same Account, sorted after {@link SessionHarness#CHARACTER} by ID. */
	private static final DetectedCharacter CHARACTER_B = new DetectedCharacter("character-b", "Character B");
	private static final DetectedCharacter CHARACTER_C = new DetectedCharacter("character-c", "Character C");
	private static final String PATH_B = "/api/characters/" + CHARACTER_B.characterId() + "/offer-observations";
	private static final String PATH_C = "/api/characters/" + CHARACTER_C.characterId() + "/offer-observations";
	private static final EvidenceDelivery.Limits LIMITS = new EvidenceDelivery.Limits(1 << 20, 3, 5);
	private static final Duration WAIT = Duration.ofSeconds(20);

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private final Gson gson = new Gson();
	private final AuthorizationHarness.ManualScheduler scheduler = new AuthorizationHarness.ManualScheduler();
	private final List<EvidenceDelivery.Status> statuses = new CopyOnWriteArrayList<>();
	private final ArrayDeque<Integer> jitters = new ArrayDeque<>();
	private final List<Integer> jitterBounds = new ArrayList<>();
	private int consumed;
	private boolean immediateDelivery;
	/** No pass starts at all, not even at a login or logout. */
	private boolean quiet;
	private SessionHarness h;
	private Path root;
	private FlipApiClient api;
	private OfferTracker tracker;
	private java.util.concurrent.Executor recordingWork = Runnable::run;
	private EvidenceDelivery delivery;

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		h.server.respond(PATH_B, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		h.server.respond(PATH_C, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		root = temp.getRoot().toPath().resolve("flip-copilot/offers");
		api = new FlipApiClient(h.http, GSON);
		api.setDetectedCharacter(SessionHarness.CHARACTER);
		delivery = delivery(LIMITS);
		openTracker();
		tracker.setEvidenceDelivery(delivery);
		bindTracker();
		assertEquals("a new identity delivers at once; nothing is recorded yet", Outcome.IDLE, nextStatus().outcome());
		login(SessionHarness.CHARACTER);
	}

	private Filepath evidenceRoot()
	{
		return SessionHarness.pluginPath(root);
	}

	private void openTracker() throws Exception
	{
		tracker = new OfferTracker(null, null, GSON, task -> recordingWork.execute(task), Runnable::run);
		tracker.configureAuthenticated(evidenceRoot());
		Field clock = OfferTracker.class.getDeclaredField("clock");
		clock.setAccessible(true);
		clock.set(tracker, (java.util.function.LongSupplier) h.clock::millis);
		tracker.setSlotReader(EvidenceDeliveryTest::serverListsNothing);
	}

	@After
	public void tearDown()
	{
		delivery.shutdown();
		h.close();
	}

	@Test
	public void terminalUploadWaitsForTheRecorderAndIncludesItsDurableEvents() throws Exception
	{
		immediateDelivery = true;
		ArrayDeque<Runnable> writes = new ArrayDeque<>();
		recordingWork = writes::add;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 10, 10));
		writes.remove().run();
		assertNoDelivery();
		assertEquals(1, queued().size());
		writes.remove().run();
		List<String> durable = new ArrayList<>(orderedIds());
		assertEquals(2, durable.size());
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(durable, eventIds(h.server.requests(PATH).get(0)));
	}

	@Test
	public void failedAppendStopsPendingCompletionEvenWhenStorageRecovers() throws Exception
	{
		immediateDelivery = true;
		ArrayDeque<Runnable> writes = new ArrayDeque<>();
		recordingWork = writes::add;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 10, 10));
		Path path = Files.createDirectory(outbox());
		writes.remove().run();
		Files.delete(path);
		writes.remove().run();
		assertFalse(tracker.characterVerified());
		assertTrue(queued().isEmpty());
		assertNoDelivery();
	}

	@Test
	public void postingAndPartialFillsWaitForTheNextOrdinaryCheckWithEveryObservationIntact() throws Exception
	{
		immediateDelivery = true;
		delivery.start();
		h.settle();
		int cadence = scheduler.tasks.size() - 1;
		long wait = scheduler.delays.get(cadence).toMillis();
		assertTrue("the batching wait is five minutes plus 0–30 seconds", wait >= 300_000 && wait <= 330_000);
		assertEquals("startup checks the connected Account immediately", Outcome.IDLE, nextStatus().outcome());
		long due = h.clock.now + wait;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		h.clock.now += 10_000;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 1, 10));
		h.clock.now += 10_000;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		h.clock.now += 10_000;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 7, 10));
		assertNoDelivery();
		assertEquals("partial fills schedule no timers", cadence + 1, scheduler.tasks.size());
		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		assertEquals(4, recorded.size());
		int[] quantities = {0, 1, 3, 7};
		for (int i = 0; i < recorded.size(); i++)
		{
			OfferObservation.Event event = recorded.get(i).observation;
			assertEquals(i == 0 ? "posted" : "fill_change", event.kind);
			assertEquals(i, event.offerSeq);
			assertEquals(Integer.valueOf(quantities[i]), event.qtyFilled);
			assertEquals(Long.valueOf(5L * quantities[i]), event.spent);
			assertEquals(h.clock.now - (3 - i) * 10_000, event.observedAtMs);
		}
		assertEquals("every callback has a distinct durable ID", 4, queuedIds().size());
		JsonArray expected = new JsonArray();
		recorded.forEach(event -> expected.add(gson.toJsonTree(event.observation)));
		h.clock.now = due;
		scheduler.forceFire(cadence);
		EvidenceDelivery.Status status = nextStatus();
		assertEquals(Outcome.DELIVERED, status.outcome());
		assertTrue(status.acceptedChanges());
		assertTrue(queuedIds().isEmpty());
		assertEquals(1, h.server.requests(PATH).size());
		assertEquals(expected, gson.fromJson(h.server.requests(PATH).get(0).body, JsonObject.class)
			.getAsJsonArray("observations"));
		long nextWait = scheduler.delays.get(scheduler.delays.size() - 1).toMillis();
		assertTrue(nextWait >= 300_000 && nextWait <= 330_000);
	}

	@Test
	public void completionsAndCancellationsDeliverImmediatelyButUnchangedCallbacksDoNot() throws Exception
	{
		immediateDelivery = true;
		GrandExchangeOfferState[] states = {GrandExchangeOfferState.BOUGHT, GrandExchangeOfferState.SOLD,
			GrandExchangeOfferState.CANCELLED_BUY, GrandExchangeOfferState.CANCELLED_SELL,
			GrandExchangeOfferState.CANCELLED_BUY, GrandExchangeOfferState.CANCELLED_SELL};
		for (int slot = 0; slot < states.length; slot++)
		{
			boolean buy = slot % 2 == 0;
			GrandExchangeOfferState open = buy ? GrandExchangeOfferState.BUYING : GrandExchangeOfferState.SELLING;
			int filled = slot < 2 ? 10 : slot < 4 ? 0 : 3;
			change(slot, offer(open, 554 + slot, 0, 10));
			if (filled > 0) change(slot, offer(open, 554 + slot, 3, 10));
			assertNoDelivery();
			List<String> ids = new ArrayList<>(orderedIds());
			GrandExchangeOffer terminal = offer(states[slot], 554 + slot, filled, 10);
			change(slot, terminal);
			ids.add(queued().get(queued().size() - 1).observation.eventId);
			EvidenceDelivery.Status status = nextStatus();
			assertEquals(states[slot].name(), Outcome.DELIVERED, status.outcome());
			assertTrue(status.acceptedChanges());
			assertEquals(ids, eventIds(h.server.requests(PATH).get(slot)));
			assertTrue(queued().isEmpty());
			change(slot, terminal);
			change(slot, terminal);
			assertNoDelivery();
		}
	}

	@Test
	public void collectionDeliversQueuedPartialFillsImmediately() throws Exception
	{
		immediateDelivery = true;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		assertNoDelivery();
		change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		assertEquals("departed", queued().get(2).observation.kind);
		List<String> ids = new ArrayList<>(orderedIds());
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(ids, eventIds(h.server.requests(PATH).get(0)));
		change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		assertNoDelivery();
	}

	@Test
	public void replacementDeliversTheNormalQueueIncludingTheNewOffer() throws Exception
	{
		immediateDelivery = true;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		assertNoDelivery();
		change(0, offer(GrandExchangeOfferState.SELLING, 555, 0, 10));
		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		assertEquals(4, recorded.size());
		assertEquals("departed", recorded.get(2).observation.kind);
		assertEquals("snapshot", recorded.get(3).observation.kind);
		assertFalse(recorded.get(2).parent.uuid.equals(recorded.get(3).parent.uuid));
		List<String> ids = new ArrayList<>(orderedIds());
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(ids, eventIds(h.server.requests(PATH).get(0)));
		change(0, offer(GrandExchangeOfferState.SELLING, 555, 0, 10));
		assertNoDelivery();
	}

	@Test
	public void aTerminalEventAlsoDeliversAnotherOffersQueuedPartialFills() throws Exception
	{
		immediateDelivery = true;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		change(1, offer(GrandExchangeOfferState.SELLING, 555, 0, 10));
		assertNoDelivery();
		change(1, offer(GrandExchangeOfferState.SOLD, 555, 10, 10));
		List<String> ids = new ArrayList<>(orderedIds());
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(ids, eventIds(h.server.requests(PATH).get(0)));
		assertTrue(queued().isEmpty());
	}

	@Test
	public void partialFillsMayJoinARunningPassWithoutRequestingAnotherPass() throws Exception
	{
		immediateDelivery = true;
		CountDownLatch hold = holdNext();
		change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 10, 10));
		h.untilRequested(PATH, 1);
		change(1, offer(GrandExchangeOfferState.BUYING, 555, 0, 10));
		change(1, offer(GrandExchangeOfferState.BUYING, 555, 3, 10));
		List<String> ids = new ArrayList<>(orderedIds());
		hold.countDown();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		List<String> sent = new ArrayList<>();
		h.server.requests(PATH).forEach(request -> sent.addAll(eventIds(request)));
		assertEquals(ids, sent);
		assertTrue(queued().isEmpty());
		assertNoDelivery();
	}

	@Test
	public void partialFillsDoNotResetFailedTerminalDeliverysRetryBudget() throws Exception
	{
		immediateDelivery = true;
		h.server.respond(PATH, seen -> new Reply(503, "{}"));
		change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 10, 10));
		List<String> original = new ArrayList<>(orderedIds());
		EvidenceDelivery.Status failed = nextStatus();
		assertEquals(Outcome.RETRY, failed.outcome());
		assertFalse(failed.acceptedChanges());
		assertEquals(original, new ArrayList<>(orderedIds()));
		long[] backoffs = {2, 5, 15};
		for (int attempt = 0; attempt < 3; attempt++)
		{
			int timers = scheduler.tasks.size();
			assertEquals(Duration.ofSeconds(backoffs[attempt]), scheduler.delays.get(timers - 1));
			change(1, offer(GrandExchangeOfferState.BUYING, 555, attempt + 1, 10));
			assertNoDelivery();
			assertEquals("a partial fill leaves the retry timer alone", timers, scheduler.tasks.size());
			assertFalse(scheduler.cancelled.get(timers - 1));
			scheduler.fireLast();
			failed = nextStatus();
			assertEquals(Outcome.RETRY, failed.outcome());
			assertFalse(failed.acceptedChanges());
		}
		int timers = scheduler.tasks.size();
		change(1, offer(GrandExchangeOfferState.BUYING, 555, 4, 10));
		assertNoDelivery();
		assertEquals("initial delivery plus three retries", 4, h.server.requests(PATH).size());
		assertEquals("a partial fill cannot restart exhausted retries", timers, scheduler.tasks.size());
		assertEquals(6, queued().size());
		assertEquals(original, new ArrayList<>(orderedIds()).subList(0, 2));
	}

	@Test
	public void loginReconciliationDeliversNewlyDiscoveredFillsPromptly() throws Exception
	{
		immediateDelivery = true;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 2, 10));
		String uuid = queued().get(0).parent.uuid;
		assertNoDelivery();
		tracker.characterLogout();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		tracker.characterLogin(SessionHarness.CHARACTER);
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 10));
		for (int slot = 1; slot < 8; slot++)
		{
			change(slot, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		}
		OfferObservation.Event discovered = queued().get(0).observation;
		assertEquals(uuid, discovered.offerUuid);
		assertEquals("snapshot", discovered.kind);
		assertEquals(Integer.valueOf(5), discovered.qtyFilled);
		EvidenceDelivery.Status status = nextStatus();
		assertEquals(Outcome.DELIVERED, status.outcome());
		assertTrue(status.acceptedChanges());
		assertEquals(List.of(discovered.eventId), eventIds(h.server.requests(PATH).get(1)));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 10));
		assertNoDelivery();
	}

	@Test
	public void failedDeliveryRetriesPromptlyWithTheSameDurableEvidence() throws Exception
	{
		recordOffers(1);
		Set<String> original = queuedIds();
		h.server.script(PATH, new Reply(503, "{}"));
		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(original, queuedIds());
		assertEquals(Duration.ofSeconds(2), scheduler.delays.get(scheduler.delays.size() - 1));
		scheduler.fireLast();
		EvidenceDelivery.Status retried = nextStatus();
		assertEquals(Outcome.DELIVERED, retried.outcome());
		assertTrue(retried.acceptedChanges());
		assertTrue(queuedIds().isEmpty());
		assertEquals(observationsText(h.server.requests(PATH).get(0)), observationsText(h.server.requests(PATH).get(1)));
	}

	@Test
	public void aPlacementCheckWaitsForBatchingAndRetriesInOrderWithItsOffer() throws Exception
	{
		immediateDelivery = true;
		GrandExchangeOffer resting = offer(GrandExchangeOfferState.SELLING, 554, 0, 10);
		change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		change(0, resting);
		long postedAt = h.clock.now;
		h.clock.now += 3_000;
		change(0, resting);
		change(0, resting);
		assertNoDelivery();

		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		assertEquals(List.of("posted", "snapshot"), recorded.stream().map(e -> e.observation.kind)
			.collect(Collectors.toList()));
		assertEquals(recorded.get(0).observation.offerUuid, recorded.get(1).observation.offerUuid);
		assertEquals(postedAt + 3_000, recorded.get(1).observation.observedAtMs);
		assertEquals(Integer.valueOf(0), recorded.get(1).observation.qtyFilled);

		h.server.script(PATH, new Reply(503, "{}"));
		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(ids(recorded), queuedIds());
		scheduler.fireLast();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertTrue(queuedIds().isEmpty());
		List<Seen> sent = h.server.requests(PATH);
		assertEquals(recorded.stream().map(e -> e.observation.eventId).collect(Collectors.toList()),
			eventIds(sent.get(sent.size() - 1)));
		assertEquals(observationsText(sent.get(0)), observationsText(sent.get(sent.size() - 1)));
	}

	@Test
	public void boundarySnapshotsWaitForBatchingAndRetryInOrderWithTheirOffer() throws Exception
	{
		immediateDelivery = true;
		GrandExchangeOffer partial = offer(GrandExchangeOfferState.BUYING, 554, 3, 10);
		change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		change(0, partial);
		long boundary = h.clock.now - h.clock.now % 300_000 + 300_000;
		for (long at : new long[]{boundary + 600, boundary + 1_200, boundary + 300_000, boundary + 300_600})
		{
			h.clock.now = at;
			change(0, partial);
		}
		assertNoDelivery();

		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		assertEquals(List.of("posted", "snapshot", "snapshot"), recorded.stream().map(e -> e.observation.kind)
			.collect(Collectors.toList()));
		assertEquals(List.of(boundary + 600, boundary + 300_000), recorded.subList(1, 3).stream()
			.map(e -> e.observation.observedAtMs).collect(Collectors.toList()));
		assertEquals(1, recorded.stream().map(e -> e.observation.offerUuid).distinct().count());
		assertEquals(Integer.valueOf(3), recorded.get(2).observation.qtyFilled);

		h.server.script(PATH, new Reply(503, "{}"));
		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(ids(recorded), queuedIds());
		scheduler.fireLast();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertTrue(queuedIds().isEmpty());
		List<Seen> sent = h.server.requests(PATH);
		assertEquals(recorded.stream().map(e -> e.observation.eventId).collect(Collectors.toList()),
			eventIds(sent.get(sent.size() - 1)));
		assertEquals(observationsText(sent.get(0)), observationsText(sent.get(sent.size() - 1)));
	}

	@Test
	public void promptRetriesAreBoundedAndLeaveEvidenceDurable() throws Exception
	{
		recordOffers(1);
		Set<String> original = queuedIds();
		h.server.respond(PATH, seen -> new Reply(503, "{}"));
		assertEquals(Outcome.RETRY, pass().outcome());
		for (int attempt = 0; attempt < 3; attempt++)
		{
			scheduler.fireLast();
			assertEquals(Outcome.RETRY, nextStatus().outcome());
		}
		int timers = scheduler.tasks.size();
		h.settle();
		assertEquals("initial attempt plus three prompt retries", 4, h.server.requests(PATH).size());
		assertEquals("no further retry was scheduled", timers, scheduler.tasks.size());
		assertEquals(original, queuedIds());
	}

	// --- bounded batches, game logout, logged out of the game -------------

	@Test
	public void gameLogoutDrainsSeveralBoundedBatchesAsynchronouslyWhileLoggedOut() throws Exception
	{
		recordOffers(4);
		Set<String> recorded = queuedIds();
		assertEquals(8, recorded.size());

		tracker.characterLogout();
		assertTrue("the client thread only starts the pass", h.server.requests(PATH).isEmpty());

		EvidenceDelivery.Status status = nextStatus();
		assertEquals(Outcome.DELIVERED, status.outcome());
		assertEquals(0, status.pending());
		List<Seen> sent = h.server.requests(PATH);
		assertEquals("8 events at 5 Observations and 3 Parents a batch", 2, sent.size());
		List<String> delivered = new ArrayList<>();
		for (Seen request : sent)
		{
			assertEquals("Bearer bearer-1", request.authorization);
			JsonObject body = gson.fromJson(request.body, JsonObject.class);
			assertTrue(body.getAsJsonArray("offers").size() <= 3);
			assertTrue(body.getAsJsonArray("observations").size() <= 5);
			Set<String> parents = new HashSet<>();
			body.getAsJsonArray("offers").forEach(p -> parents.add(p.getAsJsonObject().get("uuid").getAsString()));
			for (JsonElement observation : body.getAsJsonArray("observations"))
			{
				assertTrue("every observation's Parent is in its batch",
					parents.contains(observation.getAsJsonObject().get("offer_uuid").getAsString()));
			}
			assertFalse("no owner or device travels in the body", request.body.contains("user_id")
				|| request.body.contains("device_id") || request.body.contains("character_binding"));
			delivered.addAll(eventIds(request));
		}
		assertEquals("nothing sent twice", delivered.size(), new HashSet<>(delivered).size());
		assertEquals(recorded, new HashSet<>(delivered));
		assertTrue(queued().isEmpty());
	}

	@Test
	public void aPassStopsAtItsBatchAndTimeBudgetsAndKeepsTheRest() throws Exception
	{
		recordOffers(12);

		EvidenceDelivery.Status first = pass();

		assertEquals(Outcome.MORE_PENDING, first.outcome());
		assertEquals(EvidenceDelivery.MAX_BATCHES_PER_PASS, h.server.requests(PATH).size());
		assertEquals(24 - 4 * 5, queued().size());
		assertEquals(4, first.pending());

		recordOffers(3);
		CountDownLatch hold = holdNext();
		delivery.deliver();
		h.untilRequested(PATH, 5);
		h.clock.now += EvidenceDelivery.PASS_BUDGET_MS;
		hold.countDown();
		assertEquals("no batch starts after the budget", Outcome.MORE_PENDING, nextStatus().outcome());
		assertEquals(5, h.server.requests(PATH).size());
		assertEquals(10 - 5, queued().size());

		assertEquals(Outcome.DELIVERED, pass().outcome());
		assertTrue(queued().isEmpty());
	}

	@Test
	public void eventsAppendedWhileABatchIsInFlightAreNeitherLostNorDuplicated() throws Exception
	{
		recordOffers(2);
		CountDownLatch hold = holdNext();
		delivery.deliver();
		h.untilRequested(PATH, 1);

		recordOffers(2);
		Set<String> all = queuedIds();
		assertEquals(8, all.size());
		hold.countDown();

		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		List<String> delivered = new ArrayList<>();
		h.server.requests(PATH).forEach(request -> delivered.addAll(eventIds(request)));
		assertEquals(4, eventIds(h.server.requests(PATH).get(0)).size());
		assertEquals(delivered.size(), new HashSet<>(delivered).size());
		assertEquals(all, new HashSet<>(delivered));
		assertTrue(queued().isEmpty());
	}

	// --- idempotent, at least once ----------------------------------------

	@Test
	public void restartedTrackerDeliversEachRecordedParentAndRetriesTheSameObservation() throws Exception
	{
		long posted = h.clock.now;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		h.clock.now += 1_000;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		h.clock.now += 1_000;
		change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 10, 10));
		List<String> recorded = new ArrayList<>(orderedIds());
		assertEquals(3, recorded.size());
		String uuid = queued().get(0).parent.uuid;

		delivery.shutdown();
		openTracker();
		bindTracker();
		tracker.characterLogin(SessionHarness.CHARACTER);
		// Send each Parent separately so later progress cannot mask its earlier values.
		delivery = delivery(new EvidenceDelivery.Limits(1 << 20, 1, 1));
		// An empty slot after restart infers departure without a new fill count.
		liveSlots();
		h.server.script(PATH, new Reply(503, "{}"));
		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(recorded, new ArrayList<>(orderedIds()).subList(0, 3));
		assertEquals(Outcome.DELIVERED, pass().outcome());
		assertTrue(queued().isEmpty());

		List<Seen> sent = h.server.requests(PATH);
		assertEquals(5, sent.size());
		assertEquals(observationsText(sent.get(0)), observationsText(sent.get(1)));
		String[] kinds = {"posted", "fill_change", "terminal", "departed"};
		int[] fills = {0, 3, 10};
		for (int i = 0; i < kinds.length; i++)
		{
			JsonObject body = gson.fromJson(sent.get(i + 1).body, JsonObject.class);
			JsonObject parent = body.getAsJsonArray("offers").get(0).getAsJsonObject();
			JsonObject event = body.getAsJsonArray("observations").get(0).getAsJsonObject();
			assertEquals(uuid, parent.get("uuid").getAsString());
			assertEquals(uuid, event.get("offer_uuid").getAsString());
			assertEquals(0, parent.get("slot").getAsInt());
			assertEquals(posted, parent.get("posted_at_ms").getAsLong());
			if (i < 2) assertTrue(parent.get("completed_at_ms").isJsonNull());
			else assertEquals(posted + 2_000, parent.get("completed_at_ms").getAsLong());
			assertEquals(kinds[i], event.get("kind").getAsString());
			assertEquals(i, event.get("offer_seq").getAsInt());
			if (i < fills.length)
			{
				assertEquals(recorded.get(i), event.get("event_id").getAsString());
				assertEquals(fills[i], parent.get("qty_filled").getAsInt());
				assertEquals(fills[i], event.get("qty_filled").getAsInt());
				assertEquals(5L * fills[i], event.get("spent").getAsLong());
			}
			else
			{
				assertFalse(event.has("qty_filled"));
				assertFalse(event.has("spent"));
			}
		}
	}

	@Test
	public void idsParentsSequencesAndTimestampsAreByteForByteAcrossRetriesAndRebatching() throws Exception
	{
		recordOffers(3);
		List<String> lines = Files.readAllLines(outbox(), StandardCharsets.UTF_8);
		Map<String, String> observations = new HashMap<>();
		Set<String> parents = new HashSet<>();
		for (OfferObservationOutbox.PendingEvent event : queued())
		{
			observations.put(event.observation.eventId, gson.toJson(event.observation));
			parents.add(gson.toJson(event.parent));
		}

		h.server.script(PATH, new Reply(500, "{\"detail\":\"no\",\"code\":\"internal\"}"));
		assertEquals(Outcome.RETRY, pass().outcome());
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen).subList(0, 2), Map.of(), Map.of()));
		assertEquals(Outcome.PARTIAL, pass().outcome());
		List<String> remaining = Files.readAllLines(outbox(), StandardCharsets.UTF_8);
		assertEquals("the queue is filtered, never edited", lines.subList(2, lines.size()), remaining);
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		assertEquals(Outcome.DELIVERED, pass().outcome());

		List<Seen> sent = h.server.requests(PATH);
		assertEquals(3, sent.size());
		assertEquals("a retry sends the same observations", observationsText(sent.get(0)),
			observationsText(sent.get(1)));
		for (Seen request : sent)
		{
			for (String eventId : eventIds(request))
			{
				assertTrue(request.body.contains(observations.get(eventId)));
			}
			for (JsonElement parent : gson.fromJson(request.body, JsonObject.class).getAsJsonArray("offers"))
			{
				String exact = gson.toJson(gson.fromJson(parent, OfferObservation.ParentOffer.class));
				assertTrue("a Parent goes out as recorded", parents.contains(exact));
				assertTrue(request.body.contains(exact));
			}
		}
		assertFalse("each attempt is its own batch",
			batchId(sent.get(0)).equals(batchId(sent.get(1))));
	}

	@Test
	public void onlyNamedEventsLeaveAndADuplicateAcknowledgementIsRefusedWhole() throws Exception
	{
		recordOffers(2);
		List<String> ids = new ArrayList<>(orderedIds());
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen).subList(0, 2), Map.of(), Map.of()));

		assertEquals(Outcome.PARTIAL, pass().outcome());
		assertEquals(ids.subList(2, 4), new ArrayList<>(orderedIds()));

		h.server.respond(PATH, seen -> {
			List<String> twice = new ArrayList<>(eventIds(seen));
			twice.add(twice.get(0));
			return answer(seen, twice, Map.of(), Map.of());
		});
		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(ids.subList(2, 4), new ArrayList<>(orderedIds()));

		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		assertEquals(Outcome.DELIVERED, pass().outcome());
		assertEquals(ids.subList(2, 4), eventIds(h.server.requests(PATH).get(2)));
	}

	@Test
	public void anUnresolvedEventLeavesTheQueueAndIsKeptForDisplayButNeverDrivesLocalState() throws Exception
	{
		change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		String uuid = recorded.get(0).parent.uuid;
		String unresolvedId = recorded.get(1).observation.eventId;
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(unresolvedId, "inconsistent_progress"),
			Map.of()));

		EvidenceDelivery.Status status = pass();

		assertEquals(Outcome.DELIVERED, status.outcome());
		assertTrue(queued().isEmpty());
		assertEquals(1, status.unresolved());
		List<String> kept = Files.readAllLines(partition().resolve("offer-observations.unresolved.jsonl"));
		assertEquals(1, kept.size());
		JsonObject record = gson.fromJson(kept.get(0), JsonObject.class);
		assertEquals("retained_not_counted", record.get("status").getAsString());
		assertEquals("inconsistent_progress", record.get("reason").getAsString());
		assertEquals(gson.fromJson(gson.toJson(recorded.get(1)), JsonObject.class), record.getAsJsonObject("event"));

		tracker.characterLogout();
		nextStatus();
		login(SessionHarness.CHARACTER, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 10));
		List<OfferObservationOutbox.PendingEvent> next = queued();
		assertEquals("the recorder's own Offer continues", uuid, next.get(0).parent.uuid);
		assertEquals("snapshot", next.get(0).observation.kind);
		assertEquals(2, next.get(0).observation.offerSeq);
		assertEquals(uuid, next.get(1).parent.uuid);
		assertEquals(3, next.get(1).observation.offerSeq);
		assertEquals("fill_change", next.get(1).observation.kind);
	}

	@Test
	public void invalidAggregateResponsesKeepEveryEventQueued() throws Exception
	{
		recordOffers(1);
		List<String> ids = new ArrayList<>(orderedIds());
		List<Function<Seen, Reply>> invalid = List.of(
			seen -> new Reply(200, "not json"),
			seen -> new Reply(200, "{}"),
			seen -> new Reply(200, "{\"batch_id\":\"other\",\"acknowledged_event_ids\":[],\"unresolved_events\":[],\"rejected_events\":[]}"),
			seen -> answer(seen, List.of("never-sent"), Map.of(), Map.of()),
			seen -> answer(seen, List.of(ids.get(0)), Map.of(ids.get(1), "identity_mismatch"), Map.of()),
			seen -> answer(seen, ids, Map.of(), Map.of(ids.get(0), "sequence_reused")),
			seen -> answer(seen, List.of(), Map.of(), Map.of(ids.get(0), "")),
			seen -> new Reply(204, ""));
		for (Function<Seen, Reply> reply : invalid)
		{
			h.server.respond(PATH, reply);
			assertEquals(Outcome.RETRY, pass().outcome());
			assertEquals(ids, new ArrayList<>(orderedIds()));
		}
		assertFalse(Files.exists(partition().resolve("offer-observations.dead-letter.jsonl")));
		assertFalse(Files.exists(partition().resolve("offer-observations.unresolved.jsonl")));
	}

	@Test
	public void aSequenceOnlyTheQueueHoldsIsCheckpointedBeforeItsEventCanLeave() throws Exception
	{
		change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 2, 10));
		String uuid = queued().get(0).parent.uuid;
		h.server.respond(PATH, seen -> new Reply(503, "{\"detail\":\"no\",\"code\":\"unavailable\"}"));
		tracker.characterLogout();
		assertEquals(Outcome.RETRY, nextStatus().outcome());
		// A crash between the last append and its checkpoint: neither the
		// checkpoint nor the Offer snapshot written after it saw sequence 1.
		Path checkpoint = outbox().resolveSibling("offer-observation-sequences.json");
		JsonObject sequences = gson.fromJson(Files.readString(checkpoint), JsonObject.class);
		sequences.getAsJsonObject("sequences").addProperty(uuid, 0);
		Files.writeString(checkpoint, gson.toJson(sequences));
		Path snapshot = outbox().resolveSibling("offers.json");
		JsonObject offers = gson.fromJson(Files.readString(snapshot), JsonObject.class);
		offers.getAsJsonArray("offers").get(0).getAsJsonObject().addProperty("offer_seq", 0);
		Files.writeString(snapshot, gson.toJson(offers));

		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		assertEquals("delivered while logged out of the game", Outcome.DELIVERED, pass().outcome());
		assertTrue(queued().isEmpty());
		assertEquals(1, gson.fromJson(Files.readString(checkpoint), JsonObject.class)
			.getAsJsonObject("sequences").get(uuid).getAsLong());

		login(SessionHarness.CHARACTER, offer(GrandExchangeOfferState.BUYING, 554, 2, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		OfferObservationOutbox.PendingEvent next = queued().get(0);
		assertEquals(uuid, next.parent.uuid);
		assertEquals("the acknowledged sequence is not reused", 2, next.observation.offerSeq);

		Files.writeString(checkpoint, "{not json");
		tracker.characterLogout();
		assertEquals("an unreadable checkpoint is never replaced from the queue alone", Outcome.STORAGE_FAILED,
			nextStatus().outcome());
		assertEquals("{not json", Files.readString(checkpoint));
		assertEquals(2, queued().size());
	}

	// --- dead letter --------------------------------------------------------

	@Test
	public void aPermanentRejectionIsDeadLetteredInFullBeforeItLeaves() throws Exception
	{
		recordOffers(1);
		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		String rejected = recorded.get(1).observation.eventId;
		String reason = "slot 7: SOLD item 835219";
		h.server.respond(PATH, seen -> answer(seen, List.of(recorded.get(0).observation.eventId), Map.of(),
			Map.of(rejected, reason)));

		try (TradingLog log = new TradingLog())
		{
			assertEquals(Outcome.DELIVERED, pass().outcome());
			assertTrue(log.text().contains("permanently rejected"));
			log.assertOmits(rejected, "slot 7", "SOLD", "835219");
		}

		assertTrue(queued().isEmpty());
		List<String> letters = Files.readAllLines(partition().resolve("offer-observations.dead-letter.jsonl"));
		assertEquals(1, letters.size());
		JsonObject letter = gson.fromJson(letters.get(0), JsonObject.class);
		assertEquals(reason, letter.get("reason").getAsString());
		assertEquals(h.clock.now, letter.get("dead_lettered_at_ms").getAsLong());
		assertEquals(gson.fromJson(gson.toJson(recorded.get(1)), JsonObject.class), letter.getAsJsonObject("event"));
	}

	@Test
	public void aFailedDeadLetterWriteKeepsTheRejectedEvent() throws Exception
	{
		recordOffers(1);
		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		String acked = recorded.get(0).observation.eventId;
		String rejected = recorded.get(1).observation.eventId;
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen).contains(acked) ? List.of(acked) : List.of(),
			Map.of(), Map.of(rejected, "sequence_reused")));
		Path deadLetter = partition().resolve("offer-observations.dead-letter.jsonl");
		Files.createDirectories(deadLetter);

		assertEquals(Outcome.STORAGE_FAILED, pass().outcome());
		assertEquals(List.of(rejected), new ArrayList<>(orderedIds()));

		Files.delete(deadLetter);
		assertEquals(Outcome.DELIVERED, pass().outcome());
		assertTrue(queued().isEmpty());
		assertEquals(1, Files.readAllLines(deadLetter).size());
	}

	@Test
	public void anAppendDuringAnInFlightBatchSurvivesItsAcknowledgement() throws Exception
	{
		recordOffers(1);
		CountDownLatch release = holdNext();
		delivery.deliver();
		h.untilRequested(PATH, 1);
		change(0, offer(GrandExchangeOfferState.BUYING, 600, 0, 10));
		String appended = queued().get(2).observation.eventId;
		assertFalse(eventIds(h.server.requests(PATH).get(0)).contains(appended));
		release.countDown();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(2, h.server.requests(PATH).size());
		assertEquals(List.of(appended), eventIds(h.server.requests(PATH).get(1)));
		assertTrue(queued().isEmpty());
	}

	@Test
	public void anOversizedHeadIsDeadLetteredWithAnAuditRecordAndLaterEvidenceKeepsMoving() throws Exception
	{
		recordOffers(1);
		List<OfferObservationOutbox.PendingEvent> recorded = queued();
		OfferObservationOutbox.PendingEvent head = gson.fromJson(gson.toJson(recorded.get(0)),
			OfferObservationOutbox.PendingEvent.class);
		head.parent.uuid = UUID.randomUUID().toString();
		head.parent.itemName = "x".repeat(8_192);
		head.observation.offerUuid = head.parent.uuid;
		head.observation.eventId = UUID.randomUUID().toString();
		List<String> lines = new ArrayList<>();
		lines.add(gson.toJson(head));
		lines.addAll(Files.readAllLines(outbox(), StandardCharsets.UTF_8));
		Files.write(outbox(), lines, StandardCharsets.UTF_8);
		EvidenceDelivery small = delivery(new EvidenceDelivery.Limits(4_096, 3, 5));

		small.deliver();
		EvidenceDelivery.Status status = nextStatus();
		small.shutdown();

		assertEquals(Outcome.DELIVERED, status.outcome());
		assertTrue(queued().isEmpty());
		assertEquals(1, h.server.requests(PATH).size());
		assertFalse(eventIds(h.server.requests(PATH).get(0)).contains(head.observation.eventId));
		JsonObject letter = gson.fromJson(Files.readAllLines(partition().resolve("offer-observations.dead-letter.jsonl"))
			.get(0), JsonObject.class);
		assertTrue(letter.get("reason").getAsString(), letter.get("reason").getAsString().startsWith("oversized"));
		assertTrue(letter.get("reason").getAsString().contains("4096-byte"));
		assertEquals(h.clock.now, letter.get("dead_lettered_at_ms").getAsLong());
		assertEquals(gson.fromJson(lines.get(0), JsonObject.class), letter.getAsJsonObject("event"));
	}

	// --- retry and pause outcomes ----------------------------------------------

	@Test
	public void aNetworkFailureOrLostResponseKeepsEventsUntilARetryIsAcknowledged() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		AtomicBoolean lose = new AtomicBoolean(true);
		h.server.respond(PATH, seen -> lose.get() ? Reply.dropped() : answer(seen, eventIds(seen), Map.of(), Map.of()));

		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(ids, queuedIds());

		lose.set(false);
		assertEquals(Outcome.DELIVERED, pass().outcome());
		List<Seen> sent = h.server.requests(PATH);
		assertEquals(observationsText(sent.get(0)), observationsText(sent.get(sent.size() - 1)));
		assertTrue(queued().isEmpty());
	}

	@Test
	public void aTimedOutRequestIsAbandonedAndItsLateAcknowledgementIgnored() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		CountDownLatch hold = holdNext();
		delivery.deliver();
		h.untilRequested(PATH, 1);
		assertEquals(Duration.ofMillis(EvidenceDelivery.REQUEST_TIMEOUT_MS),
			scheduler.delays.get(scheduler.delays.size() - 1));

		scheduler.fireLast();
		assertEquals(Outcome.TIMED_OUT, nextStatus().outcome());
		hold.countDown();
		assertTrue("the late reply arrives", h.work.runNext(WAIT));
		h.settle();
		assertEquals("and changes nothing", ids, queuedIds());
		assertEquals(consumed, statuses.size());

		assertEquals(Outcome.DELIVERED, pass().outcome());
		assertTrue(queued().isEmpty());
	}

	@Test
	public void serverErrorsKeepEveryEventForTheNextPass() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.script(PATH, new Reply(500, "{\"detail\":\"no\",\"code\":\"internal\"}"));
		h.server.script(PATH, new Reply(503, "{\"detail\":\"no\",\"code\":\"unavailable\"}"));
		h.server.script(PATH, new Reply(413, "{\"detail\":\"no\",\"code\":\"too_large\"}"));

		for (int i = 0; i < 3; i++)
		{
			assertEquals(Outcome.RETRY, pass().outcome());
			assertEquals(ids, queuedIds());
		}
		assertEquals(Outcome.DELIVERED, pass().outcome());
	}

	@Test
	public void a401RenewsAndKeepsTheQueueUntilDeliveryResumes() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.script(PATH, new Reply(401, "{\"detail\":\"no\",\"code\":\"unauthorized\"}"));

		assertEquals(Outcome.UNAUTHORIZED, pass().outcome());
		tracker.disconnected();
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		assertEquals(ids, queuedIds());

		bindTracker();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertTrue(queuedIds().isEmpty());
		assertEquals(2, h.server.requests(PATH).size());
	}

	@Test
	public void a403PausesTheSessionAndKeepsTheQueue() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.script(PATH, new Reply(403, "{\"detail\":\"no\",\"code\":\"insufficient_scope\"}"));

		assertEquals(Outcome.FORBIDDEN, pass().outcome());
		h.until(Phase.PAUSED);
		assertEquals(ids, queuedIds());

		assertEquals(Outcome.NOT_CONNECTED, pass().outcome());
		assertEquals(1, h.server.requests(PATH).size());
	}

	@Test
	public void a429WaitsOutRetryAfterBeforeSendingAgain() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.script(PATH, new Reply(429, "{\"detail\":\"no\",\"code\":\"rate_limited\"}").header("Retry-After", "30"));

		assertEquals(Outcome.RATE_LIMITED, pass().outcome());
		h.clock.now += 29_999;
		assertEquals(Outcome.RATE_LIMITED, pass().outcome());
		assertEquals(1, h.server.requests(PATH).size());
		assertEquals(ids, queuedIds());

		h.clock.now += 1;
		assertEquals(Outcome.DELIVERED, pass().outcome());
	}

	@Test
	public void shutdownWithABatchInFlightKeepsTheQueueAndDropsTheLateReply() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		CountDownLatch hold = holdNext(seen -> answer(seen, List.of(eventIds(seen).get(0)), Map.of(),
			Map.of(eventIds(seen).get(1), "sequence_reused")));
		delivery.deliver();
		h.untilRequested(PATH, 1);

		delivery.shutdown();
		assertEquals(Outcome.SHUT_DOWN, nextStatus().outcome());
		hold.countDown();
		assertTrue(h.work.runNext(WAIT));
		h.settle();

		assertEquals(ids, queuedIds());
		assertFalse(Files.exists(partition().resolve("offer-observations.dead-letter.jsonl")));
		delivery.deliver();
		h.settle();
		assertEquals(consumed, statuses.size());
		assertEquals(1, h.server.requests(PATH).size());
	}

	// --- queued evidence goes only to the Character it was recorded for -------

	@Test
	public void queuedEvidenceGoesUnchangedToItsOwnCharacterWhileAnotherOrNoneIsInTheGame() throws Exception
	{
		recordOffers(2);
		JsonArray recorded = new JsonArray();
		queued().forEach(event -> recorded.add(gson.toJsonTree(event.observation)));
		api.clearDetectedCharacter();
		tracker.characterLogout();
		assertEquals("a game logout drains the queue with no Character detected", Outcome.DELIVERED,
			nextStatus().outcome());
		assertEquals("event IDs, sequences and observed times are as recorded", recorded,
			gson.fromJson(h.server.requests(PATH).get(0).body, JsonObject.class).getAsJsonArray("observations"));

		recordQueued(SessionHarness.CHARACTER, 1);
		Set<String> aIds = queuedIds();
		api.setDetectedCharacter(CHARACTER_B);
		tracker.characterLogin(CHARACTER_B);
		assertEquals("B's login delivers A's queue", Outcome.DELIVERED, nextStatus().outcome());

		assertEquals("A's queue goes to A while B is in the game", aIds,
			new HashSet<>(eventIds(h.server.requests(PATH).get(1))));
		assertTrue("B recorded nothing, so nothing reaches B", h.server.requests(PATH_B).isEmpty());
	}

	@Test
	public void aCharacterWhoseAssignmentEndedStillReceivesItsQueue() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		tracker.characterLogout();
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		// Detection now answers another Character; A is linked but no longer assigned.
		api.setDetectedCharacter(CHARACTER_B);

		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(ids, new HashSet<>(eventIds(h.server.requests(PATH).get(0))));
		assertTrue(queued().isEmpty());
	}

	@Test
	public void onePassTakesOneBatchFromEachCharacterInTurn() throws Exception
	{
		recordQueued(SessionHarness.CHARACTER, 5);
		recordQueued(CHARACTER_B, 1);
		api.clearDetectedCharacter();

		assertEquals(Outcome.DELIVERED, pass().outcome());
		assertEquals("B's queue is served before A's second batch", List.of(PATH, PATH_B, PATH), uploads());
	}

	@Test
	public void theNextPassStartsAfterTheCharacterServedLast() throws Exception
	{
		recordQueued(SessionHarness.CHARACTER, 8);
		recordQueued(CHARACTER_B, 8);
		recordQueued(CHARACTER_C, 8);
		api.clearDetectedCharacter();

		assertEquals(Outcome.MORE_PENDING, pass().outcome());
		assertEquals(Outcome.MORE_PENDING, pass().outcome());

		assertEquals("no Character's backlog holds back another's", List.of(PATH, PATH_B, PATH_C, PATH,
			PATH_B, PATH_C, PATH, PATH_B), uploads());
	}

	@Test
	public void aFailedRequestStillRotatesTheNextPassPastItsCharacter() throws Exception
	{
		recordQueued(SessionHarness.CHARACTER, 1);
		recordQueued(CHARACTER_B, 1);
		api.clearDetectedCharacter();
		h.server.script(PATH, new Reply(503, "{\"detail\":\"no\",\"code\":\"unavailable\"}"));

		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(List.of(PATH), uploads());

		assertEquals(Outcome.DELIVERED, pass().outcome());
		assertEquals("the retry serves B before A is tried again", List.of(PATH, PATH_B, PATH), uploads());
		List<Seen> sent = h.server.requests(PATH);
		assertEquals("A's events go out unchanged", observationsText(sent.get(0)), observationsText(sent.get(1)));
		assertTrue(queued().isEmpty());
		assertTrue(queued(CHARACTER_B).isEmpty());
	}

	@Test
	public void aRefusalForOneCharacterLetsTheOthersDrainAndIsRetried() throws Exception
	{
		recordQueued(SessionHarness.CHARACTER, 1);
		recordQueued(CHARACTER_B, 1);
		api.clearDetectedCharacter();
		Set<String> aIds = queuedIds();
		h.server.respond(PATH, seen -> new Reply(404, "{\"detail\":\"not found\",\"code\":\"not_found\"}"));

		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(1, h.server.requests(PATH_B).size());
		assertTrue(queued(CHARACTER_B).isEmpty());
		assertEquals("A's queue is kept whole", aIds, queuedIds());
	}

	@Test
	public void aPartitionAnotherProcessIsDeliveringIsLeftToItWhileTheOthersDrain() throws Exception
	{
		recordQueued(SessionHarness.CHARACTER, 1);
		recordQueued(CHARACTER_B, 1);
		Set<String> aIds = queuedIds();
		Path barrier = temp.getRoot().toPath().resolve("start");
		Path release = temp.getRoot().toPath().resolve("release");
		Process holder = new ProcessBuilder(Paths.get(System.getProperty("java.home"), "bin", "java").toString(),
			"-cp", System.getProperty("java.class.path"), "com.qualityflippingalgorithm.offers.OfferEvidencePeer",
			root.toString(), "hold-lease", barrier.toString(), partition().toString(), release.toString())
			.redirectErrorStream(true).start();
		try
		{
			Files.createFile(barrier);
			BufferedReader output = new BufferedReader(new InputStreamReader(holder.getInputStream(),
				StandardCharsets.UTF_8));
			assertEquals("HELD", output.readLine());

			assertEquals(Outcome.MORE_PENDING, pass().outcome());
			assertTrue("A's batch is the other process's to send", h.server.requests(PATH).isEmpty());
			assertEquals(1, h.server.requests(PATH_B).size());
			assertEquals(aIds, queuedIds());

			Files.createFile(release);
			assertTrue(holder.waitFor(30, TimeUnit.SECONDS));
			assertEquals(Outcome.DELIVERED, pass().outcome());
			assertTrue(queued().isEmpty());
		}
		finally
		{
			holder.destroyForcibly();
		}
	}

	@Test
	public void aQueueStaysPausedAndIntactWhileItsAuthorizationIsRevoked() throws Exception
	{
		recordOffers(1);
		byte[] recorded = Files.readAllBytes(outbox());
		tracker.characterLogout();
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		tracker.disconnected();

		assertEquals(Outcome.NOT_CONNECTED, pass().outcome());
		assertTrue(java.util.Arrays.equals(recorded, Files.readAllBytes(outbox())));
		assertTrue(h.server.requests(PATH).isEmpty());
	}

	@Test
	public void aCharacterChangeWhileABatchIsInFlightStillAppliesItsAcknowledgement() throws Exception
	{
		recordOffers(1);
		CountDownLatch hold = holdNext();
		delivery.deliver();
		h.untilRequested(PATH, 1);

		api.setDetectedCharacter(CHARACTER_B);
		hold.countDown();

		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertTrue(queued().isEmpty());
		assertTrue(h.server.requests(PATH_B).isEmpty());
	}

	@Test
	public void anAcknowledgementForAnotherCharacterLeavesEveryEventQueued() throws Exception
	{
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.respond(PATH, seen -> {
			JsonObject body = gson.fromJson(answer(seen, eventIds(seen), Map.of(), Map.of()).body, JsonObject.class);
			body.addProperty("character_id", CHARACTER_B.characterId());
			return new Reply(200, gson.toJson(body));
		});

		assertEquals(Outcome.RETRY, pass().outcome());
		assertEquals(ids, queuedIds());
		assertFalse(Files.exists(partition().resolve("offer-observations.unresolved.jsonl")));
	}

	// --- partitions belong to their own Account -------------------------------

	// A re-link replaces the Linked device but not the Character's history, so
	// what the revoked device left queued is the next device's to upload.
	@Test
	public void aRevokedDevicesQueueIsDeliveredByTheNextDeviceOfTheSameAccount() throws Exception
	{
		recordOffers(1);
		Set<String> queuedBefore = queuedIds();
		h.server.script(PATH, new Reply(401, "{\"detail\":\"revoked\",\"code\":\"unauthorized\"}"));
		h.server.script(OkHttpTokenExchange.TOKEN_PATH, new Reply(400, "{\"error\":\"invalid_grant\"}"));
		assertEquals(Outcome.UNAUTHORIZED, pass().outcome());
		h.until(Phase.RECONNECT_REQUIRED);
		tracker.disconnected();
		delivery.shutdown();
		openTracker();
		delivery = delivery(LIMITS);
		tracker.setEvidenceDelivery(delivery);
		assertEquals(queuedBefore, queuedIds());

		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_B)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(Phase.CONNECTED);
		bindTracker();

		EvidenceDelivery.Status status = nextStatus();
		assertEquals(Outcome.DELIVERED, status.outcome());
		assertEquals(2, h.server.requests(PATH).size());
		assertEquals(queuedBefore, new java.util.HashSet<>(eventIds(h.server.requests(PATH).get(1))));
		assertTrue(queued().isEmpty());
		assertFalse(Files.exists(partition().resolve("offer-observations.dead-letter.jsonl")));
	}

	@Test
	public void accountBNeverRemovesDeadLettersOrUploadsAccountAsEvents() throws Exception
	{
		recordOffers(1);
		Path aOutbox = outbox();
		byte[] before = Files.readAllBytes(aOutbox);
		Set<String> aIds = queuedIds();
		CountDownLatch hold = holdNext(seen -> answer(seen, List.of(eventIds(seen).get(0)),
			Map.of(eventIds(seen).get(0), "identity_mismatch"), Map.of(eventIds(seen).get(1), "sequence_reused")));
		delivery.deliver();
		h.untilRequested(PATH, 1);

		tracker.characterLogout();
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		tracker.disconnected();
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(view -> view.phase() == Phase.CONNECTED && "Op Beta".equals(view.accountName()));
		bindTracker();
		hold.countDown();

		assertEquals("A's acknowledgement lands under B and is not applied", Outcome.STALE, nextStatus().outcome());
		assertEquals("B's own pass has nothing of A's to send", Outcome.IDLE, nextStatus().outcome());
		assertTrue(java.util.Arrays.equals(before, Files.readAllBytes(aOutbox)));
		assertFalse(Files.exists(aOutbox.resolveSibling("offer-observations.dead-letter.jsonl")));
		assertFalse(Files.exists(aOutbox.resolveSibling("offer-observations.unresolved.jsonl")));

		login(CHARACTER_B);
		recordOffers(1);
		EvidenceDelivery.Status b = pass();
		assertEquals(Outcome.DELIVERED, b.outcome());
		assertEquals(1, h.server.requests(PATH).size());
		Seen bRequest = h.server.requests(PATH_B).get(0);
		assertEquals("Bearer bearer-2", bRequest.authorization);
		for (String id : eventIds(bRequest))
		{
			assertFalse(aIds.contains(id));
		}
		assertTrue(java.util.Arrays.equals(before, Files.readAllBytes(aOutbox)));
		assertEquals(aIds, ids(new OfferObservationOutbox(GSON).readAll(SessionHarness.pluginPath(aOutbox))));
	}

	@Test
	public void ordinaryChecksDeliverAllCharacterQueuesWhileLoggedOut() throws Exception
	{
		tracker.characterLogout();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		api.clearDetectedCharacter();
		recordQueued(SessionHarness.CHARACTER, 1);
		recordQueued(CHARACTER_B, 1);
		h.clock.now = 1_700_000_100_000L;
		delivery.start();
		assertEquals("startup drains queued history without a game login", Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(List.of(PATH, PATH_B), uploads());
		recordQueued(SessionHarness.CHARACTER, 1);
		recordQueued(CHARACTER_B, 1);
		assertNoDelivery();
		assertEquals(Duration.ofMillis(300_000), scheduler.delays.get(scheduler.delays.size() - 1));
		h.clock.now += scheduler.delays.get(scheduler.delays.size() - 1).toMillis();
		scheduler.fireLast();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertTrue(queued().isEmpty());
		assertEquals(List.of(PATH, PATH_B, PATH, PATH_B), uploads());
	}

	@Test
	public void shutdownCancelsOrdinaryAndRetryTimersAndRestartDeliversTheDurableQueue() throws Exception
	{
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.respond(PATH, seen -> new Reply(503, "{}"));
		assertEquals(Outcome.RETRY, pass().outcome());
		int retryTimer = scheduler.tasks.size() - 1;
		int ordinaryTimer = retryTimer - 1;
		delivery.shutdown();
		h.settle();
		assertTrue(scheduler.cancelled.get(retryTimer));
		assertTrue(scheduler.cancelled.get(ordinaryTimer));
		scheduler.forceFire(retryTimer);
		scheduler.forceFire(ordinaryTimer);
		delivery.deliver();
		delivery.start();
		assertNoDelivery();
		assertEquals(ids, queuedIds());
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		delivery = delivery(LIMITS);
		tracker.setEvidenceDelivery(delivery);
		delivery.start();
		assertEquals("restart does not wait for the ordinary interval", Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(ids, new HashSet<>(eventIds(h.server.requests(PATH).get(1))));
		assertTrue(queued().isEmpty());
	}

	@Test
	public void longRetryAfterCannotBeBypassedOrResetByOrdinaryScheduling() throws Exception
	{
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.respond(PATH, seen -> new Reply(429, "{}").header("Retry-After", "600"));
		assertEquals(Outcome.RATE_LIMITED, pass().outcome());
		for (int attempt = 0; attempt < 3; attempt++)
		{
			int retryTimer = scheduler.tasks.size() - 1;
			int ordinaryTimer = retryTimer - 1;
			assertEquals(Duration.ofMinutes(10), scheduler.delays.get(retryTimer));
			assertEquals(Duration.ofMinutes(10), scheduler.delays.get(ordinaryTimer));
			h.clock.now += 599_999;
			assertNoDelivery();
			h.clock.now++;
			scheduler.forceFire(ordinaryTimer);
			assertNoDelivery();
			assertFalse("the pending retry was not replaced", scheduler.cancelled.get(retryTimer));
			int timers = scheduler.tasks.size();
			scheduler.forceFire(retryTimer);
			assertEquals(Outcome.RATE_LIMITED, nextStatus().outcome());
			if (attempt == 2)
			{
				assertEquals("exhaustion schedules only the request timeout and next ordinary check", 2,
					scheduler.tasks.size() - timers);
			}
		}
		assertEquals(4, h.server.requests(PATH).size());
		assertEquals(ids, queuedIds());
		assertEquals("exhaustion still honors Retry-After", Duration.ofMinutes(10),
			scheduler.delays.get(scheduler.delays.size() - 1));
	}

	@Test
	public void aSupersededRetryCallbackNeitherRunsNorClearsTheNewerRetryAfter() throws Exception
	{
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.respond(PATH, seen -> new Reply(429, "{}").header("Retry-After", "30"));
		assertEquals(Outcome.RATE_LIMITED, pass().outcome());
		int oldRetry = scheduler.tasks.size() - 1;
		assertEquals(Duration.ofSeconds(30), scheduler.delays.get(oldRetry));

		h.clock.now += 30_000;
		h.server.respond(PATH, seen -> new Reply(429, "{}").header("Retry-After", "600"));
		assertEquals(Outcome.RATE_LIMITED, pass().outcome());
		assertTrue("the immediate pass cancelled the older retry", scheduler.cancelled.get(oldRetry));
		int newRetry = scheduler.tasks.size() - 1;
		assertEquals(Duration.ofMinutes(10), scheduler.delays.get(newRetry));
		int timers = scheduler.tasks.size();

		scheduler.forceFire(oldRetry);
		assertNoDelivery();
		assertEquals("the stale callback scheduled nothing", timers, scheduler.tasks.size());
		assertFalse("the newer retry is still pending", scheduler.cancelled.get(newRetry));
		scheduler.forceFire(newRetry - 1);
		assertNoDelivery();
		assertEquals("the ordinary wait still yields to the newer retry", timers, scheduler.tasks.size());
		assertEquals(2, h.server.requests(PATH).size());
		assertEquals(ids, queuedIds());

		h.clock.now += 600_000;
		h.server.respond(PATH, seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
		scheduler.forceFire(newRetry);
		assertEquals("the newer Retry-After controls the next pass", Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(ids, new HashSet<>(eventIds(h.server.requests(PATH).get(2))));
		assertTrue(queued().isEmpty());
		scheduler.forceFire(oldRetry);
		assertNoDelivery();
	}

	@Test
	public void retryCallbacksArrivingAfterShutdownLeaveTheQueueIntact() throws Exception
	{
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.respond(PATH, seen -> new Reply(429, "{}").header("Retry-After", "30"));
		assertEquals(Outcome.RATE_LIMITED, pass().outcome());
		int oldRetry = scheduler.tasks.size() - 1;
		h.clock.now += 30_000;
		assertEquals(Outcome.RATE_LIMITED, pass().outcome());
		int newRetry = scheduler.tasks.size() - 1;
		delivery.shutdown();
		h.settle();
		assertTrue(scheduler.cancelled.get(newRetry));
		int timers = scheduler.tasks.size();
		h.clock.now += 600_000;
		scheduler.forceFire(oldRetry);
		scheduler.forceFire(newRetry);
		assertNoDelivery();
		assertEquals(timers, scheduler.tasks.size());
		assertEquals(2, h.server.requests(PATH).size());
		assertEquals(ids, queuedIds());
	}

	@Test
	public void retryPassesRestartTheOrdinaryWaitAndExhaustionWaitsForFreshJitter() throws Exception
	{
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		List<Integer> obsoleteTimers = new ArrayList<>();
		obsoleteTimers.add(scheduler.tasks.size() - 1);
		h.clock.now += 299_000;
		recordOffers(1);
		Set<String> ids = queuedIds();
		h.server.respond(PATH, seen -> new Reply(503, "{}"));
		jitters.addAll(List.of(1_000, 2_000, 3_000, 30_000));
		assertEquals(Outcome.RETRY, pass().outcome());
		long[] backoffs = {2_000, 5_000, 15_000};
		long[] ordinaryWaits = {301_000, 302_000, 303_000};
		for (int attempt = 0; attempt < 3; attempt++)
		{
			int retryTimer = scheduler.tasks.size() - 1;
			int ordinaryTimer = retryTimer - 1;
			assertEquals(Duration.ofMillis(backoffs[attempt]), scheduler.delays.get(retryTimer));
			assertEquals(Duration.ofMillis(ordinaryWaits[attempt]), scheduler.delays.get(ordinaryTimer));
			for (int oldTimer : obsoleteTimers) scheduler.forceFire(oldTimer);
			assertNoDelivery();
			obsoleteTimers.add(ordinaryTimer);
			h.clock.now += backoffs[attempt];
			scheduler.forceFire(retryTimer);
			assertEquals(Outcome.RETRY, nextStatus().outcome());
			assertTrue("the retry cancels its previous ordinary wait", scheduler.cancelled.get(ordinaryTimer));
		}
		assertEquals("initial attempt and three retries", 4, h.server.requests(PATH).size());
		assertEquals(Duration.ofMillis(330_000), scheduler.delays.get(scheduler.delays.size() - 1));
		assertEquals(ids, queuedIds());
		for (int oldTimer : obsoleteTimers) scheduler.forceFire(oldTimer);
		assertNoDelivery();
		h.clock.now += 330_000;
		scheduler.fireLast();
		assertEquals(Outcome.RETRY, nextStatus().outcome());
		assertEquals("the ordinary attempt begins a new retry budget", Duration.ofSeconds(2),
			scheduler.delays.get(scheduler.delays.size() - 1));
		assertEquals(5, h.server.requests(PATH).size());
	}

	@Test
	public void immediateTriggersCoalesceAndRestartTheWaitWithoutOverlapping() throws Exception
	{
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		int oldTimer = scheduler.tasks.size() - 1;
		h.clock.now += 10_000;
		immediateDelivery = true;
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 0, 10));
		change(0, offer(GrandExchangeOfferState.BUYING, 554, 3, 10));
		assertNoDelivery();
		CountDownLatch hold = holdNext();
		change(0, offer(GrandExchangeOfferState.BOUGHT, 554, 10, 10));
		h.untilRequested(PATH, 1);
		assertTrue(scheduler.cancelled.get(oldTimer));
		delivery.deliver();
		delivery.deliver();
		scheduler.forceFire(oldTimer);
		h.settle();
		assertEquals("no overlapping HTTP request", 1, h.server.requests(PATH).size());
		assertEquals("the running pass has not restarted the timer", 1, jitterBounds.size());
		jitters.addAll(List.of(7_000, 17_000));
		h.clock.now += 3_000;
		hold.countDown();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals("two immediate triggers coalesce into one follow-up", Outcome.IDLE, nextStatus().outcome());
		assertEquals(3, jitterBounds.size());
		assertEquals(Duration.ofMillis(317_000), scheduler.delays.get(scheduler.delays.size() - 1));
		int supersededTimer = scheduler.tasks.size() - 2;
		assertEquals(Duration.ofMillis(307_000), scheduler.delays.get(supersededTimer));
		assertTrue(scheduler.cancelled.get(supersededTimer));
		scheduler.forceFire(oldTimer);
		scheduler.forceFire(supersededTimer);
		assertNoDelivery();
		h.clock.now += 317_000;
		scheduler.fireLast();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
	}

	@Test
	public void ordinaryWaitStartsAfterTheLastBatchCompletes() throws Exception
	{
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		recordOffers(4);
		CountDownLatch first = holdNext();
		h.clock.now += 300_000;
		scheduler.fireLast();
		h.untilRequested(PATH, 1);
		CountDownLatch second = holdNext();
		assertEquals("no new wait while the first batch runs", 1, jitterBounds.size());
		h.clock.now += 4_000;
		first.countDown();
		h.untilRequested(PATH, 2);
		assertEquals("the second batch belongs to the same pass", 1, jitterBounds.size());
		h.clock.now += 5_000;
		long completedAt = h.clock.now;
		jitters.add(17_000);
		second.countDown();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(Duration.ofMillis(317_000), scheduler.delays.get(scheduler.delays.size() - 1));
		assertEquals(2, jitterBounds.size());

		immediateDelivery = true;
		change(0, offer(GrandExchangeOfferState.BUYING, 555, 0, 10));
		h.clock.now = completedAt + 316_999;
		assertNoDelivery();
		h.clock.now++;
		scheduler.fireLast();
		assertEquals(Outcome.DELIVERED, nextStatus().outcome());
		assertEquals(3, h.server.requests(PATH).size());
	}

	@Test
	public void emptyChecksSampleFreshJitterAcrossTheEntireRangeWithoutHttp() throws Exception
	{
		jitters.addAll(List.of(0, 30_000, 12_345));
		delivery.start();
		assertEquals(Outcome.IDLE, nextStatus().outcome());
		for (long wait : new long[]{300_000, 330_000, 312_345})
		{
			assertEquals(Duration.ofMillis(wait), scheduler.delays.get(scheduler.delays.size() - 1));
			h.clock.now += wait;
			scheduler.fireLast();
			assertEquals(Outcome.IDLE, nextStatus().outcome());
		}
		assertEquals("a fresh sample for each completed check", List.of(30_001, 30_001, 30_001, 30_001), jitterBounds);
		assertTrue(uploads().isEmpty());
	}

	// --- helpers ------------------------------------------------------------------

	private void assertNoDelivery()
	{
		int calls = h.server.requests(PATH).size();
		h.settle();
		assertEquals("no upload started", calls, h.server.requests(PATH).size());
		assertEquals("no delivery pass requested", consumed, statuses.size());
	}

	private EvidenceDelivery delivery(EvidenceDelivery.Limits limits)
	{
		return new EvidenceDelivery(api, GSON, h.session, evidenceRoot(), h.work,
			scheduler, h.ui, h.clock, limits, statuses::add, new Random()
			{
				@Override
				public int nextInt(int bound)
				{
					jitterBounds.add(bound);
					return jitters.isEmpty() ? 0 : jitters.remove();
				}
			});
	}

	/**
	 * A genuine game login, which detection resolves to its Character, whose
	 * slots then arrive (EMPTY past {@code live}); its delivery pass finds
	 * nothing queued.
	 */
	private void login(DetectedCharacter character, GrandExchangeOffer... live) throws InterruptedException
	{
		api.setDetectedCharacter(character);
		tracker.characterLogin(character);
		assertEquals("a login delivers before it reads the slots", Outcome.IDLE, nextStatus().outcome());
		liveSlots(live);
	}

	private void liveSlots(GrandExchangeOffer... live)
	{
		for (int slot = 0; slot < 8; slot++)
		{
			change(slot, slot < live.length ? live[slot] : offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
		}
	}

	private static Scheduler.Cancellable serverListsNothing(String origin, String userId, String deviceId,
		SlotReader.Listener listener)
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
		listener.onSlots(view);
		return () -> { };
	}

	private void bindTracker()
	{
		SessionView view = h.last();
		tracker.connected(view.origin(), view.accountId(), view.deviceId());
	}

	/** Starts a pass and waits for it to end. */
	private EvidenceDelivery.Status pass() throws InterruptedException
	{
		delivery.deliver();
		return nextStatus();
	}

	private EvidenceDelivery.Status nextStatus() throws InterruptedException
	{
		long giveUp = System.nanoTime() + WAIT.toNanos();
		h.settle();
		while (statuses.size() <= consumed)
		{
			if (System.nanoTime() > giveUp)
			{
				throw new AssertionError("no pass ended; statuses " + statuses);
			}
			h.work.runNext(Duration.ofMillis(50));
			h.settle();
		}
		return statuses.get(consumed++);
	}

	/** Holds the next request's reply (an acknowledgement of everything) until the latch is counted down. */
	private CountDownLatch holdNext()
	{
		return holdNext(seen -> answer(seen, eventIds(seen), Map.of(), Map.of()));
	}

	private CountDownLatch holdNext(Function<Seen, Reply> then)
	{
		CountDownLatch hold = new CountDownLatch(1);
		AtomicBoolean first = new AtomicBoolean(true);
		h.server.respond(PATH, seen -> {
			Reply reply = then.apply(seen);
			if (first.getAndSet(false))
			{
				reply.hold = hold;
			}
			return reply;
		});
		return hold;
	}

	private Reply answer(Seen seen, List<String> acknowledged, Map<String, String> unresolved,
		Map<String, String> rejected)
	{
		JsonObject body = new JsonObject();
		body.addProperty("batch_id", batchId(seen));
		JsonArray acks = new JsonArray();
		acknowledged.forEach(acks::add);
		body.add("acknowledged_event_ids", acks);
		body.add("unresolved_events", reasons(unresolved));
		body.add("rejected_events", reasons(rejected));
		return new Reply(200, gson.toJson(body));
	}

	private static JsonArray reasons(Map<String, String> byId)
	{
		JsonArray array = new JsonArray();
		byId.forEach((id, reason) -> {
			JsonObject entry = new JsonObject();
			entry.addProperty("event_id", id);
			entry.addProperty("reason", reason);
			array.add(entry);
		});
		return array;
	}

	private String batchId(Seen seen)
	{
		return gson.fromJson(seen.body, JsonObject.class).get("batch_id").getAsString();
	}

	private List<String> eventIds(Seen seen)
	{
		List<String> ids = new ArrayList<>();
		for (JsonElement observation : gson.fromJson(seen.body, JsonObject.class).getAsJsonArray("observations"))
		{
			ids.add(observation.getAsJsonObject().get("event_id").getAsString());
		}
		return ids;
	}

	private static String observationsText(Seen seen)
	{
		return seen.body.substring(seen.body.indexOf("\"observations\":"));
	}

	/** Posts and collects {@code count} distinct Offers in slot 0: a posted and a departed event each. */
	private void recordOffers(int count)
	{
		for (int i = 0; i < count; i++)
		{
			change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
			change(0, offer(GrandExchangeOfferState.BUYING, 554 + i, 0, 10));
		}
		change(0, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
	}

	private void change(int slot, GrandExchangeOffer offer)
	{
		GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
		event.setSlot(slot);
		event.setOffer(offer);
		if (!immediateDelivery) tracker.setEvidenceDelivery(null);
		try { tracker.onGrandExchangeOfferChanged(event); }
		finally { tracker.setEvidenceDelivery(quiet ? null : delivery); }
	}

	/** Account A's queue for {@link SessionHarness#CHARACTER}: u-1. */
	private Path outbox() throws Exception
	{
		return outbox(SessionHarness.CHARACTER);
	}

	private Path outbox(DetectedCharacter character) throws Exception
	{
		// The queue file goes when it empties; the marker stays.
		return partitionDirectory("u-1", character.characterId())
			.resolve("offer-observations.outbox.jsonl");
	}

	/** One Character's partition, found by the marker its recorder wrote. */
	private Path partitionDirectory(String userId, String characterId) throws Exception
	{
		try (Stream<Path> markers = Files.walk(root))
		{
			for (Path marker : markers.filter(p -> p.getFileName().toString().equals("character-binding.json"))
				.collect(Collectors.toList()))
			{
				JsonObject saved = gson.fromJson(Files.readString(marker), JsonObject.class);
				if (saved.get("user_id").getAsString().equals(userId)
					&& saved.get("character_id").getAsString().equals(characterId))
				{
					return marker.getParent();
				}
			}
		}
		throw new AssertionError("nothing recorded for " + characterId + " of " + userId);
	}

	/** Records {@code count} Offers' evidence for {@code character} without starting any pass. */
	private void recordQueued(DetectedCharacter character, int count) throws Exception
	{
		quiet = true;
		tracker.setEvidenceDelivery(null);
		try
		{
			tracker.characterLogout();
			tracker.characterLogin(character);
			for (int slot = 0; slot < 8; slot++)
			{
				change(slot, offer(GrandExchangeOfferState.EMPTY, 0, 0, 0));
			}
			recordOffers(count);
			tracker.characterLogout();
		}
		finally
		{
			quiet = false;
			tracker.setEvidenceDelivery(delivery);
		}
	}

	/** The Characters each upload so far went to, in order. */
	private List<String> uploads()
	{
		return h.server.seen.stream().map(seen -> seen.path)
			.filter(path -> PATH.equals(path) || PATH_B.equals(path) || PATH_C.equals(path))
			.collect(Collectors.toList());
	}

	private List<OfferObservationOutbox.PendingEvent> queued(DetectedCharacter character) throws Exception
	{
		return new OfferObservationOutbox(GSON).readAll(SessionHarness.pluginPath(outbox(character)));
	}

	private Path partition() throws Exception
	{
		return outbox().getParent();
	}

	private List<OfferObservationOutbox.PendingEvent> queued() throws Exception
	{
		return new OfferObservationOutbox(GSON).readAll(SessionHarness.pluginPath(outbox()));
	}

	private Set<String> queuedIds() throws Exception
	{
		return ids(queued());
	}

	private java.util.LinkedHashSet<String> orderedIds() throws Exception
	{
		java.util.LinkedHashSet<String> ids = new java.util.LinkedHashSet<>();
		queued().forEach(event -> ids.add(event.observation.eventId));
		return ids;
	}

	private static Set<String> ids(List<OfferObservationOutbox.PendingEvent> events)
	{
		Set<String> ids = new HashSet<>();
		events.forEach(event -> ids.add(event.observation.eventId));
		return ids;
	}

	private static GrandExchangeOffer offer(GrandExchangeOfferState state, int itemId, int sold, int total)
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
				return 5;
			}

			@Override
			public long getSpent()
			{
				return 5L * sold;
			}

			@Override
			public GrandExchangeOfferState getState()
			{
				return state;
			}
		};
	}
}
