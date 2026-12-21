package com.qualityflippingalgorithm;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;

import com.qualityflippingalgorithm.ViewingQuote.Key;
import com.qualityflippingalgorithm.ViewingQuote.Phase;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.google.gson.Gson;
import org.junit.Test;

public class ViewingQuoteTest
{
	private static final Key RUNE_8H = new Key(554, 480, 1, 500);
	private static final Key RUNE_1H = new Key(554, 60, 1, 500);
	private static final Key RUNE_8H_LATER = new Key(554, 480, 2, 500);
	private static final Key LOGS_8H = new Key(1511, 480, 1, 500);

	private static ItemQuote quote(int itemId, int buy)
	{
		return new Gson().fromJson("{\"item_id\":" + itemId + ",\"name\":\"x\",\"buy\":" + buy
			+ ",\"sell\":" + (buy + 10) + ",\"qty\":5}", ItemQuote.class);
	}

	@Test
	public void aLookupIsShownOnlyForTheKeyItWasAskedUnder()
	{
		ViewingQuote view = ViewingQuote.CLOSED.open(RUNE_8H);
		assertEquals(Phase.LOADING, view.phase());

		ItemQuote q = quote(554, 100);
		view = view.publish(RUNE_8H, q, null);
		assertEquals(Phase.READY, view.phase());
		assertSame(q, view.quoteFor(RUNE_8H));
		assertNull("another horizon for the same item", view.quoteFor(RUNE_1H));
		assertNull("a later context generation", view.quoteFor(RUNE_8H_LATER));
		assertNull("another item", view.quoteFor(LOGS_8H));
		assertNull("nothing is open", view.quoteFor(null));
	}

	@Test
	public void aLookupPendingAcrossAHorizonOrItemChangeIsDropped()
	{
		for (Key next : new Key[]{RUNE_1H, RUNE_8H_LATER, LOGS_8H})
		{
			ViewingQuote view = ViewingQuote.CLOSED.open(RUNE_8H).open(next);
			assertEquals(Phase.LOADING, view.phase());

			ViewingQuote after = view.publish(RUNE_8H, quote(554, 100), null);
			assertSame("the old lookup lands after " + next, view, after);
			assertNull(after.quoteFor(next));
			assertNull(after.failureFor(next));
		}
		ViewingQuote closed = ViewingQuote.CLOSED.publish(RUNE_8H, quote(554, 100), null);
		assertSame("a lookup landing after the screen closed", ViewingQuote.CLOSED, closed);
	}

	@Test
	public void movingToAnotherKeyDropsTheOldQuote()
	{
		ViewingQuote ready = ViewingQuote.CLOSED.open(RUNE_8H).publish(RUNE_8H, quote(554, 100), null);

		ViewingQuote switched = ready.open(RUNE_1H);
		assertEquals(Phase.LOADING, switched.phase());
		assertNull(switched.quoteFor(RUNE_1H));
		assertEquals(Phase.LOADING, switched.open(RUNE_8H).phase());
	}

	@Test
	public void theSameInputsKeepTheLastGoodQuote()
	{
		ItemQuote q = quote(554, 100);
		ViewingQuote ready = ViewingQuote.CLOSED.open(RUNE_8H).publish(RUNE_8H, q, null);
		assertSame("reopening the same key changes nothing", ready, ready.open(RUNE_8H));

		ViewingQuote stale = ready.publish(RUNE_8H, null, PersonalQuotes.Failure.UNREACHABLE);
		assertEquals(Phase.STALE, stale.phase());
		assertSame(q, stale.quoteFor(RUNE_8H));
		assertNull("the last good Quote shows instead of the failure", stale.failureFor(RUNE_8H));

		ItemQuote fresh = quote(554, 105);
		ViewingQuote refreshed = stale.publish(RUNE_8H, fresh, null);
		assertEquals(Phase.READY, refreshed.phase());
		assertSame(fresh, refreshed.quoteFor(RUNE_8H));
	}

	@Test
	public void aFailureWithNothingGoodIsUnavailableAndNoAnswerKeepsLoading()
	{
		ViewingQuote loading = ViewingQuote.CLOSED.open(RUNE_8H);
		assertSame("no answer yet", loading, loading.publish(RUNE_8H, null, null));

		ViewingQuote failed = loading.publish(RUNE_8H, null, PersonalQuotes.Failure.REFUSED);
		assertEquals(Phase.UNAVAILABLE, failed.phase());
		assertEquals(PersonalQuotes.Failure.REFUSED, failed.failureFor(RUNE_8H));
		assertNull(failed.failureFor(RUNE_1H));
		assertNull(failed.quoteFor(RUNE_8H));

		ItemQuote q = quote(554, 100);
		assertSame("a later Quote clears the failure", q, failed.publish(RUNE_8H, q, null).quoteFor(RUNE_8H));
	}

	@Test
	public void aQuoteForAnotherItemIsNotPublished()
	{
		ViewingQuote loading = ViewingQuote.CLOSED.open(RUNE_8H);
		assertSame(loading, loading.publish(RUNE_8H, quote(1511, 100), null));
	}

	@Test
	public void closingDropsEverything()
	{
		ViewingQuote ready = ViewingQuote.CLOSED.open(RUNE_8H).publish(RUNE_8H, quote(554, 100), null);
		assertSame(ViewingQuote.CLOSED, ready.close());
		assertEquals(Phase.CLOSED, ViewingQuote.CLOSED.phase());
		assertNull(ViewingQuote.CLOSED.quoteFor(RUNE_8H));
	}
}
