package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.AdviceMode;
import com.qualityflippingalgorithm.LiveContext;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.TradingLog;
import com.qualityflippingalgorithm.api.ActiveOffer;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.RecommendationRequest;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.lang.reflect.Field;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import java.util.function.BooleanSupplier;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * The Account's Quotes over the Plugin session, end to end through
 * {@link SessionHarness}: the real session, real OkHttp calls to a scripted
 * loopback server, and a clock and executors under the test's hand. Nothing
 * sleeps; a held reply is how a request is kept in flight, and moving the
 * clock is how the 60 seconds, the Retry-After and the refill pass.
 */
public class PersonalQuotesTest
{
	private static final int HORIZON = 240;
	private static final long GOLD = 1_000_000;
	private static final int SLOTS = 3;
	private static final String ERROR_JSON = "{\"detail\":\"no\",\"code\":\"%s\"}";

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private PersonalQuotes quotes;
	private final AtomicInteger changed = new AtomicInteger();
	private final AtomicInteger unavailable = new AtomicInteger();
	private final AtomicInteger available = new AtomicInteger();
	private final AtomicInteger exhausted = new AtomicInteger();
	private final AtomicInteger inactive = new AtomicInteger();
	private volatile Long resetAt;
	/** The plugin's advice mode, changed as the plugin changes it from each accepted answer. */
	private volatile AdviceMode mode = AdviceMode.initial();
	/** The access revisions Quotes and the plugin's other answers share. */
	private final AtomicLong revisions = new AtomicLong();
	private final AtomicLong contextGeneration = new AtomicLong();

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		quotes = new PersonalQuotes(h.detectedApi(), h.session, h.ui, h.clock, h.scheduler,
			new PersonalQuotes.Listener()
			{
				@Override
				public void onChanged()
				{
					changed.incrementAndGet();
				}

				@Override
				public void onUnavailable()
				{
					unavailable.incrementAndGet();
				}

				@Override
				public void onAvailable()
				{
					available.incrementAndGet();
				}

				@Override
				public void onInactive(CharacterDetection.Character character)
				{
					inactive.incrementAndGet();
				}

				@Override
				public void onAnswer(PersonalQuote quote, long revision)
				{
					if (!mode.accepts(revision))
					{
						return;
					}
					AdviceMode before = mode;
					mode = before.quoted(revision, quote);
					if (mode.kind() == AdviceMode.Kind.SELL_ONLY && before.kind() != AdviceMode.Kind.SELL_ONLY)
					{
						resetAt = mode.resetAtMs();
						exhausted.incrementAndGet();
					}
				}
			}, revisions::incrementAndGet, () -> mode, contextGeneration::get);
	}

	@After
	public void tearDown()
	{
		h.close();
	}

	// --- the exact request ------------------------------------------------

	@Test
	public void aQuoteCarriesTheBearerAndTheLiveContextAndNeverAnOwner() throws Exception
	{
		script(555, 200);

		assertNull("nothing known yet", quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(555), 1);
		untilChanged(1);

		Seen seen = h.server.requests(path(555)).get(0);
		assertEquals("GET", seen.method);
		assertEquals("Bearer bearer-1", seen.authorization);
		assertNull(seen.cookie);
		assertEquals("horizon=240&gold=1000000&slots=3&active_offers=%5B%5D&membership=member&f2p_world=false", seen.query);
		assertFalse(seen.path + "?" + seen.query, (seen.path + seen.query).contains("user"));
		assertFalse(seen.path + "?" + seen.query, (seen.path + seen.query).contains("owner"));
		ItemQuote quote = quotes.get(555, HORIZON, live(GOLD, SLOTS));
		assertNotNull(quote);
		assertEquals(555, quote.getItemId());
		assertEquals(Integer.valueOf(4), quote.getBuy());
		assertEquals(Integer.valueOf(7), quote.getSell());
	}

	@Test
	public void noQuoteGoesOutWithoutAConnectedAccount() throws Exception
	{
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);

		assertNull(quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		h.settle();

		assertEquals(0, h.server.requests(path(555)).size());
	}

	@Test
	public void changedOffersOrAcceptedHistoryDropOldQuotesAndInflightReplies() throws Exception
	{
		Reply held = reply(555, 200);
		held.hold = new CountDownLatch(1);
		h.server.script(path(555), held);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);
		script(555, 200);
		List<ActiveOffer> active = List.of(new ActiveOffer(0, 555, false));
		assertNull(quotes.get(555, HORIZON, new LiveContext(GOLD, SLOTS, active, 0)));
		h.untilRequested(path(555), 2);
		untilChanged(1);
		held.hold.countDown();
		h.settle();
		assertEquals("old live state cannot overwrite the new Quote", 1, changed.get());
		script(555, 200);
		assertNull("accepted fills invalidate unchanged gold and Slots", quotes.get(555, HORIZON, new LiveContext(GOLD, SLOTS, active, 1)));
		h.untilRequested(path(555), 3);
		untilChanged(2);
	}

	@Test
	public void aQueuedQuoteAnswerCannotExhaustAdviceAfterContextRetires() throws Exception
	{
		h.server.script(path(555), new Reply(200, exhaustedQuoteJson(555)));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		Runnable answer = h.ui.queue.poll(20, TimeUnit.SECONDS);
		assertNotNull("the transport completed and queued its answer", answer);
		contextGeneration.incrementAndGet();
		answer.run();
		quotes.reset();
		pumpUntilQuiet();
		assertEquals("the retired context cannot exhaust advice", AdviceMode.Kind.BUY, mode.kind());

		h.server.script(path(555), new Reply(200, exhaustedQuoteJson(555)));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		awaitUi(() -> mode.kind() == AdviceMode.Kind.SELL_ONLY);
	}

	@Test
	public void aNewGoldBalanceRetiresAQueuedQuoteWithoutAnExplicitReset() throws Exception
	{
		h.server.script(path(555), new Reply(200, exhaustedQuoteJson(555)));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		Runnable answer = h.ui.queue.poll(20, TimeUnit.SECONDS);
		assertNotNull("the old Quote has reached the Sidebar queue", answer);

		h.server.script(path(556), new Reply(200, exhaustedQuoteJson(556)));
		quotes.get(556, HORIZON, live(300L, SLOTS));
		answer.run();
		assertEquals("the earlier balance cannot change the visible plan", AdviceMode.Kind.BUY, mode.kind());
		awaitUi(() -> mode.kind() == AdviceMode.Kind.SELL_ONLY);
		assertEquals("only the current sale belongs on screen", 1, mode.guidance().size());
	}

	@Test
	public void changingTierBeforeDeliveryRetiresTheQueuedQuoteEvenInTheSameGame() throws Exception
	{
		h.server.script(path(555), new Reply(200, exhaustedQuoteJson(555)));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		Runnable answer = h.ui.queue.poll(20, TimeUnit.SECONDS);
		assertNotNull("the Quote has reached the Sidebar queue", answer);
		quotes.reset();
		answer.run();
		assertEquals("the previous tier cannot exhaust the new tier", AdviceMode.Kind.BUY, mode.kind());
	}

	@Test
	public void logoutBetweenQuoteReceiptAndSidebarDeliveryRetiresTheAnswer() throws Exception
	{
		h.server.script(path(555), new Reply(200, exhaustedQuoteJson(555)));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		Runnable answer = h.ui.queue.poll(20, TimeUnit.SECONDS);
		assertNotNull("the Quote has reached the Sidebar queue", answer);

		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		answer.run();
		assertEquals("the retired binding cannot switch the Sidebar to sell only", AdviceMode.Kind.BUY, mode.kind());
	}

	@Test
	public void aQueuedInactiveRefusalCannotDeactivateTheRetiredContext() throws Exception
	{
		String refusal;
		try (InputStream fixture = getClass().getResourceAsStream("/contract/character-inactive-response.json"))
		{
			refusal = new String(fixture.readAllBytes(), StandardCharsets.UTF_8);
		}
		h.server.script(path(555), new Reply(403, refusal));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		Runnable answer = h.ui.queue.poll(20, TimeUnit.SECONDS);
		assertNotNull("the transport completed and queued its refusal", answer);
		contextGeneration.incrementAndGet();
		answer.run();
		quotes.reset();
		pumpUntilQuiet();
		assertEquals("the retired context cannot apply inactive access", 0, inactive.get());

		h.server.script(path(555), new Reply(403, refusal));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		awaitUi(() -> inactive.get() == 1);
	}

	// --- Free allowance exhaustion -------------------------------------------

	@Test
	public void anExhaustedQuoteDropsHeldAndInFlightBuyPlans() throws Exception
	{
		script(556, 200);
		fetch(556, 1);
		Reply late = reply(557, 200);
		late.hold = new CountDownLatch(1);
		h.server.script(path(557), late);
		quotes.get(557, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(557), 1);
		h.server.script(path(555), new Reply(200, exhaustedQuoteJson(555)));

		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		awaitUi(() -> exhausted.get() == 1);
		ItemQuote sellOnly = quotes.get(555, HORIZON, live(GOLD, SLOTS));
		assertNotNull("the exhausted answer itself is kept", sellOnly);
		assertFalse("it is no buy plan", sellOnly.hasQuote());
		assertNull("exhausted advice has no fresh buy price", sellOnly.getInstaBuy());
		assertEquals(Integer.valueOf(7), sellOnly.getSell());
		assertEquals(Long.valueOf(1_787_359_402_000L), resetAt);
		h.server.script(path(556), new Reply(200, exhaustedQuoteJson(556)));
		h.server.script(path(557), new Reply(200, exhaustedQuoteJson(557)));
		assertNull("the earlier buy plan is gone", quotes.get(556, HORIZON, live(GOLD, SLOTS)));
		assertNull(quotes.get(557, HORIZON, live(GOLD, SLOTS)));
		late.hold.countDown();
		pumpUntilQuiet();

		ItemQuote after = quotes.get(557, HORIZON, live(GOLD, SLOTS));
		assertNotNull(after);
		assertFalse("the late buy plan never landed; only an answer asked after exhaustion applies", after.hasQuote());
		assertFalse(quotes.get(556, HORIZON, live(GOLD, SLOTS)).hasQuote());
		assertEquals("one transition, one notice", 1, exhausted.get());
	}

	@Test
	public void exhaustingFromARecommendationDropsQuotesAskedBefore() throws Exception
	{
		script(556, 200);
		fetch(556, 1);
		Reply late = reply(557, 200);
		late.hold = new CountDownLatch(1);
		h.server.script(path(557), late);
		quotes.get(557, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(557), 1);

		mode = mode.exhausted(revisions.incrementAndGet(), List.of(), null);
		h.server.script(path(556), new Reply(200, exhaustedQuoteJson(556)));
		h.server.script(path(557), new Reply(200, exhaustedQuoteJson(557)));
		assertNull(quotes.get(556, HORIZON, live(GOLD, SLOTS)));
		assertNull("the held reply is dropped and asked again", quotes.get(557, HORIZON, live(GOLD, SLOTS)));
		late.hold.countDown();
		pumpUntilQuiet();

		ItemQuote after = quotes.get(557, HORIZON, live(GOLD, SLOTS));
		assertNotNull(after);
		assertFalse("only answers asked after exhaustion apply", after.hasQuote());
		assertEquals("a known exhaustion is not announced again", 0, exhausted.get());
	}

	@Test
	public void aRecoveringQuoteServesOnceAcceptedAndAnOlderOneCannotReopenBuyPlans() throws Exception
	{
		h.server.script(path(555), new Reply(200, exhaustedQuoteJson(555)));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		awaitUi(() -> exhausted.get() == 1);
		Reply older = reply(557, 200);
		older.hold = new CountDownLatch(1);
		h.server.script(path(557), older);
		quotes.get(557, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(557), 1);
		// A newer exhausted Recommendation applies while the buy plan is in flight.
		mode = mode.exhausted(revisions.incrementAndGet(), List.of(), null);

		older.hold.countDown();
		pumpUntilQuiet();
		assertEquals("the older answer changed nothing", AdviceMode.Kind.SELL_ONLY, mode.kind());
		h.server.script(path(557), new Reply(200, exhaustedQuoteJson(557)));
		assertNull("an older buy plan never serves while sell-only", quotes.get(557, HORIZON, live(GOLD, SLOTS)));
		pumpUntilQuiet();
		assertEquals("it is asked again", 2, h.server.requests(path(557)).size());
		assertFalse(quotes.get(557, HORIZON, live(GOLD, SLOTS)).hasQuote());

		script(556, 200);
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		awaitUi(() -> mode.kind() == AdviceMode.Kind.BUY);
		pumpUntilQuiet();
		assertTrue("the recovering Quote serves once accepted", quotes.get(556, HORIZON, live(GOLD, SLOTS)).hasQuote());
		script(555, 200);
		assertNull("a sell-only answer from before recovery no longer serves", quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		pumpUntilQuiet();
		assertTrue(quotes.get(555, HORIZON, live(GOLD, SLOTS)).hasQuote());
	}

	// --- the 60-second cache ----------------------------------------------

	@Test
	public void aCacheHitMakesNoCallUntilSixtySecondsHavePassed() throws Exception
	{
		script(555, 200);
		script(555, 200);
		fetch(555, 1);

		h.clock.now += 59_999;
		ItemQuote hit = quotes.get(555, HORIZON, live(GOLD, SLOTS));
		assertNotNull(hit);
		h.settle();
		assertEquals("a hit inside 60 seconds is silent", 1, h.server.requests(path(555)).size());

		h.clock.now += 1;
		assertSame("the last good Quote shows while it refreshes", hit, quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(555), 2);
		untilChanged(2);
		assertEquals("a Quote is refetched once 60 seconds are over", 2, h.server.requests(path(555)).size());
	}

	@Test
	public void aDifferentHorizonGoldOrSlotsIsAnotherQuote() throws Exception
	{
		for (int i = 0; i < 4; i++)
		{
			script(555, 200);
		}
		fetch(555, 1);

		quotes.get(555, HORIZON, live(GOLD + 1, SLOTS));
		untilChanged(2);
		quotes.get(555, HORIZON, live(GOLD + 1, SLOTS - 1));
		untilChanged(3);
		quotes.get(555, 60, live(GOLD + 1, SLOTS - 1));
		h.untilRequested(path(555), 4);
		untilChanged(4);

		List<String> queries = new ArrayList<>();
		for (Seen seen : h.server.requests(path(555)))
		{
			queries.add(seen.query);
		}
		assertTrue(queries.toString(), queries.contains("horizon=240&gold=1000001&slots=3&active_offers=%5B%5D&membership=member&f2p_world=false"));
		assertTrue(queries.toString(), queries.contains("horizon=240&gold=1000001&slots=2&active_offers=%5B%5D&membership=member&f2p_world=false"));
		assertTrue(queries.toString(), queries.contains("horizon=60&gold=1000001&slots=2&active_offers=%5B%5D&membership=member&f2p_world=false"));
	}

	// --- coalescing and concurrency ----------------------------------------

	@Test
	public void identicalRequestsInFlightAreOneCall() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = reply(555, 200);
		held.hold = hold;
		h.server.script(path(555), held);

		for (int caller = 0; caller < 6; caller++)
		{
			quotes.get(555, HORIZON, live(GOLD, SLOTS));
		}
		h.untilRequested(path(555), 1);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.settle();
		assertEquals("callers share the one call", 1, h.server.requests(path(555)).size());

		hold.countDown();
		untilChanged(1);
		assertNotNull(quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		assertEquals(1, h.server.requests(path(555)).size());
		assertEquals("one reply, one redraw", 1, changed.get());
	}

	@Test
	public void aColdEightSlotOverviewFetchesEightDistinctQuotesConcurrently() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		for (int item = 1; item <= 8; item++)
		{
			Reply held = reply(item, 200);
			held.hold = hold;
			h.server.script(path(item), held);
		}

		for (int item = 1; item <= 8; item++)
		{
			assertNull(quotes.get(item, HORIZON, live(GOLD, SLOTS)));
		}
		for (int item = 1; item <= 8; item++)
		{
			h.untilRequested(path(item), 1);
		}
		assertEquals("all eight are out before any answers", 0, changed.get());

		hold.countDown();
		untilChanged(8);
		for (int item = 1; item <= 8; item++)
		{
			assertNotNull(quotes.get(item, HORIZON, live(GOLD, SLOTS)));
			assertEquals(1, h.server.requests(path(item)).size());
		}
	}

	@Test
	public void aShownViewRefreshesAtMostOncePerMinute() throws Exception
	{
		for (int i = 0; i < 4; i++)
		{
			script(555, 200);
		}

		// A view redrawn every 12 seconds for three minutes asks for its Quote each time.
		int polls = 0;
		for (int second = 0; second < 180; second += 12)
		{
			int before = h.server.requests(path(555)).size();
			quotes.get(555, HORIZON, live(GOLD, SLOTS));
			polls++;
			if (second % 60 == 0)
			{
				h.untilRequested(path(555), before + 1);
				untilChanged(before + 1);
			}
			h.clock.now += 12_000;
		}

		assertEquals("seconds 0, 60 and 120 only", 3, h.server.requests(path(555)).size());
	}

	// --- the quota ---------------------------------------------------------

	@Test
	public void aChangingLiveContextStaysInsideTheBurstAndTheRefill() throws Exception
	{
		for (int i = 0; i < 12; i++)
		{
			script(555, 200);
		}
		for (int gold = 0; gold < 12; gold++)
		{
			quotes.get(555, HORIZON, live(1_000 + gold, SLOTS));
			if (gold < PersonalQuotes.BURST) untilChanged(gold + 1);
		}
		h.untilRequested(path(555), PersonalQuotes.BURST);
		untilChanged(PersonalQuotes.BURST);
		h.settle();
		assertEquals("only the burst goes out", PersonalQuotes.BURST, h.server.requests(path(555)).size());

		h.clock.now += PersonalQuotes.REFILL_MS - 1;
		quotes.get(555, HORIZON, live(5_000, SLOTS));
		h.settle();
		assertEquals(PersonalQuotes.BURST, h.server.requests(path(555)).size());

		h.clock.now += 1;
		quotes.get(555, HORIZON, live(5_000, SLOTS));
		h.untilRequested(path(555), PersonalQuotes.BURST + 1);
		assertEquals("one token came back", PersonalQuotes.BURST + 1, h.server.requests(path(555)).size());
	}

	@Test
	public void aQuoteTheBucketHoldsBackRedrawsOnceATokenIsBack() throws Exception
	{
		for (int i = 0; i < PersonalQuotes.BURST; i++)
		{
			script(555, 200);
			quotes.get(555, HORIZON, live(GOLD + i, SLOTS));
			untilChanged(i + 1);
		}
		int timers = h.scheduler.tasks.size();
		script(556, 200);

		for (int redraw = 0; redraw < 3; redraw++)
		{
			assertNull(quotes.get(556, HORIZON, live(GOLD, SLOTS)));
		}
		h.settle();
		assertEquals("the bucket is empty", 0, h.server.requests(path(556)).size());
		assertEquals("one wake-up however often the view asks", timers + 1, h.scheduler.tasks.size());
		assertEquals(Duration.ofMillis(PersonalQuotes.REFILL_MS), h.scheduler.delays.get(timers));

		int before = changed.get();
		h.clock.now += PersonalQuotes.REFILL_MS;
		h.scheduler.fireLast();
		untilChanged(before + 1);
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);
	}

	@Test
	public void aQuoteA429HoldsBackRedrawsWhenRetryAfterEnds() throws Exception
	{
		h.server.script(path(555), reply(555, 429).header("Retry-After", "30"));
		script(555, 200);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);
		untilChanged(1);
		int timers = h.scheduler.tasks.size();

		assertNull("the redraw the 429 asked for is still held", quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		assertNull("held back, not failed", quotes.failure(555, HORIZON));
		assertEquals(Duration.ofSeconds(30), h.scheduler.delays.get(timers));

		h.clock.now += 30_000;
		h.scheduler.fireLast();
		untilChanged(2);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 2);
	}

	@Test
	public void aLateRateLimitStillHoldsTheRenewedAccountsQuote() throws Exception
	{
		Reply limit = reply(555, 429).header("Retry-After", "60");
		limit.hold = new CountDownLatch(1);
		h.server.script(path(555), limit);
		script(555, 200);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);
		h.session.reportUnauthorized(h.session.authorization());
		awaitUi(() -> h.refreshes.get() == 1 && h.last().phase() == Phase.CONNECTED);
		limit.hold.countDown();
		untilChanged(1);

		int timers = h.scheduler.tasks.size();
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		assertEquals("the renewed Account must observe the deadline", timers + 1, h.scheduler.tasks.size());
		assertEquals(Duration.ofSeconds(60), h.scheduler.delays.get(timers));
		h.clock.now += 60_000;
		h.scheduler.fireLast();
		untilChanged(2);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 2);
		assertEquals("Bearer bearer-2", h.server.requests(path(555)).get(1).authorization);
	}

	@Test
	public void a429SuppressesEveryItemForRetryAfter() throws Exception
	{
		h.server.script(path(555), reply(555, 429).header("Retry-After", "30"));
		script(555, 200);
		script(556, 200);
		script(557, 200);

		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);
		untilChanged(1);
		assertEquals("a rate limit is not an outage", 0, unavailable.get());

		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.settle();
		h.clock.now += 29_999;
		quotes.get(557, HORIZON, live(GOLD, SLOTS));
		h.settle();
		assertEquals("another item is held back too", 0, h.server.requests(path(556)).size());
		assertEquals(0, h.server.requests(path(557)).size());
		assertEquals("so is a retry of the same item", 1, h.server.requests(path(555)).size());

		h.clock.now += 1;
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 2);
	}

	@Test
	public void a429WithoutRetryAfterStillBacksOff() throws Exception
	{
		h.server.script(path(555), reply(555, 429));
		script(556, 200);

		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);
		untilChanged(1);

		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.settle();
		assertEquals(0, h.server.requests(path(556)).size());
		h.clock.now += 60_000;
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);
	}

	@Test
	public void aLongRetryAfterIsNotCappedAtFiveMinutes() throws Exception
	{
		h.server.script(path(555), reply(555, 429).header("Retry-After", "600"));
		script(556, 200);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		untilChanged(1);
		h.clock.now += 599_999;
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.settle();
		assertEquals(0, h.server.requests(path(556)).size());
		h.clock.now++;
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);
	}

	@Test
	public void aDeviceChangeKeepsItsAccountsQuota() throws Exception
	{
		script(554, 200);
		fetch(554, 1);
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = reply(557, 200);
		held.hold = hold;
		h.server.script(path(557), held);
		quotes.get(557, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(557), 1);
		h.server.script(path(555), reply(555, 429).header("Retry-After", "600"));
		script(556, 200);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		untilChanged(2);
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op", "active", DEVICE_B)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(Phase.CONNECTED);
		assertNull("the old device's cached Quote is gone", quotes.get(554, HORIZON, live(GOLD, SLOTS)));
		hold.countDown();
		pumpUntilQuiet();
		assertNull("the old device's held reply was dropped", quotes.get(557, HORIZON, live(GOLD, SLOTS)));
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.settle();
		assertEquals("the device changed, but the Account's 429 still applies", 0, h.server.requests(path(556)).size());
	}

	@Test
	public void aLateLimitStaysWithTheIssuingAccount() throws Exception
	{
		Reply limit = reply(555, 429).header("Retry-After", "300");
		limit.hold = new CountDownLatch(1);
		h.server.script(path(555), limit);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);

		switchAccount("u-2", "Op Beta", DEVICE_B);
		script(556, 200);
		fetch(556, 1);
		// The other Account has already used its own quota when A's 429 lands.
		limit.hold.countDown();
		awaitUi(() -> h.http.dispatcher().runningCallsCount() == 0);
		script(557, 200);
		fetch(557, 2);

		switchAccount("u-1", "Op", SessionHarness.DEVICE_A);
		int timers = h.scheduler.tasks.size();
		quotes.get(558, HORIZON, live(GOLD, SLOTS));
		assertEquals(timers + 1, h.scheduler.tasks.size());
		assertEquals(Duration.ofSeconds(300), h.scheduler.delays.get(timers));
		assertEquals(0, h.server.requests(path(558)).size());
	}

	private void switchAccount(String user, String label, String device) throws Exception
	{
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me(user, label, "active", device)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(Phase.CONNECTED);
	}

	@Test
	public void returningToAnAccountDoesNotRefillItsBucket() throws Exception
	{
		for (int i = 0; i < PersonalQuotes.BURST; i++)
		{
			script(555, 200);
			quotes.get(555, HORIZON, live(GOLD + i, SLOTS));
			untilChanged(i + 1);
		}
		h.untilRequested(path(555), PersonalQuotes.BURST);
		untilChanged(PersonalQuotes.BURST);
		switchAccount("u-2", "Op Beta", DEVICE_B);
		script(556, 200);
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);
		switchAccount("u-1", "Op", SessionHarness.DEVICE_A);
		script(557, 200);
		quotes.get(557, HORIZON, live(GOLD, SLOTS));
		h.settle();
		assertEquals("returning to A cannot restore A's spent burst", 0, h.server.requests(path(557)).size());
	}

	// --- failures ------------------------------------------------------------

	@Test
	public void a503KeepsTheLastGoodQuoteAndSaysOffline() throws Exception
	{
		script(555, 200);
		ItemQuote good = fetch(555, 1);
		h.server.script(path(555), reply(555, 503));
		h.clock.now += PersonalQuotes.TTL_MS;

		assertSame(good, quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(555), 2);
		awaitUi(() -> unavailable.get() == 1);

		assertSame("the card keeps its last good numbers", good, quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		assertNull("a good Quote is still shown", quotes.failure(555, HORIZON));
		h.settle();
		assertEquals("not asked again at once", 2, h.server.requests(path(555)).size());

		h.clock.now += PersonalQuotes.FAILURE_COOLDOWN_MS;
		script(555, 200);
		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 3);
		awaitUi(() -> available.get() == 2);
	}

	@Test
	public void expiredFailureCooldownsArePrunedAcrossChangingContexts() throws Exception
	{
		for (int i = 0; i < 15; i++)
		{
			h.server.script(path(555), reply(555, i % 2 == 0 ? 503 : 404));
			quotes.get(555, HORIZON, live(GOLD + i, SLOTS));
			untilChanged(i + 1);
			untilChanged(i + 1);
			h.clock.now += PersonalQuotes.TTL_MS;
		}
		CountDownLatch releaseFinalResponse = new CountDownLatch(1);
		Reply finalReply = reply(555, 404);
		finalReply.hold = releaseFinalResponse;
		h.server.script(path(555), finalReply);
		try
		{
			quotes.get(555, HORIZON, live(GOLD + 100, SLOTS));
			h.untilRequested(path(555), 16);
			Field field = PersonalQuotes.class.getDeclaredField("fetches");
			field.setAccessible(true);
			assertEquals("expired failure keys cannot accumulate beside the one in flight", 1,
				((Map<?, ?>) field.get(quotes)).size());
		}
		finally
		{
			releaseFinalResponse.countDown();
		}
	}

	@Test
	public void aFailureWithNothingGoodToShowIsReportedAsFailed() throws Exception
	{
		h.server.script(path(555), reply(555, 503));

		assertNull(quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(555), 1);
		awaitUi(() -> unavailable.get() == 1);

		assertEquals(PersonalQuotes.Failure.UNREACHABLE, quotes.failure(555, HORIZON));
		assertNull(quotes.get(555, HORIZON, live(GOLD, SLOTS)));
	}

	@Test
	public void anUnknownItemIsNotAskedAgainInsideTheCacheWindow() throws Exception
	{
		h.server.script(path(999), reply(999, 404));

		quotes.get(999, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(999), 1);
		untilChanged(1);
		assertEquals("a 404 is not an outage", 0, unavailable.get());
		assertEquals(PersonalQuotes.Failure.REFUSED, quotes.failure(999, HORIZON));

		h.clock.now += PersonalQuotes.TTL_MS - 1;
		quotes.get(999, HORIZON, live(GOLD, SLOTS));
		h.settle();
		assertEquals(1, h.server.requests(path(999)).size());
	}

	@Test
	public void refusedQuoteLogsTheCategoryWithoutTheServerEcho() throws Exception
	{
		h.server.script(path(835219), new Reply(404, "{\"code\":\"item_835219\",\"detail\":\"gold 725194638\"}"));
		try (TradingLog log = new TradingLog())
		{
			quotes.get(835219, HORIZON, live(725194638L, SLOTS));
			untilChanged(1);
			assertEquals(PersonalQuotes.Failure.REFUSED, quotes.failure(835219, HORIZON));
			assertTrue(log.text().contains("NOT_FOUND"));
			log.assertOmits("835219", "725194638");
		}
	}

	@Test
	public void invalidQuotesLogOnlyTheReasonOncePerFailure()
	{
		checkInvalidQuote(-835219, 3271, 725194638L, 6, "INVALID_ITEM");
		checkInvalidQuote(835219, -3271, 725194638L, 6, "INVALID_HORIZON");
		checkInvalidQuote(835219, 3271, -725194638L, 6, "INVALID_GOLD");
		checkInvalidQuote(835219, 3271, 725194638L, 1782, "INVALID_SLOTS");
	}

	private void checkInvalidQuote(int item, int horizon, long gold, int slots, String reason)
	{
		try (TradingLog log = new TradingLog())
		{
			LiveContext context = live(gold, slots);
			assertNull(quotes.get(item, horizon, context));
			assertNull(quotes.get(item, horizon, context));
			assertEquals(PersonalQuotes.Failure.NOT_ASKABLE, quotes.failure(item, horizon));
			log.assertOmits("835219", "3271", "725194638", Integer.toString(slots));
			assertEquals(1, log.text().lines().filter(line -> line.contains("WARN") && line.contains(reason)).count());
		}
	}

	@Test
	public void aQuoteThatCannotBeAskedFailsAtOnceInsteadOfLoadingForever() throws Exception
	{
		assertNull(quotes.get(0, HORIZON, live(GOLD, SLOTS)));
		h.settle();

		assertEquals(0, h.server.requests(path(0)).size());
		assertEquals("a view must not wait on a call that never went out",
			PersonalQuotes.Failure.NOT_ASKABLE, quotes.failure(0, HORIZON));
	}

	@Test
	public void aQuoteThatCannotBeAskedSpendsNoToken() throws Exception
	{
		quotes.get(0, HORIZON, live(GOLD, SLOTS));
		quotes.get(555, HORIZON, live(GOLD, RecommendationRequest.MAX_SLOTS + 1));
		for (int item = 1; item <= PersonalQuotes.BURST; item++)
		{
			script(item, 200);
			quotes.get(item, HORIZON, live(GOLD, SLOTS));
		}
		for (int item = 1; item <= PersonalQuotes.BURST; item++)
		{
			h.untilRequested(path(item), 1);
		}
	}

	@Test
	public void a401RenewsAndTheNextQuoteUsesTheSuccessor() throws Exception
	{
		h.server.script(path(555), reply(555, 401));
		script(556, 200);

		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);
		awaitUi(() -> h.refreshes.get() == 1 && h.last().phase() == Phase.CONNECTED);

		assertNull(quotes.get(556, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(556), 1);
		assertEquals("Bearer bearer-2", h.server.requests(path(556)).get(0).authorization);
		assertEquals("no duplicate quote", 1, h.server.requests(path(555)).size());
	}

	@Test
	public void a403PausesQuotesUntilTheSessionResumes() throws Exception
	{
		h.server.script(path(555), reply(555, 403));
		script(556, 200);

		quotes.get(555, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(555), 1);
		awaitUi(() -> !h.views.isEmpty() && h.last().phase() == Phase.PAUSED);

		assertNull(quotes.get(556, HORIZON, live(GOLD, SLOTS)));
		h.settle();
		assertEquals("paused: nothing goes out", 0, h.server.requests(path(556)).size());

		h.session.recheck();
		h.until(Phase.CONNECTED);
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);
	}

	// --- clearing and isolation ------------------------------------------------

	@Test
	public void resetDropsTheCacheAndTheRepliesStillInFlight() throws Exception
	{
		script(555, 200);
		fetch(555, 1);
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = reply(556, 200);
		held.hold = hold;
		h.server.script(path(556), held);
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);

		quotes.reset();
		hold.countDown();
		pumpUntilQuiet();

		assertEquals("the reset redraws the view that was waiting; the reply asked before it is dropped",
			2, changed.get());
		quotes.reset();
		pumpUntilQuiet();
		assertEquals("a reset with nothing in flight leaves no view waiting", 2, changed.get());
		script(555, 200);
		script(556, 200);
		assertNull("nothing carries over a reset", quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		assertNull(quotes.get(556, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(555), 2);
		h.untilRequested(path(556), 2);
	}

	@Test
	public void anAccountChangeSharesNeitherQuotesNorRepliesNorBackOff() throws Exception
	{
		script(555, 200);
		fetch(555, 1);
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = reply(556, 200);
		held.hold = hold;
		h.server.script(path(556), held);
		quotes.get(556, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(556), 1);
		h.server.script(path(557), reply(557, 429).header("Retry-After", "300"));
		quotes.get(557, HORIZON, live(GOLD, SLOTS));
		h.untilRequested(path(557), 1);
		untilChanged(2);

		// Account A logs out; Account B connects from the same RuneLite.
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(view -> view.phase() == Phase.CONNECTED && "Op Beta".equals(view.accountName()));

		hold.countDown();
		pumpUntilQuiet();
		int seenByA = changed.get();

		script(555, 200);
		assertNull("A's cached Quote is not B's", quotes.get(555, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(555), 2);
		assertEquals("B's own call carries B's bearer", "Bearer bearer-2",
			h.server.requests(path(555)).get(1).authorization);
		script(556, 200);
		assertNull("A's late reply never reached B", quotes.get(556, HORIZON, live(GOLD, SLOTS)));
		h.untilRequested(path(556), 2);
		assertEquals("A's 429 does not hold B back", 2, h.server.requests(path(556)).size());
		untilChanged(seenByA + 2);
	}

	// --- helpers ----------------------------------------------------------------

	/** A live context with no active Offers and no accepted history. */
	private static LiveContext live(long gold, int slots)
	{
		return new LiveContext(gold, slots, List.of(), 0);
	}

	private static String path(int item)
	{
		return SessionHarness.portfolio("/quote/" + item);
	}

	private static Reply reply(int item, int status)
	{
		return new Reply(status, status == 200 ? quoteJson(item) : String.format(ERROR_JSON, "no"));
	}

	private void script(int item, int status)
	{
		h.server.script(path(item), reply(item, status));
	}

	private static String quoteJson(int item)
	{
		return "{\"user_id\":\"u-1\",\"score_generated_at_ms\":1787273002000,\"item_id\":" + item
			+ ",\"name\":\"Item " + item + "\",\"buy\":4,\"sell\":7,\"qty\":12000,\"net_unit\":2.5,"
			+ "\"e_profit\":29500.5,\"score\":1250.75,\"full_qty\":20000,\"live_capped\":true,\"capacity_reasons\":[],\"rejected\":null,"
			+ "\"insta_buy\":6,\"insta_sell\":4,\"last_buy_price\":4,\"last_sell_price\":7,"
			+ "\"remaining_gold\":1000000,\"remaining_slots\":3,\"open_offers\":0,\"remaining_buy_limit\":12000}";
	}

	/** A free_exhausted Character's Quote: a sell price for allocated buys and no buy plan. */
	private static String exhaustedQuoteJson(int item)
	{
		return "{\"access_decision\":{\"state\":\"free_exhausted\",\"reason\":null,\"reassignment_deadline_ms\":null},"
			+ "\"billing_notice\":null,\"allowance\":{\"uses\":100,\"limit\":100,\"window_end_ms\":1787359402000},"
			+ "\"user_id\":\"u-1\",\"score_generated_at_ms\":1787273002000,\"item_id\":" + item
			+ ",\"name\":\"Item " + item + "\",\"buy\":null,\"sell\":7,\"qty\":null,\"net_unit\":null,"
			+ "\"e_profit\":null,\"score\":null,\"full_qty\":null,\"live_capped\":false,\"capacity_reasons\":[],\"rejected\":null,"
			+ "\"insta_buy\":null,\"insta_sell\":4,\"last_buy_price\":4,\"last_sell_price\":7,"
			+ "\"remaining_gold\":1000000,\"remaining_slots\":3,\"open_offers\":0,\"remaining_buy_limit\":0,"
			+ "\"sell_guidance\":{\"item_id\":" + item + ",\"name\":\"Item " + item + "\",\"units\":40,\"active_buy_offers\":0,\"sell\":7}}";
	}

	/** Asks for {@code item} under the default context and waits for its {@code nth} reply to be applied. */
	private ItemQuote fetch(int item, int nth) throws InterruptedException
	{
		quotes.get(item, HORIZON, live(GOLD, SLOTS));
		untilChanged(nth);
		ItemQuote quote = quotes.get(item, HORIZON, live(GOLD, SLOTS));
		assertNotNull(quote);
		return quote;
	}

	private void untilChanged(int count) throws InterruptedException
	{
		awaitUi(() -> changed.get() >= count);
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
				throw new AssertionError("condition never held; changed=" + changed.get()
					+ " unavailable=" + unavailable.get());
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
}
