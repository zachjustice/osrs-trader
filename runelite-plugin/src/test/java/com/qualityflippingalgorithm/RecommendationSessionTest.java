package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.google.gson.Gson;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;

/**
 * Covers the skip-set and pin rules. Deliberately no QfaPlugin, no
 * RuneLite Client -- RecommendationSession is Swing/RuneLite-free by design
 * (see its own class comment) so this stays a plain unit test, same style
 * as ui/StatsLedgerTest.java and highlight/BreakEvenTest.java.
 */
public class RecommendationSessionTest
{
	private static final Gson GSON = new Gson();

	private static ShortlistItem item(int itemId)
	{
		return GSON.fromJson("{\"item_id\":" + itemId + ",\"name\":\"Item " + itemId + "\",\"buy\":100,\"sell\":110,"
			+ "\"qty\":50,\"net_unit\":8.5,\"e_profit\":425,\"score\":1000,\"insta_buy\":110,\"insta_sell\":98,"
			+ "\"last_buy_price\":null,\"last_sell_price\":null,\"full_qty\":200,\"remaining_buy_limit\":1000}",
			ShortlistItem.class);
	}

	private static ItemQuote quote(int itemId, String rejected)
	{
		return GSON.fromJson("{\"item_id\":" + itemId + ",\"name\":\"Item " + itemId + "\",\"buy\":90,\"sell\":95,"
			+ "\"qty\":10,\"net_unit\":4.0,\"e_profit\":40,\"score\":300,\"rejected\":" + gsonString(rejected) + ","
			+ "\"insta_buy\":95,\"insta_sell\":88,\"last_buy_price\":null,\"last_sell_price\":null,"
			+ "\"full_qty\":10,\"remaining_buy_limit\":500}", ItemQuote.class);
	}

	private static String gsonString(String s)
	{
		return s == null ? "null" : "\"" + s + "\"";
	}

	@Test
	public void chosenAlternativeTracksItsRecommendationThroughReorderAndLoss()
	{
		RecommendationSession session = new RecommendationSession();
		ShortlistItem a = item(12);
		ShortlistItem b = item(123);
		List<ShortlistItem> initial = List.of(a, b);
		session.applyResponse(initial, 50L);
		assertTrue(session.select(b, initial));
		session.closePreview();
		ShortlistItem refreshed = item(123);
		List<ShortlistItem> reordered = List.of(refreshed, a);
		session.applyResponse(reordered, 51L);
		assertSame(refreshed, session.pin().item);
		assertFalse(session.select(b, reordered));
		assertEquals(RecommendationSession.Outcome.DROPPED, session.applyResponse(List.of(a), 52L));
		assertTrue(session.select(a, List.of(a)));
		session.applyPinQuote(123, quote(123, null));
		assertSame(a, session.pin().item);
		assertEquals(Long.valueOf(52), session.pendingDecision().sourceId);
		assertTrue(session.skipIds().isEmpty());
		session.startNewSession();
		assertFalse(session.select(a, List.of(a)));
	}

	// -- applyResponse: adopting the first item when nothing is pinned --

	@Test
	public void firstResponseAdoptsTheFirstItemAsThePin()
	{
		RecommendationSession session = new RecommendationSession();
		ShortlistItem first = item(1);
		ShortlistItem second = item(2);

		RecommendationSession.Outcome outcome = session.applyResponse(Arrays.asList(first, second));

		assertEquals(RecommendationSession.Outcome.NEW_PIN, outcome);
		assertEquals(1, session.pinnedItemId());
		assertSame(first, session.pin().item);
	}

	@Test
	public void anEmptyFirstResponseLeavesNothingPinned()
	{
		RecommendationSession session = new RecommendationSession();

		RecommendationSession.Outcome outcome = session.applyResponse(Collections.emptyList());

		assertEquals(RecommendationSession.Outcome.EMPTY, outcome);
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
	}

	// -- applyResponse: refreshing the pin in place --

