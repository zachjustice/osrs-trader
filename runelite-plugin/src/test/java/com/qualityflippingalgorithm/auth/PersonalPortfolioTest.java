package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.PersonalPortfolio;
import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.PluginCredential;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.ui.StatsLedger;
import com.qualityflippingalgorithm.ui.StatsView;
import com.qualityflippingalgorithm.ui.StatsWindow;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.google.gson.Gson;
import java.io.IOException;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.time.Duration;
import java.util.List;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executors;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Future;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.BooleanSupplier;
import javax.swing.SwingUtilities;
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
	private static final String FLIPS = SessionHarness.portfolio("/flips");
	private static final String ERROR_JSON = "{\"detail\":\"no\",\"code\":\"%s\"}";

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private FlipApiClient api;
	private PersonalPortfolio portfolio;
	private final AtomicInteger ledgers = new AtomicInteger();
	private final AtomicInteger unavailable = new AtomicInteger();
	private final AtomicInteger available = new AtomicInteger();
	private final AtomicBoolean offline = new AtomicBoolean();
	private final AtomicBoolean characterAllowed = new AtomicBoolean(true);
	/** What each Flips callback was given (a FlipStats or an IOException), queued once the portfolio's handler returns. */
	private final BlockingQueue<Object> flipsCallbacks = new LinkedBlockingQueue<>();

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		api = new FlipApiClient(h.http, new Gson())
		{
			@Override
			public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
			{
				super.fetchFlips(credential, new FlipStatsCallback()
				{
					@Override
					public void onSuccess(FlipStats flipStats)
					{
						callback.onSuccess(flipStats);
						flipsCallbacks.add(flipStats);
					}

					@Override
					public void onFailure(IOException e)
					{
						callback.onFailure(e);
						flipsCallbacks.add(e);
					}
				});
			}
		};
		api.setDetectedCharacter(SessionHarness.CHARACTER);
		portfolio = new PersonalPortfolio(api, h.session, h.ui, h.clock, h.scheduler, new PersonalPortfolio.Listener()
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
				offline.set(true);
			}

			@Override
			public void onAvailable()
			{
				available.incrementAndGet();
				offline.set(false);
			}
		}, characterAllowed::get);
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
		assertTrue(nextFlipsCallback() instanceof FlipStats);
		assertEquals(1, ledgers.get());
		CountDownLatch hold = new CountDownLatch(1);
		Reply malformed = new Reply(200, flipsJson().replace("\"buy_cost\":500,", ""));
		malformed.hold = hold;
		h.server.script(FLIPS, malformed);

		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 2);
		hold.countDown();
		Object failure = nextFlipsCallback();

		assertTrue(failure instanceof TransportException);
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE, ((TransportException) failure).kind());
		assertEquals("the valid ledger stays", 150, portfolio.ledger().slice(0).profit);
		assertEquals("a malformed reply did not publish the old ledger again", 1, ledgers.get());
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

	// --- accepted Offer evidence ---------------------------------------------

	@Test
	public void acceptedEvidenceQueuedBeforeRenewalRefreshesWithTheSuccessor() throws Exception
	{
		portfolio.setLastBuy(555, 100);
		SessionAuthorization previous = h.session.authorization();
		renewForAnotherRequest();
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "200")));
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		portfolio.evidenceAccepted(previous);
		awaitUi(() -> ledgers.get() == 1 && Long.valueOf(200).equals(portfolio.lastBuy(555)));
		assertEquals("Bearer bearer-2", h.server.requests(lastBuy(555)).get(0).authorization);
	}

	@Test
	public void acceptedEvidenceRefreshesTheLastBuyAndStatsUnderTheSameBinding() throws Exception
	{
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "1234")));
		h.server.script(lastBuy(556), new Reply(200, lastBuyJson(556, "null")));
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		portfolio.lastBuy(555);
		portfolio.lastBuy(556);
		portfolio.refreshFlips();
		awaitUi(() -> ledgers.get() == 1 && Long.valueOf(1234).equals(portfolio.lastBuy(555)));
		h.untilRequested(lastBuy(556), 1);
		pumpUntilQuiet();
		CountDownLatch hold = new CountDownLatch(1);
		Reply newer = new Reply(200, lastBuyJson(555, "2000"));
		newer.hold = hold;
		h.server.script(lastBuy(555), newer);
		h.server.script(lastBuy(556), new Reply(200, lastBuyJson(556, "40")));
		h.server.script(FLIPS, new Reply(200, flipsJson(500)));

		portfolio.evidenceAccepted(h.session.authorization());

		awaitUi(() -> ledgers.get() == 2);
		assertEquals("Stats show the accepted trade", 650, portfolio.ledger().slice(0).profit);
		assertEquals("the last good price stays while its refresh is out", Long.valueOf(1234),
			portfolio.lastBuy(555));
		h.untilRequested(lastBuy(555), 2);
		assertEquals("Bearer bearer-1", h.server.requests(lastBuy(555)).get(1).authorization);
		hold.countDown();
		awaitUi(() -> Long.valueOf(2000).equals(portfolio.lastBuy(555)));
		assertNull("a known absence answers until its refresh lands", portfolio.lastBuy(556));
		awaitUi(() -> Long.valueOf(40).equals(portfolio.lastBuy(556)));
		pumpUntilQuiet();
		portfolio.lastBuy(555);
		h.settle();
		assertEquals("a refreshed price makes no further call", 2, h.server.requests(lastBuy(555)).size());
	}

	@Test
	public void aLastBuyReplyFromAnEarlierRevisionIsKeptOnlyUntilItsRefreshLands() throws Exception
	{
		AtomicReference<FlipApiClient.LastBuyPriceCallback> reply = new AtomicReference<>();
		PersonalPortfolio held = heldLastBuys(reply);
		held.lastBuy(555);
		FlipApiClient.LastBuyPriceCallback early = reply.getAndSet(null);

		held.evidenceAccepted(h.session.authorization());
		early.onSuccess(lastBuyPrice(555, 100L));

		assertEquals("better than nothing while stale", Long.valueOf(100), held.lastBuy(555));
		FlipApiClient.LastBuyPriceCallback current = reply.getAndSet(null);
		assertEquals("the stale answer was asked again", true, current != null);
		current.onSuccess(lastBuyPrice(555, 200L));
		assertEquals(Long.valueOf(200), held.lastBuy(555));
		assertNull("the current answer asks nothing more", reply.get());
	}

	@Test
	public void aLateLastBuyReplyFromAnEarlierRevisionPreservesTheCurrentPrice() throws Exception
	{
		AtomicReference<FlipApiClient.LastBuyPriceCallback> reply = new AtomicReference<>();
		PersonalPortfolio held = heldLastBuys(reply);
		held.lastBuy(555);
		FlipApiClient.LastBuyPriceCallback early = reply.getAndSet(null);

		held.evidenceAccepted(h.session.authorization());
		held.setLastBuy(555, 300);
		early.onSuccess(lastBuyPrice(555, 100L));

		assertEquals(Long.valueOf(300), held.lastBuy(555));
		assertNull("the current price is not asked again", reply.get());
	}

	@Test
	public void aFailedLastBuyRefreshKeepsTheLastGoodPriceBehindTheOfflineNotice() throws Exception
	{
		AtomicReference<FlipApiClient.LastBuyPriceCallback> reply = new AtomicReference<>();
		PersonalPortfolio held = heldLastBuys(reply);
		held.lastBuy(555);
		reply.getAndSet(null).onSuccess(lastBuyPrice(555, 100L));
		held.evidenceAccepted(h.session.authorization());
		held.lastBuy(555);

		reply.getAndSet(null).onFailure(new IOException("down"));
		h.ui.runAll();

		assertEquals(Long.valueOf(100), held.lastBuy(555));
		assertEquals(true, offline.get());
		assertNull("held back for the cooldown", reply.get());
		h.clock.now += PersonalPortfolio.FAILURE_COOLDOWN_MS;
		held.lastBuy(555);
		reply.getAndSet(null).onSuccess(lastBuyPrice(555, 200L));
		h.ui.runAll();
		assertEquals(Long.valueOf(200), held.lastBuy(555));
		assertEquals(false, offline.get());
	}

	@Test
	public void evidenceAcceptedDuringAFlipsReadAppliesItThenReadsAgain() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply early = new Reply(200, flipsJson());
		early.hold = hold;
		h.server.script(FLIPS, early);
		h.server.script(FLIPS, new Reply(200, flipsJson(500)));
		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 1);

		portfolio.evidenceAccepted(h.session.authorization());
		hold.countDown();

		h.untilRequested(FLIPS, 2);
		awaitUi(() -> ledgers.get() == 2);
		pumpUntilQuiet();
		assertEquals(650, portfolio.ledger().slice(0).profit);
	}

	// --- failures -------------------------------------------------------------

	@Test
	public void flipsRetryCannotSendWhileCharacterCheckIsPending() throws Exception
	{
		h.server.script(FLIPS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		portfolio.refreshFlips();
		awaitUi(() -> unavailable.get() == 1);
		characterAllowed.set(false);
		h.scheduler.fireLast();
		h.settle();
		assertEquals(1, h.server.requests(FLIPS).size());
	}

	@Test
	public void a401RenewsTheSession() throws Exception
	{
		h.server.script(FLIPS, new Reply(401, String.format(ERROR_JSON, "unauthorized")));

		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 1);
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 2);
		assertEquals("Bearer bearer-2", h.server.requests(FLIPS).get(1).authorization);
	}

	@Test
	public void a403PausesTheViewsAndNothingMoreGoesOut() throws Exception
	{
		// The refusal is held until the test is waiting on the Sidebar, so the pause always
		// arrives mid-wait.
		CountDownLatch refusal = new CountDownLatch(1);
		Reply forbidden = new Reply(403, String.format(ERROR_JSON, "insufficient_scope"));
		forbidden.hold = refusal;
		h.server.script(lastBuy(555), forbidden);

		portfolio.lastBuy(555);
		h.untilRequested(lastBuy(555), 1);
		assertEquals(Phase.CONNECTED, h.session.view().phase());
		refusal.countDown();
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
		h.scheduler.fireLast();
		h.untilRequested(FLIPS, 3);
		awaitUi(() -> ledgers.get() == 2 && !offline.get());
	}

	@Test
	public void mixedRepliesKeepOfflineUntilEveryFailedReadRecovers() throws Exception
	{
		h.server.script(FLIPS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		h.server.script(lastBuy(555), new Reply(503, String.format(ERROR_JSON, "unavailable")));
		portfolio.refreshFlips();
		portfolio.lastBuy(555);
		awaitUi(() -> unavailable.get() >= 2);
		assertEquals(true, offline.get());

		h.server.script(lastBuy(556), new Reply(200, lastBuyJson(556, "10")));
		portfolio.lastBuy(556);
		awaitUi(() -> unavailable.get() >= 3);
		assertEquals("a successful last buy cannot clear Flips or another item", true, offline.get());

		h.clock.now += PersonalPortfolio.FAILURE_COOLDOWN_MS;
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		h.scheduler.fireLast();
		awaitUi(() -> ledgers.get() == 1 && unavailable.get() >= 4);
		assertEquals("a successful Flips reply cannot clear a failed item", true, offline.get());

		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "20")));
		portfolio.lastBuy(555);
		awaitUi(() -> !offline.get());
	}

	@Test
	public void failedStartupFlipsReadRetriesWithoutAnOfferEvent() throws Exception
	{
		h.server.script(FLIPS, new Reply(503, String.format(ERROR_JSON, "unavailable")));
		portfolio.refreshFlips();
		awaitUi(() -> unavailable.get() == 1);
		assertEquals(0, portfolio.ledger().slice(0).flips);
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		h.clock.now += PersonalPortfolio.FAILURE_COOLDOWN_MS;
		h.scheduler.fireLast();
		h.untilRequested(FLIPS, 2);
		awaitUi(() -> ledgers.get() == 1);
		assertEquals(150, portfolio.ledger().slice(0).profit);
	}

	@Test
	public void aLocalBuyAfterAFailedLastBuyClearsTheOfflineNotice() throws Exception
	{
		AtomicReference<FlipApiClient.LastBuyPriceCallback> reply = new AtomicReference<>();
		PersonalPortfolio testing = heldLastBuys(reply);
		assertNull(testing.lastBuy(555));
		reply.get().onFailure(new IOException("offline"));
		h.ui.runAll();
		assertEquals(true, offline.get());

		testing.setLastBuy(555, 99);
		h.ui.runAll();
		assertEquals("the recorded buy settles the failed read", false, offline.get());
		assertEquals(Long.valueOf(99), testing.lastBuy(555));
	}

	@Test
	public void aLastBuyFailingAfterANewerLocalBuyRaisesNoOfflineNotice() throws Exception
	{
		AtomicReference<FlipApiClient.LastBuyPriceCallback> reply = new AtomicReference<>();
		PersonalPortfolio testing = heldLastBuys(reply);
		assertNull(testing.lastBuy(555));
		testing.setLastBuy(555, 99);
		reply.get().onFailure(new IOException("offline"));
		h.ui.runAll();
		assertEquals("a newer local buy answers the failed read", 0, unavailable.get());
		assertEquals(false, offline.get());
		assertEquals(Long.valueOf(99), testing.lastBuy(555));
	}

	@Test
	public void queuedOfflineNoticeIsDiscardedAfterReset() throws Exception
	{
		FlipApiClient immediate = new FlipApiClient(null, new Gson())
		{
			@Override
			public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
			{
				callback.onFailure(new IOException("offline"));
			}
		};
		PersonalPortfolio testing = new PersonalPortfolio(immediate, h.session, h.ui, h.clock, h.scheduler,
			new PersonalPortfolio.Listener()
			{
				@Override public void onLedger() { }
				@Override public void onUnavailable() { unavailable.incrementAndGet(); }
				@Override public void onAvailable() { available.incrementAndGet(); }
			});
		testing.refreshFlips();
		testing.reset();
		h.ui.runAll();
		assertEquals("an old callback must not restore Offline after reset", 0, unavailable.get());
	}

	@Test
	public void queuedStatsRedrawAfterAccountSwitchUsesTheNewLedger() throws Exception
	{
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		portfolio.refreshFlips();
		awaitUi(() -> ledgers.get() == 1);
		QfaPlugin plugin = new QfaPlugin();
		List<Long> drawn = new CopyOnWriteArrayList<>();
		QfaPanel panel = new QfaPanel(() -> { }, window -> { }, tier -> { })
		{
			@Override
			public void showStats(StatsWindow window, StatsView view)
			{
				drawn.add(view.profit);
			}
		};
		setPluginField(plugin, "panel", panel);
		setPluginField(plugin, "personalPortfolio", portfolio);
		setPluginField(plugin, "statsWindow", StatsWindow.ALL);
		setPluginField(plugin, "config", java.lang.reflect.Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] { QfaConfig.class },
			(proxy, method, args) -> "serverOrigin".equals(method.getName()) ? h.origin() : null));
		CountDownLatch blocked = new CountDownLatch(1);
		CountDownLatch release = new CountDownLatch(1);
		SwingUtilities.invokeLater(() -> {
			blocked.countDown();
			try
			{
				release.await(20, TimeUnit.SECONDS);
			}
			catch (InterruptedException e)
			{
				Thread.currentThread().interrupt();
			}
		});
		try
		{
			assertEquals(true, blocked.await(5, TimeUnit.SECONDS));
			Method render = QfaPlugin.class.getDeclaredMethod("renderStats");
			render.setAccessible(true);
			render.invoke(plugin);
			h.session.logout();
			h.until(Phase.RECONNECT_REQUIRED);
			h.server.byDefault(OkHttpIdentityCheck.ME_PATH,
				new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
			h.connectAndApprove(Phase.DEVICE_CHANGED);
			h.session.acceptDeviceChange();
			h.until(view -> view.phase() == Phase.CONNECTED && "Op Beta".equals(view.accountName()));
			h.server.script(lastBuy(999), new Reply(200, lastBuyJson(999, "null")));
			portfolio.lastBuy(999); // binds B and drops A's ledger before the EDT redraw runs
			assertEquals(0, portfolio.ledger().slice(0).profit);
		}
		finally
		{
			release.countDown();
		}
		SwingUtilities.invokeAndWait(() -> { });
		assertEquals(java.util.Collections.singletonList(0L), drawn);
	}

	@Test
	public void buildingAFlipsLedgerDoesNotBlockClientThreadLastBuy() throws Exception
	{
		AtomicReference<FlipApiClient.FlipStatsCallback> reply = new AtomicReference<>();
		FlipApiClient delayed = new FlipApiClient(null, new Gson())
		{
			@Override
			public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
			{
				reply.set(callback);
			}

			@Override
			public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
			{
			}
		};
		PersonalPortfolio testing = new PersonalPortfolio(delayed, h.session, h.ui, h.clock, h.scheduler,
			new PersonalPortfolio.Listener()
			{
				@Override public void onLedger() { }
				@Override public void onUnavailable() { }
				@Override public void onAvailable() { }
			});
		testing.refreshFlips();
		CountDownLatch building = new CountDownLatch(1);
		CountDownLatch finish = new CountDownLatch(1);
		FlipStats slow = new FlipStats()
		{
			@Override
			public java.util.List<FlipStats.Item> getItems()
			{
				building.countDown();
				try
				{
					finish.await(10, TimeUnit.SECONDS);
				}
				catch (InterruptedException e)
				{
					Thread.currentThread().interrupt();
				}
				return java.util.Collections.emptyList();
			}
		};
		ExecutorService threads = Executors.newFixedThreadPool(2);
		try
		{
			Future<?> response = threads.submit(() -> reply.get().onSuccess(slow));
			assertEquals(true, building.await(5, TimeUnit.SECONDS));
			Future<Long> clientRead = threads.submit(() -> testing.lastBuy(555));
			assertNull("lastBuy must not wait for sorting the Flips reply", clientRead.get(1, TimeUnit.SECONDS));
			finish.countDown();
			response.get(5, TimeUnit.SECONDS);
		}
		finally
		{
			finish.countDown();
			threads.shutdownNow();
		}
	}

	// --- replies that land after a renewal replaced their bearer -------------

	@Test
	public void aLastBuySuccessForAReplacedBearerIsDroppedAndTheItemIsAskedAgain() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply stale = new Reply(200, lastBuyJson(555, "1234"));
		stale.hold = hold;
		h.server.script(lastBuy(555), stale);
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "77")));
		portfolio.lastBuy(555);
		h.untilRequested(lastBuy(555), 1);
		renewForAnotherRequest();
		hold.countDown();

		askUntil(() -> portfolio.lastBuy(555), lastBuy(555), 2);
		assertEquals("Bearer bearer-2", h.server.requests(lastBuy(555)).get(1).authorization);
		awaitUi(() -> Long.valueOf(77).equals(portfolio.lastBuy(555)));
	}

	@Test
	public void aLastBuyFailureForAReplacedBearerLeavesNothingInFlight() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply stale = new Reply(401, String.format(ERROR_JSON, "unauthorized"));
		stale.hold = hold;
		h.server.script(lastBuy(555), stale);
		h.server.script(lastBuy(555), new Reply(200, lastBuyJson(555, "77")));
		portfolio.lastBuy(555);
		h.untilRequested(lastBuy(555), 1);
		renewForAnotherRequest();
		hold.countDown();

		askUntil(() -> portfolio.lastBuy(555), lastBuy(555), 2);
		assertEquals("Bearer bearer-2", h.server.requests(lastBuy(555)).get(1).authorization);
		awaitUi(() -> Long.valueOf(77).equals(portfolio.lastBuy(555)));
		assertEquals("the stale 401 renewed nothing", 1, h.refreshes.get());
		assertEquals(Phase.CONNECTED, h.last().phase());
	}

	@Test
	public void aFlipsSuccessForAReplacedBearerIsDroppedAndARefreshAskedMeanwhileGoesOut() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply stale = new Reply(200, flipsJson());
		stale.hold = hold;
		CountDownLatch holdSuccessor = new CountDownLatch(1);
		Reply successor = new Reply(200, flipsJson(37));
		successor.hold = holdSuccessor;
		h.server.script(FLIPS, stale);
		h.server.script(FLIPS, successor);
		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 1);
		renewForAnotherRequest();
		// The plugin asks again once the session is connected; the old read is still in flight.
		portfolio.refreshFlips();
		hold.countDown();
		assertTrue("the old read succeeded", nextFlipsCallback() instanceof FlipStats);

		h.untilRequested(FLIPS, 2);
		assertEquals("Bearer bearer-2", h.server.requests(FLIPS).get(1).authorization);
		assertEquals("the old read did not populate the ledger", 0, portfolio.ledger().slice(0).profit);
		assertEquals("the old read published no ledger", 0, ledgers.get());
		assertEquals("the old read reported no availability", 0, available.get());
		holdSuccessor.countDown();
		assertTrue(nextFlipsCallback() instanceof FlipStats);
		assertEquals(1, ledgers.get());
		assertEquals(187, portfolio.ledger().slice(0).profit);
	}

	@Test
	public void aFlipsFailureForAReplacedBearerLeavesNothingInFlight() throws Exception
	{
		CountDownLatch hold = new CountDownLatch(1);
		Reply stale = new Reply(503, String.format(ERROR_JSON, "unavailable"));
		stale.hold = hold;
		h.server.script(FLIPS, stale);
		h.server.script(FLIPS, new Reply(200, flipsJson()));
		portfolio.refreshFlips();
		h.untilRequested(FLIPS, 1);
		renewForAnotherRequest();
		hold.countDown();

		askUntil(portfolio::refreshFlips, FLIPS, 2);
		assertEquals("Bearer bearer-2", h.server.requests(FLIPS).get(1).authorization);
		awaitUi(() -> ledgers.get() == 1);
		pumpUntilQuiet();
		assertEquals("the stale failure raised no Offline notice", 0, unavailable.get());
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

	/** A Portfolio whose last-buy reads wait for the test to answer {@code reply}; Flips reads never answer. */
	private PersonalPortfolio heldLastBuys(AtomicReference<FlipApiClient.LastBuyPriceCallback> reply)
	{
		FlipApiClient held = new FlipApiClient(null, new Gson())
		{
			@Override
			public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
			{
				reply.set(callback);
			}

			@Override
			public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
			{
			}
		};
		return new PersonalPortfolio(held, h.session, h.ui, h.clock, h.scheduler, new PersonalPortfolio.Listener()
		{
			@Override public void onLedger() { }

			@Override
			public void onUnavailable()
			{
				unavailable.incrementAndGet();
				offline.set(true);
			}

			@Override
			public void onAvailable()
			{
				offline.set(false);
			}
		});
	}

	private static String lastBuy(int item)
	{
		return SessionHarness.portfolio("/last-buy/" + item);
	}

	private static void setPluginField(QfaPlugin plugin, String name, Object value) throws Exception
	{
		Field field = QfaPlugin.class.getDeclaredField(name);
		field.setAccessible(true);
		field.set(plugin, value);
	}

	private static String lastBuyJson(int item, String price)
	{
		return "{\"item_id\":" + item + ",\"last_buy_price\":" + price + "}";
	}

	private static com.qualityflippingalgorithm.api.LastBuyPrice lastBuyPrice(int item, Long price)
	{
		return new Gson().fromJson(lastBuyJson(item, String.valueOf(price)), com.qualityflippingalgorithm.api.LastBuyPrice.class);
	}

	/** {@link #flipsJson()} plus a third lot sold at 5000 ms for {@code profit}. */
	private static String flipsJson(long profit)
	{
		return "{\"items\":[{\"item_id\":1,\"item_name\":\"A\",\"qty\":3,\"profit\":" + (150 + profit)
			+ ",\"buy_cost\":900,\"tax\":0,\"lot_count\":3,\"lots\":["
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":1000,\"buy_uuid\":\"b\",\"sell_uuid\":\"s\","
			+ "\"buy_cost\":400,\"tax\":1,\"sell_revenue_net\":450,\"profit\":50,\"standing_ms\":null},"
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":3000,\"buy_uuid\":\"b2\",\"sell_uuid\":\"s2\","
			+ "\"buy_cost\":500,\"tax\":1,\"sell_revenue_net\":600,\"profit\":100,\"standing_ms\":null},"
			+ "{\"item_id\":1,\"item_name\":\"A\",\"qty\":1,\"buy_price\":10,\"sell_price\":70,\"buy_posted_at_ms\":null,"
			+ "\"buy_completed_at_ms\":null,\"sell_completed_at_ms\":5000,\"buy_uuid\":\"b3\",\"sell_uuid\":\"s3\","
			+ "\"buy_cost\":500,\"tax\":1,\"sell_revenue_net\":600,\"profit\":" + profit + ",\"standing_ms\":null}]}],"
			+ "\"totals\":{\"qty\":3,\"profit\":" + (150 + profit) + ",\"buy_cost\":1400,\"tax\":3,\"lot_count\":3}}";
	}

	/** Two lots (sold at 1000 ms for 50 and at 3000 ms for 100) in the GET /api/flips shape, with the fields the card ignores. */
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

	/** Waits for the portfolio's next Flips callback to return, then runs the UI work it queued. */
	private Object nextFlipsCallback() throws InterruptedException
	{
		Object given = flipsCallbacks.poll(20, TimeUnit.SECONDS);
		if (given == null)
		{
			throw new AssertionError("no Flips callback finished");
		}
		h.settle();
		return given;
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
	/** Another request's 401 renews the bearer for the same Account and device. */
	private void renewForAnotherRequest() throws InterruptedException
	{
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
	}

	/** Asks until {@code path} has seen {@code count} requests: a read still marked in flight sends nothing. */
	private void askUntil(Runnable ask, String path, int count) throws InterruptedException
	{
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		while (h.server.requests(path).size() < count)
		{
			if (System.nanoTime() > giveUp)
			{
				throw new AssertionError("never asked again: " + path + " stayed in flight");
			}
			ask.run();
			h.settle();
			h.work.runNext(Duration.ofMillis(10));
		}
	}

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
