package com.flipcopilot.auth;

import static com.flipcopilot.auth.SessionHarness.DEVICE_B;
import static com.flipcopilot.auth.SessionHarness.me;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;

import com.flipcopilot.PersonalPortfolio;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.auth.SessionHarness.Reply;
import com.flipcopilot.auth.SessionHarness.Seen;
import com.flipcopilot.auth.SessionView.Phase;
import com.flipcopilot.ui.StatsLedger;
import com.google.gson.Gson;
import java.io.IOException;
import java.time.Duration;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.BooleanSupplier;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * The Account's last buy prices and Flips over the Plugin session, end to end
 * through {@link SessionHarness}: the real session, real OkHttp calls to a
 * scripted loopback server, and a clock and executors under the test's hand.
 */
public class PersonalPortfolioTest
{
	private static final String FLIPS = "/api/flips";
	private static final String ERROR_JSON = "{\"detail\":\"no\",\"code\":\"%s\"}";

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private FlipApiClient api;
	private PersonalPortfolio portfolio;
	private final AtomicInteger ledgers = new AtomicInteger();
	private final AtomicInteger unavailable = new AtomicInteger();
	private final AtomicInteger available = new AtomicInteger();

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		api = new FlipApiClient(h.http, new Gson(), null);
		portfolio = new PersonalPortfolio(api, h.session, h.ui, h.clock, new PersonalPortfolio.Listener()
		{
			@Override
			public void onLedger()
			{
				ledgers.incrementAndGet();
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
		});
	}

	@After
	public void tearDown()
	{
		h.close();
	}

	// --- the exact requests -------------------------------------------------

