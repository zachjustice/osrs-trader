package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.GameSession;
import com.qualityflippingalgorithm.LiveContext;
import com.qualityflippingalgorithm.PersonalRecommendations;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.api.ActiveOffer;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.PluginCredential;
import com.qualityflippingalgorithm.api.RecommendationPoll;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.google.gson.Gson;
import com.google.gson.JsonElement;
import com.google.gson.JsonParser;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.UUID;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.function.BiConsumer;
import java.util.function.BooleanSupplier;
import javax.swing.SwingUtilities;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GrandExchangeOfferChanged;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Personal Recommendations and Decisions over the Plugin session, end to end
 * through {@link SessionHarness}: the real session, real OkHttp calls to a
 * scripted loopback server, and hand-driven executors and scheduler. Nothing
 * sleeps; a held reply is how a request is kept in flight.
 */
public class PersonalRecommendationsTest
{
	private static final String RECOMMENDATIONS = SessionHarness.portfolio("/recommendations");
	private static final String DECISIONS = SessionHarness.portfolio("/decisions");
	private static final String SET_JSON = "{\"user_id\":\"u-1\",\"recommendation_id\":42,"
		+ "\"score_generated_at_ms\":1787273002000,\"requested_at_ms\":1787273010123,\"horizon_minutes\":240,"
		+ "\"items\":[{\"item_id\":555,\"name\":\"Water rune\",\"buy\":4,\"sell\":7,"
		+ "\"qty\":12000,\"net_unit\":2.5,\"e_profit\":29500.5,\"score\":1250.75,\"slot_hours\":2.2,\"expected_bought\":11200,\"expected_sold\":10300,\"insta_buy\":6,\"insta_sell\":4,"
		+ "\"last_buy_price\":4,\"last_sell_price\":7,\"full_qty\":20000,\"remaining_buy_limit\":12000}],"
		+ "\"remaining_gold\":904000,\"remaining_slots\":1,\"open_offers\":4}";
	private static final String EMPTY_SET_JSON = emptySet(240);
	private static final String ACK_JSON = "{\"recorded\":true}";
	private static final String ERROR_JSON = "{\"detail\":\"no\",\"code\":\"%s\"}";

