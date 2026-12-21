package com.qualityflippingalgorithm.auth;

import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.AdviceMode;
import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.QfaPlugin;
import com.qualityflippingalgorithm.GameSession;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.PluginCredential;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.fill.GeSearchSuggestion;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.offers.OfferObservation;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.awt.Component;
import java.awt.Container;
import java.io.IOException;
import java.io.InputStream;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.EnumSet;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.atomic.AtomicReference;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.SwingUtilities;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.Player;
import net.runelite.api.WorldType;
import net.runelite.api.events.GameStateChanged;
import net.runelite.client.callback.ClientThread;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * The Character's access and billing states end to end through the real
 * {@link QfaPlugin} wiring, Sidebar and Connection card: the real
 * Plugin session and {@code FlipApiClient} against {@link SessionHarness}'s
 * scripted server, with each RuneLite window's game client a stand-in. The
 * advice routes and billing contexts answer for real; the Portfolio reads
 * answer nothing.
 */
public class AccessStatesTest
{
	private static final String DETECT = "/api/character-detections";
	/** The assigned Character of character-detection-response.json. */
	private static final String MAIN = "3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93";
	/** The inactive Character of character-detection-response-inactive.json. */
	private static final String ALT = "8a4e2c6f-0d3b-4f1e-a5c7-2b9d6e8f1a04";
	private static final long DEADLINE = 1_802_592_000_000L;

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private final List<Window> windows = new ArrayList<>();
	private int fed;

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		h.server.byDefault(DETECT, new Reply(200, fixture("character-detection-response.json")));
	}

	@After
	public void tearDown()
	{
		windows.forEach(Window::close);
		h.close();
	}

	@Test
	public void anInactiveCharacterKeepsRecordingAndOpensBillingForItselfWithoutTheBearer() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")));
		h.server.byDefault(recommendations(ALT), new Reply(403, inactiveBody(ALT, "no_capacity", 1, null)));
		h.server.byDefault(billingContexts(ALT), new Reply(200,
			"{\"character_id\":\"" + ALT + "\",\"website_path\":\"/billing?purchase_context=6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44\"}"));
		Window w = window(7364519283746501928L, "Unnamed character");
		connect();
		w.logIn();
		await(() -> "Upgrade to use this character".equals(w.sidebarTitle()));

		assertTrue("an inactive Character keeps recording its Offers", w.tracker.isRecording());
		assertTrue(w.sidebarBody(), w.sidebarBody().contains("Your one character slot is in use."));
		assertTrue(w.card().toString(), w.card().stream().anyMatch(text -> text.contains("Your one character slot is in use.")));
		assertEquals(List.of("Upgrade", "Manage characters"), w.sidebarRemedies());
		await(() -> !h.server.requests(recommendations(ALT)).isEmpty());
		settleFor(Duration.ofMillis(100));
		assertEquals("the refusal leaves the session connected", Phase.CONNECTED, h.session.view().phase());

		int opened = h.browser.opened.size();
		w.pressCard("Upgrade");
		await(() -> h.browser.opened.size() > opened);
		List<Seen> asked = h.server.requests(billingContexts(ALT));
		assertEquals("one press asks for one context, for this Character", 1, asked.size());
		assertTrue("the context is asked with the bearer", asked.get(0).authorization.startsWith("Bearer "));
		String url = h.browser.opened.get(opened);
		assertEquals(h.origin() + "/billing?purchase_context=6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44", url);
		assertFalse("the Browser never carries the bearer", url.contains(asked.get(0).authorization.substring(7)));

		w.pressSidebar("Manage characters");
		await(() -> h.browser.opened.size() > opened + 1);
		assertEquals("the website path detection named", h.origin() + "/account", h.browser.opened.get(opened + 1));
	}

	@Test
	public void quoteAloneUpdatesBillingAndOlderRecommendationCannotUndoIt() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);
		assertFalse(w.billingNoticeVisible());

		CountDownLatch release = new CountDownLatch(1);
		Reply old = new Reply(200, served("free", "null"));
		old.hold = release;
		h.server.script(recommendations(MAIN), old);
		w.poll();
		await(() -> h.server.requests(recommendations(MAIN)).size() >= 2);
		h.server.script(quote(MAIN, 777), new Reply(200, servedQuote(777, "payment_failed")));
		w.personalQuote(777);
		await(w::billingNoticeVisible);
		assertTrue(w.billingNoticeText(), w.billingNoticeText().contains("did not go through"));
		assertTrue(w.cardButtons().toString(), w.cardButtons().contains("Fix payment"));
		h.server.script(recommendations(MAIN), new Reply(200, served("free",
			"{\"kind\":\"payment_failed\",\"deadline_ms\":null}")));
		release.countDown();
		await(() -> h.server.requests(recommendations(MAIN)).size() >= 3);
		settleFor(Duration.ofMillis(300));
		assertTrue("older Recommendation cannot clear the Quote notice", w.billingNoticeVisible());
	}

	@Test
	public void olderInactiveRecommendationCannotUndoNewerQuoteAccess() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);

		CountDownLatch release = new CountDownLatch(1);
		Reply old = new Reply(403, inactiveBody(MAIN, "no_capacity", 3, null));
		old.hold = release;
		h.server.script(recommendations(MAIN), old);
		w.poll();
		await(() -> h.server.requests(recommendations(MAIN)).size() >= 2);
		h.server.script(quote(MAIN, 777), new Reply(200, servedQuote(777, "payment_failed")));
		w.personalQuote(777);
		await(w::billingNoticeVisible);
		release.countDown();
		settleFor(Duration.ofMillis(300));

		assertEquals(555, w.pinnedItem());
		assertTrue(w.billingNoticeText(), w.billingNoticeText().contains("did not go through"));
		assertFalse(w.cardButtons().contains("Upgrade"));
	}

	@Test
	public void olderInactiveQuoteCannotUndoNewerQuoteAccess() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);

		CountDownLatch release = new CountDownLatch(1);
		Reply old = new Reply(403, inactiveBody(MAIN, "no_capacity", 3, null));
		old.hold = release;
		h.server.script(quote(MAIN, 777), old);
		w.personalQuote(777);
		await(() -> !h.server.requests(quote(MAIN, 777)).isEmpty());
		h.server.script(quote(MAIN, 778), new Reply(200, servedQuote(778, "payment_failed")));
		w.personalQuote(778);
		await(w::billingNoticeVisible);
		release.countDown();
		settleFor(Duration.ofMillis(300));

		assertEquals(555, w.pinnedItem());
		assertTrue(w.billingNoticeText(), w.billingNoticeText().contains("did not go through"));
		assertFalse(w.cardButtons().contains("Upgrade"));
		assertNotNull("the stale refusal keeps the newer Quote", w.personalQuote(778));
		assertEquals(1, h.server.requests(quote(MAIN, 778)).size());
	}

	@Test
	public void inactiveRecommendationBeforeNewerQuoteRecoversShortlist() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);

		CountDownLatch releaseInactive = new CountDownLatch(1);
		CountDownLatch releaseQuote = new CountDownLatch(1);
		CountDownLatch releaseRecovery = new CountDownLatch(1);
		try
		{
			Reply inactive = new Reply(403, inactiveBody(MAIN, "no_capacity", 3, null));
			inactive.hold = releaseInactive;
			h.server.script(recommendations(MAIN), inactive);
			w.poll();
			await(() -> h.server.requests(recommendations(MAIN)).size() >= 2);

			Reply newerQuote = new Reply(200, servedQuote(777, "payment_failed"));
			newerQuote.hold = releaseQuote;
			h.server.script(quote(MAIN, 777), newerQuote);
			w.personalQuote(777);
			await(() -> !h.server.requests(quote(MAIN, 777)).isEmpty());

			Reply recovery = new Reply(200, served("free", "null"));
			recovery.hold = releaseRecovery;
			h.server.script(recommendations(MAIN), recovery);
			releaseInactive.countDown();
			await(() -> h.server.requests(recommendations(MAIN)).size() >= 3);
			assertEquals("the stale 403 starts a current-context poll", 3,
				h.server.requests(recommendations(MAIN)).size());
			assertEquals("old advice is cleared while access is checked", -1, w.pinnedItem());

			releaseQuote.countDown();
			settleFor(Duration.ofMillis(300));
			assertEquals("the newer Quote cannot restore a cleared shortlist", -1, w.pinnedItem());
			releaseRecovery.countDown();
			await(() -> w.pinnedItem() == 555);
			assertFalse(w.cardButtons().contains("Upgrade"));
		}
		finally
		{
			releaseInactive.countDown();
			releaseQuote.countDown();
			releaseRecovery.countDown();
		}
	}

	@Test
	public void inactiveQuoteBeforeNewerRecommendationRecoversShortlist() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);

		CountDownLatch releaseInactive = new CountDownLatch(1);
		CountDownLatch releaseRecommendation = new CountDownLatch(1);
		CountDownLatch releaseRecovery = new CountDownLatch(1);
		try
		{
			Reply inactive = new Reply(403, inactiveBody(MAIN, "no_capacity", 3, null));
			inactive.hold = releaseInactive;
			h.server.script(quote(MAIN, 777), inactive);
			w.personalQuote(777);
			await(() -> !h.server.requests(quote(MAIN, 777)).isEmpty());

			Reply newerRecommendation = new Reply(200, served("free", "null"));
			newerRecommendation.hold = releaseRecommendation;
			h.server.script(recommendations(MAIN), newerRecommendation);
			w.poll();
			await(() -> h.server.requests(recommendations(MAIN)).size() >= 2);

			Reply recovery = new Reply(200, served("free", "null"));
			recovery.hold = releaseRecovery;
			h.server.script(recommendations(MAIN), recovery);
			releaseInactive.countDown();
			await(() -> h.server.requests(recommendations(MAIN)).size() >= 3);
			assertEquals("the stale 403 starts a current-context poll", 3,
				h.server.requests(recommendations(MAIN)).size());
			assertEquals("old advice is cleared while access is checked", -1, w.pinnedItem());

			releaseRecommendation.countDown();
			settleFor(Duration.ofMillis(300));
			assertEquals("the invalidated answer cannot restore advice", -1, w.pinnedItem());
			releaseRecovery.countDown();
			await(() -> w.pinnedItem() == 555);
			assertFalse(w.cardButtons().contains("Upgrade"));
		}
		finally
		{
			releaseInactive.countDown();
			releaseRecommendation.countDown();
			releaseRecovery.countDown();
		}
	}

	@Test
	public void quoteOvertakingRecommendationStartsReplacementShortlistPoll() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);

		CountDownLatch release = new CountDownLatch(1);
		Reply old = new Reply(200, servedWithoutFirstItem("null"));
		old.hold = release;
		h.server.script(recommendations(MAIN), old);
		w.poll();
		await(() -> h.server.requests(recommendations(MAIN)).size() >= 2);
		h.server.script(quote(MAIN, 777), new Reply(200, servedQuote(777, "payment_failed")));
		w.personalQuote(777);
		await(w::billingNoticeVisible);
		h.server.script(recommendations(MAIN), new Reply(200, servedWithoutFirstItem(
			"{\"kind\":\"payment_failed\",\"deadline_ms\":null}")));
		release.countDown();
		await(() -> h.server.requests(recommendations(MAIN)).size() >= 3 && w.shortlistFirstItem() == 557);

		assertTrue(w.billingNoticeText(), w.billingNoticeText().contains("did not go through"));
	}

	@Test
	public void aQuoteThatRecoversTheAllowanceRestoresTheSidebarAndQuotesTogether() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);
		h.server.script(recommendations(MAIN), new Reply(200, exhaustedRecommendation()));
		w.poll();
		await(() -> "Finish your trades".equals(w.sidebarTitle()));
		h.server.script(quote(MAIN, 777), new Reply(200, exhaustedQuote(777)));
		w.personalQuote(777);
		await(() -> h.server.requests(quote(MAIN, 777)).size() == 1 && w.personalQuote(777) != null);
		assertFalse("sell-only Quote", ((ItemQuote) w.personalQuote(777)).hasQuote());

		h.server.script(quote(MAIN, 778), new Reply(200, freeQuote(778)));
		w.personalQuote(778);
		await(() -> w.personalQuote(778) != null);
		await(() -> w.pinnedItem() == 555);

		assertTrue("the recovered Quote is a buy plan", ((ItemQuote) w.personalQuote(778)).hasQuote());
		assertFalse("the Sidebar leaves sell-only guidance", "Finish your trades".equals(w.sidebarTitle()));
		int asked = h.server.requests(quote(MAIN, 777)).size();
		h.server.script(quote(MAIN, 777), new Reply(200, freeQuote(777)));
		assertNull("a sell-only Quote from before recovery is not served", w.personalQuote(777));
		await(() -> h.server.requests(quote(MAIN, 777)).size() > asked && w.personalQuote(777) != null);
		assertTrue(((ItemQuote) w.personalQuote(777)).hasQuote());
	}

	@Test
	public void aRecommendationThatRecoversTheAllowanceRestoresQuotesAndALaterQuoteCanExhaustAgain() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);
		h.server.script(recommendations(MAIN), new Reply(200, exhaustedRecommendation()));
		h.server.script(quote(MAIN, 777), new Reply(200, exhaustedQuote(777)));
		w.personalQuote(777);
		await(() -> "Finish your trades".equals(w.sidebarTitle()));
		assertEquals("a Quote exhausting first clears the pin", -1, w.pinnedItem());

		w.poll();
		await(() -> w.pinnedItem() == 555);
		h.server.script(quote(MAIN, 777), new Reply(200, freeQuote(777)));
		assertNull("the sell-only Quote does not outlive recovery", w.personalQuote(777));
		await(() -> w.personalQuote(777) != null);
		assertTrue(((ItemQuote) w.personalQuote(777)).hasQuote());

		h.server.script(recommendations(MAIN), new Reply(200, exhaustedRecommendation()));
		h.server.script(quote(MAIN, 778), new Reply(200, exhaustedQuote(778)));
		w.personalQuote(778);
		await(() -> "Finish your trades".equals(w.sidebarTitle()));
		assertEquals("a Quote exhausting after recovery clears the restored pin", -1, w.pinnedItem());
		assertNull("the buy plan from the restored window is gone", w.personalQuote(777));
	}

	@Test
	public void aQuoteAskedBeforeANewerExhaustedAnswerCannotReopenBuyAdvice() throws Exception
	{
		h.server.byDefault(recommendations(MAIN), new Reply(200, exhaustedRecommendation()));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> "Finish your trades".equals(w.sidebarTitle()));
		settleFor(Duration.ofMillis(200));

		CountDownLatch release = new CountDownLatch(1);
		try
		{
			Reply older = new Reply(200, freeQuote(777));
			older.hold = release;
			h.server.script(quote(MAIN, 777), older);
			w.personalQuote(777);
			await(() -> !h.server.requests(quote(MAIN, 777)).isEmpty());
			long applied = w.adviceRevision();
			w.poll();
			await(() -> w.adviceRevision() > applied);
			h.server.byDefault(quote(MAIN, 777), new Reply(200, exhaustedQuote(777)));
			release.countDown();
			settleFor(Duration.ofMillis(300));

			assertEquals("Finish your trades", w.sidebarTitle());
			assertEquals(-1, w.pinnedItem());
			ItemQuote served = (ItemQuote) w.personalQuote(777);
			assertTrue("the older buy plan never reaches a highlighter", served == null || !served.hasQuote());
			await(() -> w.personalQuote(777) != null);
			assertFalse(((ItemQuote) w.personalQuote(777)).hasQuote());
			assertEquals("Finish your trades", w.sidebarTitle());
		}
		finally
		{
			release.countDown();
		}
	}

	@Test
	public void accessChangesShowOnTheNextRequestAndALateAnswerCannotRestoreAdvice() throws Exception
	{
		h.server.script(recommendations(MAIN), new Reply(200, served("free", "null")));
		Window w = window(7364519283746501928L, "Zezima");
		connect();
		w.logIn();
		await(() -> w.pinnedItem() == 555);
		assertFalse("no billing notice without billing state", w.billingNoticeVisible());

		// The website reassigned the slot: the next request says so.
		h.server.script(recommendations(MAIN), new Reply(403, inactiveBody(MAIN, "no_capacity", 3, null)));
		w.poll();
		await(() -> "Upgrade to use this character".equals(w.sidebarTitle()));
		assertTrue(w.sidebarBody(), w.sidebarBody().contains("All 3 character slots are in use."));
		assertEquals("buy advice and its pin are gone", -1, w.pinnedItem());
		assertNull("no Quote is asked for an inactive Character", w.personalQuote(555));
		assertTrue("recording continues", w.tracker.isRecording());
		assertEquals(Phase.CONNECTED, h.session.view().phase());

		// A payment is pending: no second upgrade is offered.
		h.server.script(recommendations(MAIN), new Reply(403, inactiveBody(MAIN, "no_capacity", 3,
			"{\"kind\":\"payment_pending\",\"deadline_ms\":null}")));
		w.poll();
		await(() -> w.sidebarBody().contains("Stripe is confirming an Account payment."));
		assertTrue(w.sidebarBody(), w.sidebarBody().contains("All 3 character slots are in use."));
		assertEquals(List.of("Manage characters"), w.sidebarRemedies());
		assertFalse(w.cardButtons().toString(), w.cardButtons().contains("Upgrade"));

		// Payment confirmed, then a failed renewal in grace: advice returns beside its deadline.
		h.server.script(recommendations(MAIN), new Reply(200, served("paid",
			"{\"kind\":\"renewal_grace\",\"deadline_ms\":" + DEADLINE + "}")));
		w.poll();
		await(() -> w.pinnedItem() == 555);
		assertTrue("grace keeps advice and shows its deadline", w.billingNoticeVisible());
		assertTrue(w.billingNoticeText(), w.billingNoticeText().contains("Advice continues until"));
		assertTrue(w.cardButtons().toString(), w.cardButtons().contains("Fix payment"));

		// A reply asked before the Character became inactive arrives after it.
		CountDownLatch release = new CountDownLatch(1);
		Reply late = new Reply(200, served("free", "null"));
		late.hold = release;
		h.server.script(recommendations(MAIN), late);
		w.poll();
		int quotes = h.server.requests(quote(MAIN, 555)).size();
		h.server.script(quote(MAIN, 555), new Reply(403, inactiveBody(MAIN, "cooldown", 3, null)));
		w.personalQuote(555);
		await(() -> "Slot in cooldown".equals(w.sidebarTitle()));
		assertTrue(h.server.requests(quote(MAIN, 555)).size() > quotes);
		release.countDown();
		settleFor(Duration.ofMillis(300));
		assertEquals("the late answer restores nothing", "Slot in cooldown", w.sidebarTitle());
		assertEquals(-1, w.pinnedItem());
		assertEquals(List.of("Upgrade", "Manage characters"), w.sidebarRemedies());
	}

	@Test
	public void eachWindowKeepsItsOwnCharacterAccessAndBillingContext() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response.json")));
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")));
		h.server.byDefault(recommendations(MAIN), new Reply(200, served("free", "null")));
		h.server.byDefault(recommendations(ALT), new Reply(403, inactiveBody(ALT, "no_capacity", 1, null)));
		h.server.byDefault(billingContexts(ALT), new Reply(200,
			"{\"character_id\":\"" + ALT + "\",\"website_path\":\"/billing?purchase_context=6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44\"}"));
		Window main = window(7364519283746501928L, "Zezima");
		Window alt = window(7364519283746501929L, "Alt");
		connect();
		main.logIn();
		await(() -> main.pinnedItem() == 555);
		alt.logIn();
		await(() -> "Upgrade to use this character".equals(alt.sidebarTitle()));
		main.poll();
		settleFor(Duration.ofMillis(200));

		assertEquals("the other window's refusal leaves this one's advice", 555, main.pinnedItem());
		assertFalse(main.cardButtons().contains("Upgrade"));
		assertTrue("both windows record", main.tracker.isRecording() && alt.tracker.isRecording());

		int opened = h.browser.opened.size();
		alt.pressCard("Upgrade");
		await(() -> h.browser.opened.size() > opened);
		assertEquals(1, h.server.requests(billingContexts(ALT)).size());
		assertTrue("no context is asked for the other window's Character", h.server.requests(billingContexts(MAIN)).isEmpty());
		assertEquals(h.origin() + "/billing?purchase_context=6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44", h.browser.opened.get(opened));
	}

	// --- server bodies ----------------------------------------------------------

	private static String recommendations(String character)
	{
		return "/api/characters/" + character + "/recommendations";
	}

	private static String billingContexts(String character)
	{
		return "/api/characters/" + character + "/billing-contexts";
	}

	private static String quote(String character, int item)
	{
		return "/api/characters/" + character + "/quote/" + item;
	}

	/** The advice routes' 403 for an inactive Character, as character-inactive-response.json. */
	private static String inactiveBody(String character, String reason, int capacity, String notice) throws IOException
	{
		JsonObject body = new JsonParser().parse(fixture("character-inactive-response.json")).getAsJsonObject();
		JsonObject c = body.getAsJsonObject("character");
		c.addProperty("character_id", character);
		c.addProperty("access", reason);
		c.addProperty("slot_capacity", capacity);
		c.getAsJsonObject("access_decision").addProperty("reason", reason);
		c.add("billing_notice", notice == null ? com.google.gson.JsonNull.INSTANCE : new JsonParser().parse(notice));
		return body.toString();
	}

	/** recommendation-response.json served under {@code state} with {@code notice}, at the windows' horizon. */
	private static String served(String state, String notice) throws IOException
	{
		JsonObject body = new JsonParser().parse(fixture("recommendation-response.json")).getAsJsonObject();
		body.addProperty("horizon_minutes", TradeHorizonTier.M480.minutes());
		body.getAsJsonObject("access_decision").addProperty("state", state);
		body.add("billing_notice", new JsonParser().parse(notice));
		body.add("allowance", com.google.gson.JsonNull.INSTANCE);
		return body.toString();
	}

	/** recommendation-response-exhausted.json at the windows' horizon. */
	private static String exhaustedRecommendation() throws IOException
	{
		JsonObject body = new JsonParser().parse(fixture("recommendation-response-exhausted.json")).getAsJsonObject();
		body.addProperty("horizon_minutes", TradeHorizonTier.M480.minutes());
		return body.toString();
	}

	private static String exhaustedQuote(int itemId) throws IOException
	{
		JsonObject body = new JsonParser().parse(fixture("quote-response-exhausted.json")).getAsJsonObject();
		body.addProperty("item_id", itemId);
		return body.toString();
	}

	private static String freeQuote(int itemId) throws IOException
	{
		JsonObject body = new JsonParser().parse(fixture("quote-response.json")).getAsJsonObject();
		body.addProperty("item_id", itemId);
		return body.toString();
	}

	private static String servedWithoutFirstItem(String notice) throws IOException
	{
		JsonObject body = new JsonParser().parse(served("free", notice)).getAsJsonObject();
		body.getAsJsonArray("items").remove(0);
		return body.toString();
	}

	private static String servedQuote(int itemId, String notice) throws IOException
	{
		JsonObject body = new JsonParser().parse(fixture("quote-response.json")).getAsJsonObject();
		body.addProperty("item_id", itemId);
		body.add("billing_notice", new JsonParser().parse("{\"kind\":\"" + notice + "\",\"deadline_ms\":null}"));
		return body.toString();
	}

	private static String fixture(String name) throws IOException
	{
		try (InputStream in = AccessStatesTest.class.getResourceAsStream("/contract/" + name))
		{
			return new String(in.readAllBytes(), StandardCharsets.UTF_8);
		}
	}

	// --- driving ------------------------------------------------------------------

	private Window window(long accountHash, String name) throws Exception
	{
		Window w = new Window(accountHash, name, temp.newFolder().toPath());
		windows.add(w);
		return w;
	}

	private void connect() throws Exception
	{
		h.connectAndApprove(Phase.CONNECTED);
		feedViews();
	}

	private void feedViews() throws Exception
	{
		h.settle();
		while (fed < h.views.size())
		{
			SessionView view = h.views.get(fed++);
			for (Window w : windows)
			{
				w.view(view);
			}
		}
		flushEdt();
	}

	private interface Check
	{
		boolean holds() throws Exception;
	}

	private void await(Check check) throws Exception
	{
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		while (!check.holds())
		{
			if (System.nanoTime() > giveUp)
			{
				throw new AssertionError("never held; windows show " + describe());
			}
			h.work.runNext(Duration.ofMillis(10));
			feedViews();
		}
	}

	private void settleFor(Duration duration) throws Exception
	{
		long until = System.nanoTime() + duration.toNanos();
		while (System.nanoTime() < until)
		{
			h.work.runNext(Duration.ofMillis(10));
			feedViews();
		}
	}

	private String describe() throws Exception
	{
		List<String> out = new ArrayList<>();
		for (Window w : windows)
		{
			out.add(w.sidebarTitle() + " / " + w.card());
		}
		return out.toString();
	}

	private static void flushEdt() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> { });
	}

	private static Object defaultFor(Class<?> type)
	{
		if (type == boolean.class)
		{
			return false;
		}
		if (type == long.class)
		{
			return 0L;
		}
		return type.isPrimitive() ? (Object) 0 : null;
	}

	private static Object getFrom(Object target, String name) throws Exception
	{
		Class<?> type = target.getClass();
		while (true)
		{
			try
			{
				Field field = type.getDeclaredField(name);
				field.setAccessible(true);
				return field.get(target);
			}
			catch (NoSuchFieldException e)
			{
				type = type.getSuperclass();
				if (type == null)
				{
					throw e;
				}
			}
		}
	}

	/** One RuneLite window: its own plugin wiring, Sidebar, game stand-in and Offer Tracker on the shared session. */
	private final class Window
	{
		final QfaPlugin plugin = new QfaPlugin();
		final QfaPanel panel = new QfaPanel(() -> { }, window -> { }, tier -> { });
		final OfferTracker tracker;
		final ScheduledExecutorService sessionExecutor = Executors.newSingleThreadScheduledExecutor();
		final ScheduledExecutorService evidenceExecutor = Executors.newSingleThreadScheduledExecutor();
		final AtomicReference<GameState> gameState = new AtomicReference<>(GameState.LOGIN_SCREEN);

		Window(long accountHash, String name, Path evidence) throws Exception
		{
			Player player = (Player) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Player.class},
				(proxy, method, args) -> "getName".equals(method.getName()) ? name : defaultFor(method.getReturnType()));
			GrandExchangeOffer empty = (GrandExchangeOffer) Proxy.newProxyInstance(getClass().getClassLoader(),
				new Class<?>[] {GrandExchangeOffer.class}, (proxy, method, args) ->
					"getState".equals(method.getName()) ? GrandExchangeOfferState.EMPTY : defaultFor(method.getReturnType()));
			GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
			java.util.Arrays.fill(offers, empty);
			Client client = (Client) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Client.class},
				(proxy, method, args) -> {
					switch (method.getName())
					{
						case "getGameState": return gameState.get();
						case "getAccountHash": return accountHash;
						case "getUsername": return "";
						case "getWorldType": return EnumSet.of(WorldType.MEMBERS);
						case "getLocalPlayer": return player;
						case "getVarpValue": return 14;
						case "getGrandExchangeOffers": return offers;
						default: return defaultFor(method.getReturnType());
					}
				});
			QfaConfig config = (QfaConfig) Proxy.newProxyInstance(getClass().getClassLoader(),
				new Class<?>[] {QfaConfig.class}, (proxy, method, args) -> {
					switch (method.getName())
					{
						case "serverOrigin": return h.origin();
						case "tradeHorizonTier": return TradeHorizonTier.M480;
						default: return defaultFor(method.getReturnType());
					}
				});
			ClientThread immediate = new ClientThread()
			{
				@Override
				public void invokeLater(Runnable runnable)
				{
					runnable.run();
				}
			};
			tracker = new OfferTracker(client, null, GSON);
			tracker.configureAuthenticated(SessionHarness.pluginPath(evidence));
			tracker.setSlotReader((origin, userId, deviceId, listener) -> {
				OfferObservation.SlotsResponse response = new OfferObservation.SlotsResponse();
				response.slots = new ArrayList<>();
				for (int slot = 0; slot < 8; slot++)
				{
					OfferObservation.SlotOccupancy occupancy = new OfferObservation.SlotOccupancy();
					occupancy.slot = slot;
					occupancy.offers = new ArrayList<>();
					response.slots.add(occupancy);
				}
				listener.onSlots(response);
				return () -> { };
			});
			set("panel", panel);
			set("config", config);
			set("client", client);
			set("clientThread", immediate);
			set("offerTracker", tracker);
			set("pluginSession", h.session);
			set("sessionExecutor", sessionExecutor);
			set("evidenceExecutor", evidenceExecutor);
			set("apiClient", adviceOnlyApi());
			set("quoteCache", new QuoteCache(config));
			set("lastBuyPriceCache", new LastBuyPriceCache());
			set("geSearchSuggestion", new GeSearchSuggestion(client, immediate));
			set("browserLauncher", h.browser);
			readGold();
			set("currentGoldCount", 1_000_000L);
			call("startPersonalRecommendations");
			call("startPersonalQuotes");
			call("startPersonalPortfolio");
			call("startCharacterDetector");
			call("installSessionActions");
			flushEdt();
		}

		/** The real transport for detection, advice and billing contexts; the Portfolio reads answer nothing. */
		private FlipApiClient adviceOnlyApi()
		{
			return new FlipApiClient(h.http, new Gson())
			{
				@Override
				public void postDecision(PluginCredential credential, DecisionSubmission decision,
					DecisionAckCallback callback)
				{
				}

				@Override
				public void fetchLastBuyPrice(PluginCredential credential, int itemId, LastBuyPriceCallback callback)
				{
				}

				@Override
				public void fetchFlips(PluginCredential credential, FlipStatsCallback callback)
				{
				}

				@Override
				public void fetchSlots(PluginCredential credential, SlotsCallback callback)
				{
				}
			};
		}

		void logIn() throws Exception
		{
			fire(GameState.LOGGING_IN);
			fire(GameState.LOGGED_IN);
			call("settleMembershipSignal");
			call("refreshClientGeState");
			call("detectCharacterIfPending");
			flushEdt();
		}

		private void fire(GameState state) throws Exception
		{
			gameState.set(state);
			GameStateChanged event = new GameStateChanged();
			event.setGameState(state);
			plugin.onGameStateChanged(event);
			tracker.onGameStateChanged(event);
			flushEdt();
		}

		void view(SessionView view) throws Exception
		{
			Method onSessionView = QfaPlugin.class.getDeclaredMethod("onSessionView", SessionView.class);
			onSessionView.setAccessible(true);
			SwingUtilities.invokeAndWait(() -> {
				try
				{
					onSessionView.invoke(plugin, view);
				}
				catch (ReflectiveOperationException e)
				{
					throw new AssertionError(e);
				}
			});
		}

		/** A new logical Recommendation poll, as the idle timer or a Refresh would ask. */
		void poll() throws Exception
		{
			onEdt("fetchRecommendations");
		}

		Object personalQuote(int itemId) throws Exception
		{
			Method m = QfaPlugin.class.getDeclaredMethod("personalQuote", int.class, int.class);
			m.setAccessible(true);
			Object[] out = new Object[1];
			SwingUtilities.invokeAndWait(() -> {
				try
				{
					out[0] = m.invoke(plugin, itemId, TradeHorizonTier.M480.minutes());
				}
				catch (ReflectiveOperationException e)
				{
					throw new AssertionError(e);
				}
			});
			return out[0];
		}

		int pinnedItem() throws Exception
		{
			Object session = getFrom(plugin, "session");
			Method pinned = session.getClass().getDeclaredMethod("pinnedItemId");
			pinned.setAccessible(true);
			return (int) pinned.invoke(session);
		}

		/** The access revision of the newest answer the window accepted. */
		long adviceRevision() throws Exception
		{
			flushEdt();
			return ((AdviceMode) getFrom(plugin, "adviceMode")).revision();
		}

		int shortlistFirstItem() throws Exception
		{
			flushEdt();
			@SuppressWarnings("unchecked")
			List<ShortlistItem> items = (List<ShortlistItem>) getFrom(plugin, "currentItems");
			return items.isEmpty() ? -1 : items.get(0).getItemId();
		}

		String sidebarTitle() throws Exception
		{
			flushEdt();
			return ((JLabel) getFrom(panel, "messageTitle")).getText();
		}

		String sidebarBody() throws Exception
		{
			flushEdt();
			return ((JLabel) getFrom(panel, "messageBody")).getText().replaceAll("<[^>]*>", "");
		}

		List<String> sidebarRemedies() throws Exception
		{
			flushEdt();
			List<String> out = new ArrayList<>();
			for (JButton button : (JButton[]) getFrom(panel, "remedyButtons"))
			{
				if (button.isVisible())
				{
					out.add(button.getText());
				}
			}
			return out;
		}

		void pressSidebar(String label) throws Exception
		{
			for (JButton button : (JButton[]) getFrom(panel, "remedyButtons"))
			{
				if (button.isVisible() && button.getText().equals(label))
				{
					SwingUtilities.invokeAndWait(button::doClick);
					return;
				}
			}
			throw new AssertionError("no " + label + " remedy: " + sidebarRemedies());
		}

		boolean billingNoticeVisible() throws Exception
		{
			flushEdt();
			return ((JPanel) getFrom(panel, "billingNotice")).isVisible();
		}

		String billingNoticeText() throws Exception
		{
			flushEdt();
			return ((JLabel) getFrom(panel, "billingNoticeText")).getText().replaceAll("<[^>]*>", "");
		}

		List<String> card() throws Exception
		{
			List<String> texts = new ArrayList<>();
			SwingUtilities.invokeAndWait(() -> {
				try
				{
					collect((Container) getFrom(panel, "connectionCard"), texts);
				}
				catch (Exception e)
				{
					throw new AssertionError(e);
				}
			});
			return texts;
		}

		List<String> cardButtons() throws Exception
		{
			List<String> labels = new ArrayList<>();
			for (JButton button : buttons())
			{
				labels.add(button.getText());
			}
			return labels;
		}

		void pressCard(String label) throws Exception
		{
			for (JButton button : buttons())
			{
				if (button.getText().equals(label))
				{
					SwingUtilities.invokeAndWait(button::doClick);
					return;
				}
			}
			throw new AssertionError("no " + label + " button: " + cardButtons());
		}

		private List<JButton> buttons() throws Exception
		{
			List<JButton> found = new ArrayList<>();
			SwingUtilities.invokeAndWait(() -> {
				try
				{
					collectButtons((Container) getFrom(panel, "connectionCard"), found);
				}
				catch (Exception e)
				{
					throw new AssertionError(e);
				}
			});
			return found;
		}

		void close()
		{
			sessionExecutor.shutdownNow();
			evidenceExecutor.shutdownNow();
		}

		private void call(String method) throws Exception
		{
			Method m = QfaPlugin.class.getDeclaredMethod(method);
			m.setAccessible(true);
			m.invoke(plugin);
		}

		private void onEdt(String method) throws Exception
		{
			Method m = QfaPlugin.class.getDeclaredMethod(method);
			m.setAccessible(true);
			SwingUtilities.invokeAndWait(() -> {
				try
				{
					m.invoke(plugin);
				}
				catch (ReflectiveOperationException e)
				{
					throw new AssertionError(e);
				}
			});
		}

		/** The game's first inventory read: the coins are known. */
		@SuppressWarnings("unchecked")
		private void readGold() throws Exception
		{
			Field field = QfaPlugin.class.getDeclaredField("gameSession");
			field.setAccessible(true);
			((AtomicReference<GameSession>) field.get(plugin)).updateAndGet(GameSession::goldRead);
		}

		private void set(String name, Object value) throws Exception
		{
			Field field = QfaPlugin.class.getDeclaredField(name);
			field.setAccessible(true);
			field.set(plugin, value);
		}
	}

	private static void collectButtons(Container container, List<JButton> out)
	{
		for (Component child : container.getComponents())
		{
			if (!child.isVisible())
			{
				continue;
			}
			if (child instanceof JButton)
			{
				out.add((JButton) child);
			}
			else if (child instanceof Container)
			{
				collectButtons((Container) child, out);
			}
		}
	}

	private static void collect(Container container, List<String> out)
	{
		for (Component child : container.getComponents())
		{
			if (!child.isVisible())
			{
				continue;
			}
			if (child instanceof JLabel)
			{
				out.add(((JLabel) child).getText().replaceAll("<[^>]*>", "").trim());
			}
			else if (child instanceof Container)
			{
				collect((Container) child, out);
			}
		}
	}
}