	@Test
	public void lastBuyCarriesTheBearerAndNothingThatNamesAnOwner() throws Exception
	{
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "1234")));

		assertNull("nothing known yet", portfolio.lastBuy(555));
		h.untilRequested(lastBuy(555), 1);
		awaitUi(() -> available.get() == 1);

		Seen seen = h.server.requests(lastBuy(555)).get(0);
		assertEquals("GET", seen.method);
		assertEquals("Bearer bearer-1", seen.authorization);
		assertNull(seen.cookie);
		assertNull(seen.query);
		assertFalse(seen.path.contains("user") || seen.path.contains("owner"));
		assertEquals(Long.valueOf(1234), portfolio.lastBuy(555));
		h.settle();
		assertEquals("a known price makes no second call", 1, h.server.requests(lastBuy(555)).size());
	}

	@Test
	public void anItemWithNoBuyOnRecordIsAskedOnce() throws Exception
	{
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "null")));

		assertNull(portfolio.lastBuy(555));
		h.untilRequested(lastBuy(555), 1);
		awaitUi(() -> available.get() == 1);

		assertNull(portfolio.lastBuy(555));
		h.settle();
		assertEquals(1, h.server.requests(lastBuy(555)).size());
	}

	@Test
	public void flipsCarryTheBearerWithNoQueryAndParseTheMillisecondShape() throws Exception
	{
		h.server.script(FLIPS, new Reply(200, flipsJson()));

		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 1);
		awaitUi(() -> ledgers.get() == 1);

		Seen seen = h.server.requests(FLIPS).get(0);
		assertEquals("GET", seen.method);
		assertEquals("Bearer bearer-1", seen.authorization);
		assertNull(seen.cookie);
		assertNull(seen.query);
		assertEquals("", seen.body);
		StatsLedger ledger = portfolio.ledger();
		assertEquals(150, ledger.slice(0).profit);
		assertEquals("a range is a search over the loaded lots", 100, ledger.slice(2_000).profit);
	}

	@Test
	public void aFlipsReplyMissingAFigureIsMalformedAndLeavesTheLedgerAlone() throws Exception
	{
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		portfolio.refreshFlips();
		awaitUi(() -> ledgers.get() == 1);
		h.server.script(FLIPS, new Reply(200,
			"{\"items\":[{\"lots\":[{\"sell_completed_at_ms\":1000,\"profit\":5}]}],\"totals\":{}}"));

		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 2);
		awaitUi(() -> unavailable.get() == 0 && ledgers.get() == 1 && portfolio.ledger().slice(0).profit == 150);

		assertEquals(150, portfolio.ledger().slice(0).profit);
	}

	@Test
	public void taxConfigCarriesNoCredentialEvenWhileConnected() throws Exception
	{
		h.server.script("/api/tax-config", new Reply(200, "{}"));
		AtomicReference<TaxConfig> got = new AtomicReference<>();
		api.fetchTaxConfig(h.session.authorization().origin().url(), new FlipApiClient.TaxConfigCallback()
		{
			@Override
			public void onSuccess(TaxConfig taxConfig)
			{
				got.set(taxConfig);
			}

			@Override
			public void onFailure(IOException e)
			{
			}
		});
		h.untilRequested("/api/tax-config", 1);

		Seen seen = h.server.requests("/api/tax-config").get(0);
		assertNull(seen.authorization);
		assertNull(seen.cookie);
	}

	@Test
	public void noCallGoesOutWithoutAConnectedAccount() throws Exception
	{
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);

		assertNull(portfolio.lastBuy(555));
		portfolio.refreshFlips();
		h.settle();

		assertEquals(0, h.server.requests(lastBuy(555)).size());
		assertEquals(0, h.server.requests(FLIPS).size());
	}

	@Test
	public void aFlipRefreshAskedWhileOneIsInFlightRunsAgainAfterIt() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = new Reply(200, flipsJson());
		held.hold = hold;
		h.server.script(FLIPS, held);
		h.server.script(FLIPS, new Reply(200, flipsJson()));

		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 1);
		portfolio.refreshFlips();
		h.settle();
		assertEquals("one at a time", 1, h.server.requests(FLIPS).size());
		hold.countDown();
		h.untilRequested(FLIPS, 2);
	}

	// --- failures -------------------------------------------------------------

	@Test
	public void a401MovesTheSessionToReconnect() throws Exception
	{
		h.server.script(FLIPS, new Reply(401, String.format(ERROR_JSON, "unauthorized")));

		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 1);
		h.until(Phase.RECONNECT_REQUIRED);
	}

	@Test
	public void a403PausesTheViewsAndNothingMoreGoesOut() throws Exception
	{
		h.server.script(lastBuy(555), new Reply(403, String.format(ERROR_JSON, "insufficient_scope")));

		portfolio.lastBuy(555);
		h.untilRequested(lastBuy(555), 1);
		h.until(Phase.PAUSED);

		portfolio.refreshFlips();
		assertNull(portfolio.lastBuy(556));
		h.settle();
		assertEquals(0, h.server.requests(FLIPS).size());
		assertEquals(0, h.server.requests(lastBuy(556)).size());
	}

	@Test
	public void aTransientFailureKeepsTheLastGoodDisplayBehindTheOfflineNotice() throws Exception
	{
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "77")));
		portfolio.refreshFlips();
		portfolio.lastBuy(555);
		awaitUi(() -> ledgers.get() == 1 && available.get() >= 2);
		h.server.script(FLIPS, new Reply(503, String.format(ERROR_JSON, "unavailable")));

		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 2);
		awaitUi(() -> unavailable.get() == 1);

		assertEquals(150, portfolio.ledger().slice(0).profit);
		assertEquals(Long.valueOf(77), portfolio.lastBuy(555));
		h.settle();
		portfolio.refreshFlips();
		h.settle();
		assertEquals("not asked again at once", 2, h.server.requests(FLIPS).size());

		h.clock.now += PersonalPortfolio.FAILURE_COOLDOWN_MS;
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 3);
	}

	// --- isolation --------------------------------------------------------------

	@Test
	public void anAccountChangeClearsPricesAndLedgerAndDropsRepliesInFlight() throws Exception
	{
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "1234")));
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		portfolio.lastBuy(555);
		portfolio.refreshFlips();
		awaitUi(() -> ledgers.get() == 1 && available.get() >= 2);
		CountDownLatch hold = new CountDownLatch(1);
		Reply held = new Reply(200, lastBuyJson(556, "999"));
		held.hold = hold;
		h.server.script(lastBuy(556), held);
		portfolio.lastBuy(556);
		h.untilRequested(lastBuy(556), 1);

		// Account A logs out; Account B connects from the same RuneLite.
		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
		h.connectAndApprove(Phase.DEVICE_CHANGED);
		h.session.acceptDeviceChange();
		h.until(view -> view.phase() == Phase.CONNECTED && "Op Beta".equals(view.accountName()));
		hold.countDown();
		pumpUntilQuiet();

		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "5")));
		assertNull("A's price is not B's", portfolio.lastBuy(555));
		h.untilRequested(lastBuy(555), 2);
		assertEquals("B's own call carries B's bearer", "Bearer bearer-2",
			h.server.requests(lastBuy(555)).get(1).authorization);
		assertNull("A's late reply never reached B", portfolio.lastBuy(556));
		assertEquals("A's ledger is gone", 0, portfolio.ledger().slice(0).profit);
	}

	// --- helpers ----------------------------------------------------------------

	private static String lastBuy(int item)
	{
		return "/api/last-buy/" + item;
	}

	private static String lastBuyJson(int item, String price)
	{
		return "{\"item_id\":" + item + ",\"last_buy_price\":" + price + "}";
	}

	/** Two lots (sold at 1000 ms for 50 and at 3000 ms for 100) in the #32 shape, with the fields the card ignores. */
	private static String flipsJson()
	{
		return "{\"items\":[{\"item_id\":1,\"item_name\":\"A\",\"qty\":2,\"profit\":150,\"buy_cost\":900,\"tax\":0,"
			+ "\"lot_count\":2,\"lots\":["
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":1000,\"buy_uuid\":\"b\",\"sell_uuid\":\"s\","
			+ "\"buy_cost\":400,\"tax\":1,\"sell_revenue_net\":450,\"profit\":50,\"standing_ms\":null},"
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":3000,\"buy_uuid\":\"b2\",\"sell_uuid\":\"s2\","
			+ "\"buy_cost\":500,\"tax\":1,\"sell_revenue_net\":600,\"profit\":100,\"standing_ms\":null}]}],"
			+ "\"totals\":{\"qty\":2,\"profit\":150,\"buy_cost\":900,\"tax\":2,\"lot_count\":2}}";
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
				throw new AssertionError("condition never held; ledgers=" + ledgers.get()
					+ " unavailable=" + unavailable.get() + " available=" + available.get());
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