	private static String emptySet(int horizonMinutes)
	{
		return "{\"user_id\":\"u-1\",\"recommendation_id\":43,"
			+ "\"score_generated_at_ms\":1787273002000,\"requested_at_ms\":1787273010123,\"horizon_minutes\":"
			+ horizonMinutes + ",\"items\":[],\"remaining_gold\":0,"
			+ "\"remaining_slots\":0,\"open_offers\":8}";
	}

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private PersonalRecommendations feed;
	private final List<RecommendationSet> applied = new CopyOnWriteArrayList<>();
	private final List<String> notices = new CopyOnWriteArrayList<>();
	private final List<TransportException> refusals = new CopyOnWriteArrayList<>();
	/** Every Decision handed to the transport, recorded as the call is made rather than when the server reads it. */
	private final List<DecisionSubmission> dispatched = new CopyOnWriteArrayList<>();
	private long generation = 1;
	private long liveRevision;
	private int horizon = 240;
	private final AtomicBoolean characterAllowed = new AtomicBoolean(true);
	private Runnable nextGenerationRead = () -> { };

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		FlipApiClient api = new FlipApiClient(h.http, new Gson())
		{
			@Override
			public void postDecision(PluginCredential credential, DecisionSubmission decision,
				DecisionAckCallback callback)
			{
				dispatched.add(decision);
				super.postDecision(credential, decision, callback);
			}
		};
		api.setDetectedCharacter(SessionHarness.CHARACTER);
		feed = new PersonalRecommendations(api, h.session, h.ui,
			h.scheduler, new PersonalRecommendations.Context()
			{
				@Override
				public long generation()
				{
					Runnable beforeRead = nextGenerationRead;
					nextGenerationRead = () -> { };
					beforeRead.run();
					return generation;
				}

				@Override
				public long liveRevision()
				{
					return liveRevision;
				}

				@Override
				public int horizonMinutes()
				{
					return horizon;
				}
			}, new PersonalRecommendations.Listener()
			{
				@Override
				public void onRecommendations(RecommendationSet set)
				{
					applied.add(set);
				}

				@Override
				public void onUnavailable()
				{
					notices.add("offline");
				}

				@Override
				public void onDecisionRefused(DecisionSubmission decision, TransportException why)
				{
					refusals.add(why);
				}
			}, characterAllowed::get);
		baseline = h.scheduler.tasks.size();
	}

	@After
	public void tearDown()
	{
		h.close();
	}

	// --- the exact request ----------------------------------------------

	@Test
	public void aPollSendsTheBearerAndTheExactBodyWithAFreshKey() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));

		feed.poll(new LiveContext(1_000_000, 3, List.of(new ActiveOffer(2, 554, true)), liveRevision), Arrays.asList(561));
		untilApplied(1);

		Seen seen = h.server.requests(RECOMMENDATIONS).get(0);
		assertEquals("POST", seen.method);
		assertEquals("Bearer bearer-1", seen.authorization);
		assertNull(seen.cookie);
		assertEquals(new JsonParser().parse("{\"compare\":true,\"gold\":1000000,\"slots\":3,\"membership\":\"member\",\"f2p_world\":false,\"skip\":[561],\"active_offers\":[{\"slot\":2,\"item_id\":554,\"is_buy\":true}],"
			+ "\"horizon_minutes\":240}"), new JsonParser().parse(seen.body));
		assertEquals(42, applied.get(0).getRecommendationId());
		assertEquals("a UUID", key(seen), UUID.fromString(key(seen)).toString());
		assertTrue(notices.isEmpty());
	}

	@Test
	public void f2pWorldPollSendsRestrictedCharacterContext() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));

		feed.poll(new LiveContext(1_000_000, 2, List.of(new ActiveOffer(1, 554, true)),
			liveRevision, "member", true), Collections.emptyList());
		untilApplied(1);

		Seen seen = h.server.requests(RECOMMENDATIONS).get(0);
		assertEquals(new JsonParser().parse("{\"compare\":true,\"gold\":1000000,\"slots\":2,\"membership\":\"member\",\"f2p_world\":true,"
			+ "\"active_offers\":[{\"slot\":1,\"item_id\":554,\"is_buy\":true}],\"horizon_minutes\":240}"),
			new JsonParser().parse(seen.body));
	}

	@Test
	public void everyLogicalPollGetsItsOwnKey() throws Exception
	{
		h.server.byDefault(RECOMMENDATIONS, new Reply(200, SET_JSON));

		feed.poll(new LiveContext(1_000, 1, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(1);
		feed.poll(new LiveContext(1_000, 1, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(2);

		List<Seen> seen = h.server.requests(RECOMMENDATIONS);
		assertEquals(2, seen.size());
		assertNotEquals("the same inputs, a new poll: a new key", key(seen.get(0)), key(seen.get(1)));
	}

	@Test
	public void zeroGoldAndZeroSlotsAreValidAndAnEmptyListIsNotAnError() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(200, emptySet(30)));
		horizon = 30;

		feed.poll(new LiveContext(0, 0, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(1);

		Seen seen = h.server.requests(RECOMMENDATIONS).get(0);
		assertEquals(new JsonParser().parse("{\"compare\":true,\"gold\":0,\"slots\":0,\"membership\":\"member\",\"f2p_world\":false,\"active_offers\":[],\"horizon_minutes\":30}"),
			new JsonParser().parse(seen.body));
		assertTrue(applied.get(0).getItems().isEmpty());
		assertEquals(0, applied.get(0).getRemainingSlots());
		assertTrue("an empty result is not offline", notices.isEmpty());
	}

	// --- retries ---------------------------------------------------------

	@Test
	public void queuedRetryDoesNotSendAfterCharacterPermissionCloses() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilNotice(1);
		untilTimers(1);
		characterAllowed.set(false);
		fireRetry();
		assertEquals(1, h.server.requests(RECOMMENDATIONS).size());
	}

	@Test
	public void renewalDecisionWaitsForMatchingCharacterCheck() throws Exception
	{
		h.storage.held = true;
		h.session.reportUnauthorized(h.session.authorization());
		h.settle();
		feed.decide(decision("character-check", 42));
		h.storage.held = false;
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		characterAllowed.set(false);
		feed.resumePending();
		h.settle();
		assertEquals(0, h.server.requests(DECISIONS).size());
		characterAllowed.set(true);
		h.server.script(DECISIONS, new Reply(200, ACK_JSON));
		feed.resumePending();
		h.untilRequested(DECISIONS, 1);
	}

	@Test
	public void aTransportRetryReusesTheKeyAndBodyAndOnlyThatRetryDoes() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));
		h.server.byDefault(RECOMMENDATIONS, new Reply(200, SET_JSON));

		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Arrays.asList(561));
		untilNotice(1);
		untilTimers(1);
		assertTrue("nothing applied while the poll failed", applied.isEmpty());
		assertEquals("the retry waits for its timer", 1, h.server.requests(RECOMMENDATIONS).size());

		fireRetry();
		untilApplied(1);

		List<Seen> seen = h.server.requests(RECOMMENDATIONS);
		assertEquals(2, seen.size());
		assertEquals(key(seen.get(0)), key(seen.get(1)));
		assertEquals(seen.get(0).body, seen.get(1).body);

		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Arrays.asList(561));
		untilApplied(2);
		assertNotEquals("the next poll is a new question", key(seen.get(0)),
			key(h.server.requests(RECOMMENDATIONS).get(2)));
	}

	@Test
	public void aNetworkFailureKeepsTheKeyForItsRetry() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));
		h.server.close();
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilNotice(1);
		untilTimers(1);
		assertTrue(applied.isEmpty());
		assertEquals("a retry is scheduled", 1, retryTimers());
	}

	@Test
	public void a429WaitsForRetryAfterThenRetriesTheSamePoll() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(429, String.format(ERROR_JSON, "rate_limited"))
			.header("Retry-After", "7"));
		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));

		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 1);
		untilTimers(1);

		assertEquals(Duration.ofSeconds(7), lastDelay());
		assertEquals("no request before Retry-After has passed", 1, h.server.requests(RECOMMENDATIONS).size());
		assertTrue("a rate limit is not an outage", notices.isEmpty());

		fireRetry();
		untilApplied(1);
		List<Seen> seen = h.server.requests(RECOMMENDATIONS);
		assertEquals(key(seen.get(0)), key(seen.get(1)));
	}

	@Test
	public void retriesStopAfterABoundedNumberOfAttempts() throws Exception
	{
		h.server.byDefault(RECOMMENDATIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));

		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		for (int sent = 1; sent < PersonalRecommendations.MAX_ATTEMPTS; sent++)
		{
			h.untilRequested(RECOMMENDATIONS, sent);
			untilTimers(sent);
			fireRetry();
		}
		h.untilRequested(RECOMMENDATIONS, PersonalRecommendations.MAX_ATTEMPTS);
		pumpUntilQuiet();
		int timers = h.scheduler.tasks.size();
		h.settle();
		assertEquals(PersonalRecommendations.MAX_ATTEMPTS, h.server.requests(RECOMMENDATIONS).size());
		assertEquals("no timer after the last attempt", timers, h.scheduler.tasks.size());
	}

	@Test
	public void aNewPollSupersedesAPendingRetry() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilNotice(1);

		feed.poll(new LiveContext(6_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(1);
		fireRetry();
		h.settle();

		assertEquals("the superseded retry sends nothing", 2, h.server.requests(RECOMMENDATIONS).size());
	}

	// --- refusals ---------------------------------------------------------

	@Test
	public void a403PausesTheSessionAndNothingPersonalGoesOutUntilItResumes() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(403, String.format(ERROR_JSON, "insufficient_scope")));

		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 1);
		untilPhase(Phase.PAUSED);

		assertTrue(applied.isEmpty());
		assertEquals("no retry", 0, retryTimers());
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		feed.decide(decision("d1", 42));
		h.settle();
		assertEquals(1, h.server.requests(RECOMMENDATIONS).size());
		assertEquals(0, h.server.requests(DECISIONS).size());

		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));
		h.session.recheck();
		h.until(Phase.CONNECTED);
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(1);
	}

	@Test
	public void a401RenewsAndTheNextPollUsesTheSuccessor() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(401, String.format(ERROR_JSON, "invalid_token")));

		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 1);
		awaitUi(() -> h.refreshes.get() == 1 && h.last().phase() == Phase.CONNECTED);

		assertEquals(1, h.refreshes.get());
		assertTrue(applied.isEmpty());
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 2);
		assertEquals("Bearer bearer-2", h.server.requests(RECOMMENDATIONS).get(1).authorization);
	}

	// --- Decisions --------------------------------------------------------

	@Test
	public void aDecisionSendsTheOriginalIdsAndTheShownValuesAndRetriesWithTheSameId() throws Exception
	{
		h.server.script(DECISIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		h.server.script(DECISIONS, new Reply(200, ACK_JSON));
		DecisionSubmission decision = new DecisionSubmission("6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55", 42, 555,
			DecisionSubmission.ACCEPT, 4, 7, 12000, 2.5);

		feed.decide(decision);
		h.untilRequested(DECISIONS, 1);
		untilTimers(1);
		fireRetry();
		h.untilRequested(DECISIONS, 2);

		for (Seen seen : h.server.requests(DECISIONS))
		{
			assertEquals("Bearer bearer-1", seen.authorization);
			assertEquals(new JsonParser().parse("{\"decision_id\":\"6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55\","
				+ "\"recommendation_id\":42,\"item_id\":555,\"action\":\"accept\",\"buy\":4,\"sell\":7,"
				+ "\"qty\":12000,\"net_unit\":2.5}"), new JsonParser().parse(seen.body));
		}
		assertTrue(refusals.isEmpty());
	}

	@Test
	public void a409Or404IsSurfacedAndNeverRetriedAsANewDecision() throws Exception
	{
		h.server.script(DECISIONS, new Reply(409, String.format(ERROR_JSON, "decision_id_reused")));
		h.server.script(DECISIONS, new Reply(404, String.format(ERROR_JSON, "not_found")));

		feed.decide(decision("d-409", 42));
		untilRefused(1);
		feed.decide(decision("d-404", 41));
		untilRefused(2);

		assertEquals(TransportException.Kind.CONFLICT, refusals.get(0).kind());
		assertEquals(TransportException.Kind.NOT_FOUND, refusals.get(1).kind());
		assertEquals("one request each", 2, h.server.requests(DECISIONS).size());
		assertEquals(0, retryTimers());
	}

	@Test
	public void aDecision403PausesAndA401Renews() throws Exception
	{
		h.server.script(DECISIONS, new Reply(403, String.format(ERROR_JSON, "insufficient_scope")));
		feed.decide(decision("d1", 42));
		h.untilRequested(DECISIONS, 1);
		untilPhase(Phase.PAUSED);
		assertEquals(0, retryTimers());
		assertTrue(refusals.isEmpty());

		h.session.recheck();
		h.until(Phase.CONNECTED);
		h.server.script(DECISIONS, new Reply(401, String.format(ERROR_JSON, "invalid_token")));
		feed.decide(decision("d2", 42));
		awaitUi(() -> h.refreshes.get() == 1 && h.last().phase() == Phase.CONNECTED);
	}

	@Test
	public void aDecisionRejectedByExpiredAccessRetriesOnceWithTheSameIdAfterRenewal() throws Exception
	{
		h.server.script(DECISIONS, new Reply(401, String.format(ERROR_JSON, "invalid_token")));
		h.server.script(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("renewed", 42));
		awaitUi(() -> h.refreshes.get() == 1 && h.last().phase() == Phase.CONNECTED);
		feed.resumePending();
		h.untilRequested(DECISIONS, 2);
		List<Seen> sent = h.server.requests(DECISIONS);
		assertEquals(sent.get(0).body, sent.get(1).body);
		assertEquals("Bearer bearer-1", sent.get(0).authorization);
		assertEquals("Bearer bearer-2", sent.get(1).authorization);
		feed.resumePending();
		h.settle();
		assertEquals(2, h.server.requests(DECISIONS).size());
	}

	@Test
	public void aDecisionWhose401LandsAfterAnotherRequestRenewedIsSentUnderTheSuccessor() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply late = new Reply(401, String.format(ERROR_JSON, "invalid_token"));
		late.hold = hold;
		h.server.script(DECISIONS, late);
		h.server.script(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("late-401", 42));
		h.untilRequested(DECISIONS, 1);

		// Another request's 401 renews the bearer before the Decision's own 401 lands.
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		hold.countDown();
		h.untilRequested(DECISIONS, 2);

		List<Seen> sent = h.server.requests(DECISIONS);
		assertEquals("the same decision_id and body", sent.get(0).body, sent.get(1).body);
		assertEquals("Bearer bearer-1", sent.get(0).authorization);
		assertEquals("Bearer bearer-2", sent.get(1).authorization);
		assertEquals("the stale 401 renewed nothing", 1, h.refreshes.get());
		feed.resumePending();
		h.settle();
		assertEquals(2, h.server.requests(DECISIONS).size());
	}

	@Test
	public void aDecisionMadeWhileTheBearerRenewsWaitsForTheSuccessor() throws Exception
	{
		h.storage.held = true;
		h.session.reportUnauthorized(h.session.authorization());
		h.settle();
		assertTrue(h.last().toString(), h.last().renewing());
		assertNull(h.session.authorization());
		h.server.script(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("during-renewal", 42));
		h.settle();
		assertEquals("nothing goes out without a bearer", 0, h.server.requests(DECISIONS).size());

		h.storage.held = false;
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feed.resumePending();
		h.untilRequested(DECISIONS, 1);
		Seen sent = h.server.requests(DECISIONS).get(0);
		assertEquals("Bearer bearer-2", sent.authorization);
		assertTrue(sent.body.contains(decision("during-renewal", 42).decisionId()));
	}

	@Test
	public void aDecisionHeldForRenewalIsDroppedAfterATierChange() throws Exception
	{
		h.storage.held = true;
		h.session.reportUnauthorized(h.session.authorization());
		h.settle();
		feed.decide(decision("old-tier", 42));
		horizon = 60;
		h.storage.held = false;
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feed.resumePending();
		h.settle();
		assertEquals(0, h.server.requests(DECISIONS).size());
	}

	// --- generations and Account isolation --------------------------------

	@Test
	public void aReplyAfterATierOrSessionGenerationChangeIsDropped() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = new Reply(200, SET_JSON);
		held.hold = hold;
		h.server.script(RECOMMENDATIONS, held);
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 1);

		generation++;
		hold.countDown();
		pumpUntilQuiet();

		assertTrue("a reply for a restarted session is dropped", applied.isEmpty());

		CountDownLatch second = new CountDownLatch(1);
		Reply heldAgain = new Reply(200, SET_JSON);
		heldAgain.hold = second;
		h.server.script(RECOMMENDATIONS, heldAgain);
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 2);
		horizon = 480;
		second.countDown();
		pumpUntilQuiet();
		assertTrue("a reply priced under another tier is dropped", applied.isEmpty());
	}

	@Test
	public void aReplyAfterLiveStateOrAcceptedHistoryChangesIsDropped() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = new Reply(200, SET_JSON);
		held.hold = hold;
		h.server.script(RECOMMENDATIONS, held);
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 1);
		liveRevision++;
		hold.countDown();
		pumpUntilQuiet();
		assertTrue("the old personal context cannot replace current advice", applied.isEmpty());

		h.server.script(RECOMMENDATIONS, new Reply(200, EMPTY_SET_JSON));
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(1);
		assertEquals(43, applied.get(0).getRecommendationId());
	}

	@Test
	public void aSupersededPollsReplyIsDropped() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = new Reply(200, SET_JSON);
		held.hold = hold;
		h.server.script(RECOMMENDATIONS, held);
		h.server.script(RECOMMENDATIONS, new Reply(200, EMPTY_SET_JSON));
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 1);
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(1);

		hold.countDown();
		pumpUntilQuiet();

		assertEquals("only the newest poll applies", 1, applied.size());
		assertEquals(43, applied.get(0).getRecommendationId());
	}

	@Test
	public void oldPollRefusalsDoNotChangeANewerSuccessfulSession() throws Exception
	{
		for (int status : new int[] {401, 403})
		{
			CountDownLatch hold = new CountDownLatch(1);
			Reply old = new Reply(status, String.format(ERROR_JSON,
				status == 401 ? "invalid_token" : "insufficient_scope"));
			old.hold = hold;
			h.server.script(RECOMMENDATIONS, old);
			h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));
			feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
			h.untilRequested(RECOMMENDATIONS, status == 401 ? 1 : 3);
			feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
			untilApplied(status == 401 ? 1 : 2);
			hold.countDown();
			pumpUntilQuiet();
			assertEquals(Phase.CONNECTED, h.last().phase());
		}
	}

	@Test
	public void decisionRepliesFromAnOldTierAreIgnored() throws Exception
	{
		int[] statuses = {401, 403, 404, 409};
		for (int i = 0; i < statuses.length; i++)
		{
			int status = statuses[i];
			CountDownLatch hold = new CountDownLatch(1);
			String code = status == 401 ? "invalid_token" : status == 403 ? "insufficient_scope"
				: status == 404 ? "not_found" : "decision_id_reused";
			Reply old = new Reply(status, String.format(ERROR_JSON, code));
			old.hold = hold;
			h.server.script(DECISIONS, old);
			feed.decide(decision("old-tier-" + i, 42));
			h.untilRequested(DECISIONS, i + 1);
			horizon = horizon == 240 ? 480 : 240;
			generation++;
			hold.countDown();
			pumpUntilQuiet();
			assertEquals(Phase.CONNECTED, h.last().phase());
			assertTrue(refusals.isEmpty());
		}
	}

	@Test
	public void newPollWaitsBehindRateLimitAndUsesItsOwnKey() throws Exception
	{
		h.server.script(RECOMMENDATIONS, new Reply(429, String.format(ERROR_JSON, "rate_limited"))
			.header("Retry-After", "7"));
		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilTimers(1);
		feed.poll(new LiveContext(6_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.settle();
		assertEquals(1, h.server.requests(RECOMMENDATIONS).size());
		fireRetry();
		untilApplied(1);
		List<Seen> sent = h.server.requests(RECOMMENDATIONS);
		assertEquals(2, sent.size());
		assertNotEquals(key(sent.get(0)), key(sent.get(1)));
		assertEquals(5_000, gold(sent.get(0)));
		assertEquals("the replacement asks with the new budget", 6_000, gold(sent.get(1)));
	}

	@Test
	public void newDecisionWaitsBehindDecisionRateLimit() throws Exception
	{
		h.server.script(DECISIONS, new Reply(429, String.format(ERROR_JSON, "rate_limited"))
			.header("Retry-After", "7"));
		h.server.byDefault(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("limited", 42));
		untilTimers(1);
		assertSubmissions("the original", bodies(h.server.requests(DECISIONS)), decisionJson("limited", 42));
		feed.decide(decision("new", 41));
		h.settle();
		assertEquals("the new arrival waits at the point of sending", 1, dispatched.size());
		fireRetry();
		h.untilRequested(DECISIONS, 3);
		pumpUntilQuiet();
		assertEquals(3, dispatched.size());
		List<Seen> sent = h.server.requests(DECISIONS);
		assertSubmissions("after the cooldown", bodies(sent.subList(1, sent.size())),
			decisionJson("limited", 42), decisionJson("new", 41));
	}

	@Test
	public void overlappingDecisionRateLimitsWaitForBothRetryAfterDelays() throws Exception
	{
		CountDownLatch longReply = new CountDownLatch(1);
		CountDownLatch shortReply = new CountDownLatch(1);
		Reply first = new Reply(429, String.format(ERROR_JSON, "rate_limited"))
			.header("Retry-After", "30");
		first.hold = longReply;
		Reply second = new Reply(429, String.format(ERROR_JSON, "rate_limited"))
			.header("Retry-After", "3");
		second.hold = shortReply;
		h.server.script(DECISIONS, first);
		h.server.script(DECISIONS, second);
		h.server.byDefault(DECISIONS, new Reply(200, ACK_JSON));

		feed.decide(decision("long-delay", 42));
		h.untilRequested(DECISIONS, 1);
		feed.decide(decision("short-delay", 41));
		h.untilRequested(DECISIONS, 2);
		List<String> originals = bodies(h.server.requests(DECISIONS));
		assertSubmissions("the originals", originals, decisionJson("long-delay", 42), decisionJson("short-delay", 41));
		longReply.countDown();
		untilTimers(1);
		int longTimer = h.scheduler.tasks.size() - 1;
		shortReply.countDown();
		untilTimers(2);
		int shortTimer = h.scheduler.tasks.size() - 1;
		assertEquals(Duration.ofSeconds(30), h.scheduler.delays.get(longTimer));
		assertEquals(Duration.ofSeconds(3), h.scheduler.delays.get(shortTimer));
		assertEquals("both cooldowns remain active", 2, retryTimers());

		h.scheduler.forceFire(shortTimer);
		h.settle();
		assertEquals("the shorter Retry-After cannot release either Decision", 2, dispatched.size());
		h.scheduler.forceFire(longTimer);
		h.settle();
		assertEquals("the longer Retry-After releases both Decisions", 4, dispatched.size());
		h.untilRequested(DECISIONS, 4);
		pumpUntilQuiet();
		List<Seen> sent = h.server.requests(DECISIONS);
		assertSubmissions("the retries", bodies(sent.subList(2, sent.size())),
			originals.toArray(new String[0]));
	}

	@Test
	public void decisionRetryStopsAfterTierChange() throws Exception
	{
		h.server.script(DECISIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		feed.decide(decision("old-retry", 42));
		untilTimers(1);
		horizon = 480;
		generation++;
		fireRetry();
		assertEquals(1, h.server.requests(DECISIONS).size());
	}

	@Test
	public void aRateLimitedDecisionIsSentOnceUnderTheRenewedBearer() throws Exception
	{
		retryAcrossRenewal(new Reply(429, String.format(ERROR_JSON, "rate_limited")).header("Retry-After", "7"));
	}

	@Test
	public void aTransientDecisionRetryIsSentOnceUnderTheRenewedBearer() throws Exception
	{
		retryAcrossRenewal(new Reply(503, String.format(ERROR_JSON, "unavailable")));
	}

	@Test
	public void aDecisionRetryDueWhileTheBearerRenewsWaitsForTheSuccessor() throws Exception
	{
		h.server.script(DECISIONS, new Reply(429, String.format(ERROR_JSON, "rate_limited")).header("Retry-After", "7"));
		h.server.byDefault(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("retry-during-renewal", 42));
		untilTimers(1);
		int retry = h.scheduler.tasks.size() - 1;

		h.storage.held = true;
		h.session.reportUnauthorized(h.session.authorization());
		h.settle();
		assertTrue(h.last().toString(), h.last().renewing());
		h.scheduler.forceFire(retry);
		h.settle();
		assertEquals("nothing goes out without a bearer", 1, h.server.requests(DECISIONS).size());

		h.storage.held = false;
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		feed.resumePending();
		h.untilRequested(DECISIONS, 2);
		feed.resumePending();
		pumpUntilQuiet();
		List<Seen> sent = h.server.requests(DECISIONS);
		assertEquals("one successful send", 2, sent.size());
		assertEquals(sent.get(0).body, sent.get(1).body);
		assertEquals("Bearer bearer-2", sent.get(1).authorization);
	}

	@Test
	public void aDecisionMadeDuringRenewalUsesTheSuccessorWhenRenewalFinishesBeforeSend() throws Exception
	{
		h.storage.held = true;
		h.session.reportUnauthorized(h.session.authorization());
		h.settle();
		assertTrue(h.last().renewing());
		h.server.script(DECISIONS, new Reply(200, ACK_JSON));

		// The work executor can finish renewal after the Decision captured its
		// binding but before it finishes reading the recommendation context.
		nextGenerationRead = () -> {
			h.storage.held = false;
			try
			{
				h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
			}
			catch (InterruptedException e)
			{
				throw new AssertionError(e);
			}
		};
		feed.decide(decision("renewal-finishes-during-decide", 42));
		h.untilRequested(DECISIONS, 1);
		assertEquals("Bearer bearer-2", h.server.requests(DECISIONS).get(0).authorization);
		feed.resumePending();
		pumpUntilQuiet();
		assertEquals(1, h.server.requests(DECISIONS).size());
	}

	@Test
	public void aRetryRechecksTheBearerBindingAfterReadingTheQuestion() throws Exception
	{
		h.server.script(DECISIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		h.server.byDefault(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("switch-before-send", 42));
		untilTimers(1);

		// Reconnect between reading the session view and obtaining the bearer.
		// Keep the question deliberately unchanged so only the binding check
		// can prevent the old Decision from leaving under the new connection.
		nextGenerationRead = () -> {
			try
			{
				h.session.logout();
				h.until(Phase.RECONNECT_REQUIRED);
				h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
				h.connectAndApprove(Phase.DEVICE_CHANGED);
				h.session.acceptDeviceChange();
				h.until(view -> view.phase() == Phase.CONNECTED && "Op Beta".equals(view.accountName()));
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		};
		fireRetry();
		feed.resumePending();
		pumpUntilQuiet();
		assertEquals(1, h.server.requests(DECISIONS).size());
		feed.decide(decision("beta-choice", 42));
		h.untilRequested(DECISIONS, 2);
		assertEquals("Bearer bearer-2", h.server.requests(DECISIONS).get(1).authorization);
	}

	@Test
	public void aRetryWaitsForTheCharacterCheckAfterRenewal() throws Exception
	{
		h.server.script(DECISIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		h.server.byDefault(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("retry-check", 42));
		untilTimers(1);
		int retry = h.scheduler.tasks.size() - 1;

		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		characterAllowed.set(false);
		h.scheduler.forceFire(retry);
		feed.resumePending();
		pumpUntilQuiet();
		assertEquals(1, h.server.requests(DECISIONS).size());

		characterAllowed.set(true);
		feed.resumePending();
		h.untilRequested(DECISIONS, 2);
		feed.resumePending();
		pumpUntilQuiet();
		List<Seen> sent = h.server.requests(DECISIONS);
		assertEquals(2, sent.size());
		assertEquals(sent.get(0).body, sent.get(1).body);
		assertEquals("Bearer bearer-2", sent.get(1).authorization);
	}

	@Test
	public void aRateLimitedDecisionIsDroppedAfterTheBindingChanges() throws Exception
	{
		h.server.script(DECISIONS, new Reply(429, String.format(ERROR_JSON, "rate_limited")).header("Retry-After", "7"));
		h.server.byDefault(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("a-limited", 42));
		untilTimers(1);
		int retry = h.scheduler.tasks.size() - 1;

		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(view -> view.phase() == Phase.CONNECTED && "Op Beta".equals(view.accountName()));

		h.scheduler.forceFire(retry);
		feed.resumePending();
		pumpUntilQuiet();
		assertEquals("A's Decision is never sent under B's bearer", 1, h.server.requests(DECISIONS).size());
	}

	/**
	 * {@code first} fails the Decision under bearer-1; the same binding renews
	 * to bearer-2 before the retry is due, and the retry goes out once under it.
	 */
	private void retryAcrossRenewal(Reply first) throws Exception
	{
		h.server.script(DECISIONS, first);
		h.server.byDefault(DECISIONS, new Reply(200, ACK_JSON));
		feed.decide(decision("across-renewal", 42));
		untilTimers(1);
		int retry = h.scheduler.tasks.size() - 1;

		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		h.scheduler.forceFire(retry);
		h.untilRequested(DECISIONS, 2);
		feed.resumePending();
		pumpUntilQuiet();

		List<Seen> sent = h.server.requests(DECISIONS);
		assertEquals("one successful send after the failed one", 2, sent.size());
		assertEquals("the same decision_id and body", sent.get(0).body, sent.get(1).body);
		assertEquals("Bearer bearer-1", sent.get(0).authorization);
		assertEquals("Bearer bearer-2", sent.get(1).authorization);
		assertTrue(refusals.isEmpty());
	}

	@Test
	public void accountAsInFlightRepliesNeverReachAccountB() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = new Reply(200, SET_JSON);
		held.hold = hold;
		h.server.script(RECOMMENDATIONS, held);
		h.server.script(DECISIONS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		h.untilRequested(RECOMMENDATIONS, 1);
		feed.decide(decision("a-decision", 42));
		h.untilRequested(DECISIONS, 1);
		untilTimers(1);
		int aRetry = h.scheduler.tasks.size() - 1;

		// Account A logs out; Account B connects from the same RuneLite.
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(view -> view.phase() == Phase.CONNECTED && "Op Beta".equals(view.accountName()));

		hold.countDown();
		h.scheduler.forceFire(aRetry);
		pumpUntilQuiet();

		assertTrue("A's reply never applies under B", applied.isEmpty());
		assertEquals("A's Decision is never retried under B's bearer", 1, h.server.requests(DECISIONS).size());

		h.server.script(RECOMMENDATIONS, new Reply(200, SET_JSON));
		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		untilApplied(1);
		Seen seen = h.server.requests(RECOMMENDATIONS).get(1);
		assertEquals("B's own poll carries B's bearer", "Bearer bearer-2", seen.authorization);
	}

	@Test
	public void aPollWithoutAConnectedSessionSendsNothing() throws Exception
	{
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);

		feed.poll(new LiveContext(5_000, 2, Collections.emptyList(), liveRevision), Collections.emptyList());
		feed.decide(decision("d1", 42));
		h.settle();

		assertEquals(0, h.server.requests(RECOMMENDATIONS).size());
		assertEquals(0, h.server.requests(DECISIONS).size());
	}

	// --- the Plugin's refresh cadence ---------------------------------------

	/**
	 * The Plugin asks again at most once per game tick, and only when the
	 * active Offer snapshot changed: a partial fill changes neither the
	 * snapshot nor what advice says, so it sends nothing.
	 */
	@Test
	@SuppressWarnings("unchecked")
	public void offerTransitionsRefreshOncePerTickAndPartialFillsNever() throws Exception
	{
		AtomicInteger polls = new AtomicInteger();
		FlipApiClient counting = new FlipApiClient(null, new Gson())
		{
			@Override
			public void fetchRecommendations(PluginCredential credential, RecommendationPoll poll,
				RecommendationSetCallback callback)
			{
				// Counted, never answered: this test checks when a poll is sent.
				polls.incrementAndGet();
			}
		};
		QfaPlugin plugin = new QfaPlugin();
		OfferTracker tracker = new OfferTracker(null, null, GSON);
		tracker.configureAuthenticated(SessionHarness.pluginPath(temp.getRoot().toPath().resolve("cadence-evidence")));
		tracker.connected(h.origin(), "u-1", SessionHarness.DEVICE_A);
		tracker.characterLogin(SessionHarness.CHARACTER);
		setPluginField(plugin, "offerTracker", tracker);
		// A member login on account 1234, read and checked, with its coins.
		GameSession read = GameSession.initial().login().accountRead(1234L).membershipRead(14).goldRead().validate();
		Field gameSession = QfaPlugin.class.getDeclaredField("gameSession");
		gameSession.setAccessible(true);
		((AtomicReference<GameSession>) gameSession.get(plugin)).set(read.characterSettled(read.check(), true));
		counting.setDetectedCharacter(SessionHarness.CHARACTER);
		setPluginField(plugin, "apiClient", counting);
		setPluginField(plugin, "personal", new PersonalRecommendations(counting, h.session, Runnable::run,
			h.scheduler, new PersonalRecommendations.Context()
			{
				@Override public long generation() { return generation; }
				@Override public long liveRevision() { return liveRevision; }
				@Override public int horizonMinutes() { return horizon; }
			}, new PersonalRecommendations.Listener()
			{
				@Override public void onRecommendations(RecommendationSet set) { }
				@Override public void onUnavailable() { }
				@Override public void onDecisionRefused(DecisionSubmission decision, TransportException why) { }
			}));
		GrandExchangeOffer[] slots = new GrandExchangeOffer[8];
		Arrays.fill(slots, geOffer(GrandExchangeOfferState.EMPTY, 0, 0));
		setPluginField(plugin, "client", Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { Client.class }, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "getGrandExchangeOffers": return slots;
					case "getGameState": return GameState.LOGGED_IN;
					case "getAccountHash": return 1234L;
					case "getWorldType": return java.util.EnumSet.of(net.runelite.api.WorldType.MEMBERS);
					case "getVarpValue": return 14;
					default: return null;
				}
			}));
		Method settle = QfaPlugin.class.getDeclaredMethod("settleMembershipSignal");
		settle.setAccessible(true);
		settle.invoke(plugin);
		Method flush = QfaPlugin.class.getDeclaredMethod("flushAdviceRefresh");
		flush.setAccessible(true);
		Runnable tick = () -> {
			try
			{
				flush.invoke(plugin);
				SwingUtilities.invokeAndWait(() -> { });
			}
			catch (Exception e)
			{
				throw new AssertionError(e);
			}
		};
		BiConsumer<Integer, GrandExchangeOffer> deliver = (slot, offer) -> {
			slots[slot] = offer;
			GrandExchangeOfferChanged event = new GrandExchangeOfferChanged();
			event.setSlot(slot);
			event.setOffer(offer);
			plugin.onGrandExchangeOfferChanged(event);
		};

		// The first complete read sends the poll that was waiting for it.
		deliver.accept(1, geOffer(GrandExchangeOfferState.EMPTY, 0, 0));
		tick.run();
		assertEquals(1, polls.get());

		// Placing a buy changes the snapshot: one refresh on the next tick.
		deliver.accept(0, geOffer(GrandExchangeOfferState.BUYING, 554, 0));
		tick.run();
		tick.run();
		assertEquals(2, polls.get());

		// Partial fills leave the snapshot as it was and send nothing.
		deliver.accept(0, geOffer(GrandExchangeOfferState.BUYING, 554, 3));
		deliver.accept(0, geOffer(GrandExchangeOfferState.BUYING, 554, 7));
		tick.run();
		assertEquals(2, polls.get());

		// Finishing and collecting in one tick are a single refresh.
		deliver.accept(0, geOffer(GrandExchangeOfferState.BOUGHT, 554, 10));
		deliver.accept(0, geOffer(GrandExchangeOfferState.EMPTY, 0, 0));
		tick.run();
		assertEquals(3, polls.get());
	}

	// --- helpers -----------------------------------------------------------

	private static DecisionSubmission decision(String label, long recommendationId)
	{
		return new DecisionSubmission(UUID.nameUUIDFromBytes(label.getBytes()).toString(), recommendationId, 555,
			DecisionSubmission.SKIP, 4, 7, 100, 2.5);
	}

	/** The body {@link #decision} must send, written out independently of the transport's serializer. */
	private static String decisionJson(String label, long recommendationId)
	{
		return "{\"decision_id\":\"" + UUID.nameUUIDFromBytes(label.getBytes()) + "\",\"recommendation_id\":"
			+ recommendationId + ",\"item_id\":555,\"action\":\"skip\",\"buy\":4,\"sell\":7,\"qty\":100,"
			+ "\"net_unit\":2.5}";
	}

	private static List<String> bodies(List<Seen> seen)
	{
		List<String> bodies = new ArrayList<>();
		for (Seen request : seen)
		{
			bodies.add(request.body);
		}
		return bodies;
	}

	/**
	 * {@code sent} holds exactly the {@code expected} bodies in any order: each
	 * matched once, so a duplicate, a substitute or an extra fails as surely as
	 * a missing one.
	 */
	private static void assertSubmissions(String what, List<String> sent, String... expected)
	{
		List<JsonElement> unmatched = new ArrayList<>();
		for (String body : expected)
		{
			unmatched.add(new JsonParser().parse(body));
		}
		for (String body : sent)
		{
			if (!unmatched.remove(new JsonParser().parse(body)))
			{
				throw new AssertionError(what + ": unexpected or repeated submission " + body
					+ "; still expected " + unmatched);
			}
		}
		assertTrue(what + ": never sent " + unmatched, unmatched.isEmpty());
	}

	private static long gold(Seen seen)
	{
		return new JsonParser().parse(seen.body).getAsJsonObject().get("gold").getAsLong();
	}

	private static String key(Seen seen)
	{
		return seen.idempotencyKey;
	}

	/** The scheduler's task count once the feed existed; every task from here on is the session's or the feed's. */
	private int baseline;

	/** Feed timers not called off. Only meaningful while the session schedules none of its own. */
	private int retryTimers()
	{
		int live = 0;
		for (int i = baseline; i < h.scheduler.tasks.size(); i++)
		{
			if (!h.scheduler.cancelled.get(i))
			{
				live++;
			}
		}
		return live;
	}

	/** Waits (running every hop) until {@code count} timers exist beyond the baseline. */
	private void untilTimers(int count) throws InterruptedException
	{
		awaitUi(() -> h.scheduler.tasks.size() - baseline >= count);
	}

	private Duration lastDelay()
	{
		return h.scheduler.delays.get(h.scheduler.delays.size() - 1);
	}

	/** Fires the most recent timer, as its delay passing would. */
	private void fireRetry()
	{
		h.scheduler.fireLast();
		h.settle();
	}

	private void untilApplied(int count) throws InterruptedException
	{
		awaitUi(() -> applied.size() >= count);
	}

	private void untilNotice(int count) throws InterruptedException
	{
		awaitUi(() -> notices.size() >= count);
	}

	private void untilPhase(Phase phase) throws InterruptedException
	{
		awaitUi(() -> !h.views.isEmpty() && h.last().phase() == phase);
	}

	private void untilRefused(int count) throws InterruptedException
	{
		awaitUi(() -> refusals.size() >= count);
	}

	/** Runs hops as they arrive until {@code done}. */
	private void awaitUi(BooleanSupplier done) throws InterruptedException
	{
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		h.settle();
		while (!done.getAsBoolean())
		{
			if (System.nanoTime() > giveUp)
			{
				throw new AssertionError("condition never held; applied=" + applied.size()
					+ " notices=" + notices.size() + " refusals=" + refusals.size());
			}
			h.work.runNext(Duration.ofMillis(10));
			h.ui.runNext(Duration.ofMillis(10));
			h.settle();
		}
	}

	/** Lets late replies land: runs hops until none arrives for a short while. */
	private void pumpUntilQuiet() throws InterruptedException
	{
		h.settle();
		int idle = 0;
		while (idle < 10)
		{
			boolean ran = h.work.runNext(Duration.ofMillis(20)) | h.ui.runNext(Duration.ofMillis(20));
			h.settle();
			idle = ran ? 0 : idle + 1;
		}
	}

	private static GrandExchangeOffer geOffer(GrandExchangeOfferState state, int itemId, int sold)
	{
		return (GrandExchangeOffer) Proxy.newProxyInstance(PersonalRecommendationsTest.class.getClassLoader(),
			new Class<?>[] { GrandExchangeOffer.class }, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "getState": return state;
					case "getItemId": return itemId;
					case "getQuantitySold": return sold;
					case "getTotalQuantity": return 10;
					case "getPrice": return 100L;
					case "getSpent": return 0L;
					default: return null;
				}
			});
	}

	private static void setPluginField(QfaPlugin plugin, String name, Object value) throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField(name);
		field.setAccessible(true);
		field.set(plugin, value);
	}
}