	@Test
	public void aResponseThatStillHasThePinnedItemUpdatesItInPlace()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));

		ShortlistItem refreshed = item(1); // same id, a fresh object -- as a second poll would deserialize
		RecommendationSession.Outcome outcome = session.applyResponse(Arrays.asList(refreshed, item(2)));

		assertEquals(RecommendationSession.Outcome.UPDATED_IN_PLACE, outcome);
		assertEquals(1, session.pinnedItemId());
		assertSame(refreshed, session.pin().item);
	}

	// -- applyResponse: the item on screen survives a response
	// that no longer contains it --

	@Test
	public void theItemOnScreenSurvivesAResponseThatNoLongerContainsIt()
	{
		RecommendationSession session = new RecommendationSession();
		ShortlistItem pinned = item(1);
		session.applyResponse(Collections.singletonList(pinned));

		// A fresh score run no longer includes item 1 at all.
		RecommendationSession.Outcome outcome = session.applyResponse(Collections.singletonList(item(2)));

		assertEquals(RecommendationSession.Outcome.DROPPED, outcome);
		// The pin itself, and its last known numbers, are untouched -- the
		// card must not go blank or jump to item 2 on its own.
		assertEquals(1, session.pinnedItemId());
		assertSame(pinned, session.pin().item);
	}

	@Test
	public void aDroppedItemsNumbersAndReasonComeFromTheOnDemandQuoteOnceItLands()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));
		session.applyResponse(Collections.singletonList(item(2))); // item 1 drops out

		ItemQuote freshQuote = quote(1, "min_net_margin");
		session.applyPinQuote(1, freshQuote);

		assertEquals("min_net_margin", session.pin().quote.getRejected());
		assertEquals(1, session.pinnedItemId());
	}

	@Test
	public void anOnDemandQuoteForAnItemThatIsNoLongerPinnedIsDropped()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));
		session.skip(); // pin moves on (to nothing, here) before the quote for item 1 lands

		session.applyPinQuote(1, quote(1, "coverage"));

		assertNull(session.pin());
	}

	// -- skip: a skip adds an ID to the skip set and re-queries --

	@Test
	public void skipAddsThePinnedItemToTheSkipSet()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(561)));

		session.skip();

		assertTrue(session.skipIds().contains(561));
	}

	@Test
	public void skipClearsThePinSoTheNextResponseAdoptsItsFirstItem()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Arrays.asList(item(1), item(2)));

		session.skip();
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());

		// The next request would carry skip=1, so a real server response
		// would no longer include item 1 -- simulated here directly.
		RecommendationSession.Outcome outcome = session.applyResponse(Collections.singletonList(item(2)));

		assertEquals(RecommendationSession.Outcome.NEW_PIN, outcome);
		assertEquals(2, session.pinnedItemId());
	}

	@Test
	public void skippingWithNothingPinnedDoesNotAddToTheSkipSet()
	{
		RecommendationSession session = new RecommendationSession();

		session.skip();

		assertTrue(session.skipIds().isEmpty());
	}

	@Test
	public void theSkipSetAccumulatesAcrossMultipleSkips()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Arrays.asList(item(1), item(2), item(3)));

		session.skip(); // skips 1, pin -> nothing yet
		session.applyResponse(Arrays.asList(item(2), item(3))); // pin adopts 2
		session.skip(); // skips 2

		List<Integer> skipped = new java.util.ArrayList<>(session.skipIds());
		Collections.sort(skipped);
		assertEquals(Arrays.asList(1, 2), skipped);
	}

	// -- startNewSession: the skip set clears at login; a world hop must
	// NOT clear it (the world-hop half of this rule is
	// QfaPlugin.isNewLogin, covered in QfaPluginTest --
	// this covers what a real login DOES do to the session once
	// QfaPlugin decides to call it) --

	@Test
	public void startNewSessionClearsTheSkipSetAndThePin()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));
		session.skip(); // skip set now holds {1}
		session.applyResponse(Collections.singletonList(item(2))); // pin -> 2

		session.startNewSession();

		assertTrue(session.skipIds().isEmpty());
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
		assertNull(session.pin());
	}

	// -- The trade-horizon tier switch.
	// QfaPlugin.selectTradeHorizonTier drops the whole showing
	// session by calling startNewSession(), so what a tier switch does to the
	// skip set and the pin is exactly what these cover. Written as its own
	// test rather than leaning on the login one above because the two are
	// separate product decisions that happen to share a call: a login clears
	// the skips because it is a new sitting, a tier switch clears them
	// because a skip answered "not this item, at the old deadline". --

	@Test
	public void switchingTradeHorizonTierClearsTheSkipSetAndThePin()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Arrays.asList(item(1), item(2)));
		session.skip(); // skip set now holds {1}; skip() also unpins
		session.applyResponse(Collections.singletonList(item(2))); // pin -> 2
		assertTrue(session.skipIds().contains(1));
		assertEquals(2, session.pinnedItemId());

		// What selectTradeHorizonTier does to the session.
		session.startNewSession();

		assertTrue(session.skipIds().isEmpty());
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
		assertNull(session.pin());
	}

	// -- The request-generation guard. A response requested under the
	// previous tier must not be applied to the new one: it carries the wrong
	// numbers and, worse, the wrong run id for a decision post. --

	@Test
	public void generationIsStableAcrossEverythingButANewSession()
	{
		RecommendationSession session = new RecommendationSession();
		long requested = session.generation();

		session.applyResponse(Arrays.asList(item(1), item(2)));
		session.skip();
		session.clearPin();
		session.applyResponse(Collections.singletonList(item(2)));

		// A skip, a refresh, and a plain poll all leave the session in place,
		// so their responses must still be applied -- only a session restart
		// invalidates one.
		assertEquals(requested, session.generation());
	}

	@Test
	public void everyNewSessionGetsItsOwnGeneration()
	{
		RecommendationSession session = new RecommendationSession();
		long first = session.generation();
		session.startNewSession();
		long second = session.generation();
		session.startNewSession();

		// Two switches in a row must not land back on a generation a response
		// still in flight was captured under.
		assertNotEquals(first, second);
		assertNotEquals(first, session.generation());
		assertNotEquals(second, session.generation());
	}

	// -- clearPin: the auto-advance-on-buy-confirmed case, distinct from
	// skip() in that it must NOT touch the skip set (the item isn't being
	// rejected, the operator is buying it) --

	@Test
	public void clearPinDoesNotTouchTheSkipSet()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));

		session.clearPin();

		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
		assertFalse(session.skipIds().contains(1));
	}

	// -- pendingDecision: record what the operator does -- the numbers a POST
	// /api/decisions call should carry, resolved from whatever is actually
	// driving the card right now --

	private static ItemQuote quoteWithNoPlan(int itemId)
	{
		return GSON.fromJson("{\"item_id\":" + itemId + ",\"name\":\"Item " + itemId + "\",\"buy\":null,\"sell\":null,"
			+ "\"qty\":null,\"net_unit\":null,\"e_profit\":null,\"score\":null,\"rejected\":\"coverage\","
			+ "\"insta_buy\":null,\"insta_sell\":null,\"last_buy_price\":null,\"last_sell_price\":null,"
			+ "\"full_qty\":null,\"remaining_buy_limit\":0}", ItemQuote.class);
	}

	@Test
	public void pendingDecisionIsNullWhenNothingIsPinned()
	{
		RecommendationSession session = new RecommendationSession();

		assertNull(session.pendingDecision());
	}

	@Test
	public void pendingDecisionResolvesFromThePinnedShortlistItem()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(561)));

		RecommendationSession.PendingDecision pending = session.pendingDecision();

		assertEquals(561, pending.itemId);
		assertEquals(100, pending.buy);
		assertEquals(110, pending.sell);
		assertEquals(50, pending.qty);
		assertEquals(8.5, pending.netUnit, 0.0001);
	}

	@Test
	public void pendingDecisionResolvesFromTheOnDemandQuoteAfterTheItemDrops()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));
		session.applyResponse(Collections.singletonList(item(2))); // item 1 drops out
		session.applyPinQuote(1, quote(1, "min_net_margin"));

		RecommendationSession.PendingDecision pending = session.pendingDecision();

		assertEquals(1, pending.itemId);
		assertEquals(90, pending.buy);
		assertEquals(95, pending.sell);
		assertEquals(10, pending.qty);
		assertEquals(4.0, pending.netUnit, 0.0001);
	}

	@Test
	public void pendingDecisionIsNullWhenTheDroppedItemsOnDemandQuoteHasNoPlan()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));
		session.applyResponse(Collections.singletonList(item(2))); // item 1 drops out
		session.applyPinQuote(1, quoteWithNoPlan(1));

		// Never post fabricated numbers -- no pending decision beats a wrong one.
		assertNull(session.pendingDecision());
	}

	@Test
	public void pendingDecisionMustBeResolvedBeforeSkipClearsThePin()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(561)));

		// Resolved BEFORE skip(), as doSkip() in QfaPlugin must do.
		RecommendationSession.PendingDecision pending = session.pendingDecision();
		assertEquals(561, pending.itemId);

		session.skip();

		// Resolving it AFTER skip() would silently lose the numbers -- this
		// documents exactly why the caller must capture it first.
		assertNull(session.pendingDecision());
	}

	@Test
	public void pendingDecisionMustBeResolvedBeforeClearPinRunsForAnAccept()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(561)));

		RecommendationSession.PendingDecision pending = session.pendingDecision();
		assertEquals(561, pending.itemId);
		assertEquals(100, pending.buy);

		session.clearPin(); // the auto-advance-on-buy-confirmed path

		assertNull(session.pendingDecision());
	}

	// -- sourceId: the saved Recommendation whose numbers the card shows, so a
	// Decision can echo it --

	@Test
	public void aPinnedItemRemembersTheRecommendationThatShowedItsNumbers()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)), 42L);

		assertEquals(Long.valueOf(42), session.pendingDecision().sourceId);

		session.applyResponse(Collections.singletonList(item(1)), 43L);
		assertEquals("refreshed in place: the newer Recommendation shows the numbers now",
			Long.valueOf(43), session.pendingDecision().sourceId);
	}

	@Test
	public void aDroppedItemKeepsTheRecommendationItsOnScreenNumbersCameFrom()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)), 42L);

		session.applyResponse(Collections.singletonList(item(2)), 43L);

		assertEquals("the card still shows 42's numbers, so a Decision names 42",
			Long.valueOf(42), session.pendingDecision().sourceId);
	}

	@Test
	public void authenticatedEmptyResultClearsAnOldPinEvenWhenSlotsAreFull()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)), 42L);
		assertEquals(RecommendationSession.Outcome.EMPTY,
			session.applyResponse(Collections.emptyList(), 43L));
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());
		assertNull(session.pendingDecision());
	}

	@Test
	public void aLocalResponseHasNoSourceAndAClearedPinForgetsIt()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)));
		assertNull(session.pendingDecision().sourceId);

		session.applyResponse(Collections.singletonList(item(1)), 9L);
		session.clearPin();
		session.applyResponse(Collections.singletonList(item(1)));
		assertNull(session.pendingDecision().sourceId);
	}

	// -- Pin: one immutable value per transition, so a reader that captured
	// it never mixes one answer's item with another's source or quote --

	@Test
	public void eachTransitionPublishesOneCompletePin()
	{
		RecommendationSession session = new RecommendationSession();
		ShortlistItem first = item(1);
		session.applyResponse(Collections.singletonList(first), 42L);
		RecommendationSession.Pin fresh = session.pin();
		assertPin(fresh, RecommendationSession.Pin.Stage.LISTED, first, 42L, null);

		ShortlistItem refreshed = item(1);
		session.applyResponse(Collections.singletonList(refreshed), 43L);
		RecommendationSession.Pin updated = session.pin();
		assertPin(updated, RecommendationSession.Pin.Stage.LISTED, refreshed, 43L, null);

		session.applyResponse(Collections.singletonList(item(2)), 44L);
		RecommendationSession.Pin dropped = session.pin();
		assertPin(dropped, RecommendationSession.Pin.Stage.DROPPED, refreshed, 43L, null);

		ItemQuote q = quote(1, "coverage");
		session.applyPinQuote(1, q);
		RecommendationSession.Pin requoted = session.pin();
		assertPin(requoted, RecommendationSession.Pin.Stage.REQUOTED, refreshed, 43L, q);

		session.clearPin();
		assertNull(session.pin());
		assertEquals(RecommendationSession.NO_ITEM, session.pinnedItemId());

		// Every earlier capture still reads as it was published.
		assertPin(fresh, RecommendationSession.Pin.Stage.LISTED, first, 42L, null);
		assertPin(updated, RecommendationSession.Pin.Stage.LISTED, refreshed, 43L, null);
		assertPin(dropped, RecommendationSession.Pin.Stage.DROPPED, refreshed, 43L, null);
		assertPin(requoted, RecommendationSession.Pin.Stage.REQUOTED, refreshed, 43L, q);
	}

	@Test
	public void aCapturedPinResolvesItsOwnDecisionAcrossLaterUpdates()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)), 42L);
		RecommendationSession.Pin shown = session.pin();

		session.applyResponse(Collections.singletonList(item(2)), 43L);
		session.applyPinQuote(1, quote(1, "coverage"));
		session.accept();
		session.applyResponse(Collections.singletonList(item(2)), 44L);

		RecommendationSession.PendingDecision pending = shown.pendingDecision();
		assertEquals(1, pending.itemId);
		assertEquals(100, pending.buy);
		assertEquals(Long.valueOf(42), pending.sourceId);
		assertEquals("the session itself moved on to the next answer's item",
			2, session.pinnedItemId());
		assertEquals(Long.valueOf(44), session.pendingDecision().sourceId);
	}

	@Test
	public void aRequotedPinKeepsTheRecommendationOfItsListedNumbers()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)), 42L);
		session.applyResponse(Collections.singletonList(item(2)), 43L);
		session.applyPinQuote(1, quote(1, "min_net_margin"));

		RecommendationSession.PendingDecision pending = session.pendingDecision();
		assertEquals("the Quote's numbers", 90, pending.buy);
		assertEquals(Long.valueOf(42), pending.sourceId);

		session.applyResponse(Collections.singletonList(item(3)), 44L);
		assertSame("a further drop keeps the landed Quote",
			RecommendationSession.Pin.Stage.REQUOTED, session.pin().stage);
		assertEquals(Long.valueOf(42), session.pendingDecision().sourceId);
	}

	@Test
	public void aQuoteLandingAfterThePinIsListedAgainIsDropped()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)), 42L);
		session.applyResponse(Collections.singletonList(item(2)), 43L);
		ShortlistItem relisted = item(1);
		session.applyResponse(Collections.singletonList(relisted), 44L);

		session.applyPinQuote(1, quote(1, "coverage"));

		assertPin(session.pin(), RecommendationSession.Pin.Stage.LISTED, relisted, 44L, null);
		assertEquals(Long.valueOf(44), session.pendingDecision().sourceId);
	}

	@Test
	public void aRefreshReplacesARequotedPinWithTheListedNumbers()
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(Collections.singletonList(item(1)), 42L);
		session.applyResponse(Collections.singletonList(item(2)), 43L);
		session.applyPinQuote(1, quote(1, "coverage"));

		ShortlistItem relisted = item(1);
		assertEquals(RecommendationSession.Outcome.UPDATED_IN_PLACE,
			session.applyResponse(Collections.singletonList(relisted), 45L));

		assertPin(session.pin(), RecommendationSession.Pin.Stage.LISTED, relisted, 45L, null);
		assertEquals(100, session.pendingDecision().buy);
	}

	@Test
	public void skipAcceptAndResetEachClearThePin()
	{
		RecommendationSession session = new RecommendationSession();
		Runnable[] clears = {session::skip, session::accept, session::startNewSession,
			session::exhaust, session::deactivate, session::clearPin};
		for (Runnable clear : clears)
		{
			session.applyResponse(Collections.singletonList(item(1)), 42L);
			session.applyResponse(Collections.singletonList(item(2)), 43L);
			session.applyPinQuote(1, quote(1, "coverage"));
			assertSame(RecommendationSession.Pin.Stage.REQUOTED, session.pin().stage);

			clear.run();

			assertNull(session.pin());
			assertNull(session.pendingDecision());
		}
	}

	private static void assertPin(RecommendationSession.Pin pin, RecommendationSession.Pin.Stage stage,
		ShortlistItem item, Long sourceId, ItemQuote quote)
	{
		assertSame(stage, pin.stage);
		assertEquals(item.getItemId(), pin.itemId);
		assertSame(item, pin.item);
		assertEquals(sourceId, pin.sourceId);
		assertSame(quote, pin.quote);
	}
}
