package com.qualityflippingalgorithm;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import org.junit.Test;

public class FetchStateTest
{
	@Test
	public void anIdleFetchMayGoOut()
	{
		FetchState fetch = new FetchState();
		assertTrue(fetch.ready(0));
		assertTrue(fetch.request(0));
		assertFalse(fetch.inFlight());
	}

	@Test
	public void requestsWhileInFlightQueueExactlyOneRerun()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket ticket = fetch.begin(0);
		assertFalse("in flight: nothing new goes out", fetch.request(0));
		assertFalse(fetch.request(0));
		assertFalse(fetch.ready(0));

		assertTrue(fetch.settle(ticket));
		assertTrue("one rerun was queued", fetch.takeRerun());
		assertFalse("and only one", fetch.takeRerun());
	}

	@Test
	public void aNewFlightDropsTheQueuedRerun()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket first = fetch.begin(0);
		fetch.request(0);
		fetch.settle(first);
		FetchState.Ticket second = fetch.begin(0);
		fetch.settle(second);
		assertFalse("the rerun went out as the second flight", fetch.takeRerun());
	}

	@Test
	public void noRerunWithoutARequestInFlight()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket ticket = fetch.begin(0);
		fetch.settle(ticket);
		assertFalse(fetch.takeRerun());
	}

	@Test
	public void aFailureBacksOffUntilItsTime()
	{
		FetchState fetch = new FetchState();
		fetch.settle(fetch.begin(0));
		fetch.fail(1_000);
		assertTrue(fetch.failed());
		assertFalse(fetch.request(999));
		assertFalse("a held request queues no rerun", fetch.takeRerun());
		assertTrue(fetch.request(1_000));
		assertTrue("still failed until a success", fetch.failed());

		fetch.settle(fetch.begin(1_000));
		fetch.succeed();
		assertFalse(fetch.failed());
		assertTrue(fetch.ready(0));
	}

	@Test
	public void aHoldIsNotAFailure()
	{
		FetchState fetch = new FetchState();
		fetch.hold(Long.MAX_VALUE);
		assertFalse(fetch.failed());
		assertFalse(fetch.ready(Long.MAX_VALUE - 1));
	}

	@Test
	public void aStaleEpochsReplyIsIgnored()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket old = fetch.begin(0);
		fetch.request(0);
		fetch.reset();
		assertTrue(fetch.stale(old));
		assertFalse("reset drops the flight", fetch.inFlight());
		assertFalse("and its queued rerun", fetch.takeRerun());

		FetchState.Ticket current = fetch.begin(0);
		assertFalse(fetch.stale(current));
		assertFalse("the old reply settles nothing", fetch.settle(old));
		assertTrue("the current flight is still out", fetch.inFlight());
		assertTrue(fetch.settle(current));
	}

	@Test
	public void aNullTicketNeverSettlesAnIdleOrActiveFlight()
	{
		FetchState fetch = new FetchState();
		assertFalse("null cannot settle while idle", fetch.settle(null));
		fetch.hold(1);
		assertFalse("a refused claim cannot settle", fetch.settle(fetch.begin(0)));

		FetchState.Ticket ticket = fetch.begin(1);
		assertNotNull(ticket);
		assertFalse("null cannot settle an active flight", fetch.settle(null));
		assertTrue("the active flight remains", fetch.inFlight());
		assertTrue(fetch.settle(ticket));
	}

	@Test
	public void aReplySettlesOnlyOnce()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket first = fetch.begin(0);
		assertTrue(fetch.settle(first));
		FetchState.Ticket second = fetch.begin(0);
		assertFalse("an answered flight cannot settle the next one", fetch.settle(first));
		assertTrue(fetch.inFlight());
		assertTrue(fetch.settle(second));
	}

	@Test
	public void resetClearsBackoffAndFailure()
	{
		FetchState fetch = new FetchState();
		fetch.fail(Long.MAX_VALUE);
		fetch.reset();
		assertFalse(fetch.failed());
		assertTrue(fetch.ready(0));
	}

	@Test
	public void aSecondBeginCannotReplaceTheFlight()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket first = fetch.begin(0);
		assertNotNull(first);
		fetch.request(0);
		assertNull("one flight at a time", fetch.begin(0));
		assertTrue("the first flight is still out", fetch.settle(first));
		assertTrue("the refused begin kept the queued rerun", fetch.takeRerun());
	}

	@Test
	public void aBeginDuringAHoldClaimsNothing()
	{
		FetchState fetch = new FetchState();
		fetch.fail(1_000);
		assertNull(fetch.begin(999));
		assertFalse(fetch.inFlight());
		assertNotNull("the hold ends at its time", fetch.begin(1_000));

		FetchState held = new FetchState();
		held.hold(Long.MAX_VALUE);
		assertNull(held.begin(Long.MAX_VALUE - 1));
		held.reset();
		assertNotNull("a reset lifts the hold", held.begin(0));
	}

	@Test
	public void aQueuedRerunGoesOutInTheSameEpoch()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket first = fetch.begin(0);
		fetch.request(0);
		fetch.settle(first);
		fetch.succeed();
		assertTrue(fetch.takeRerun());
		FetchState.Ticket rerun = fetch.begin(0);
		assertNotNull(rerun);
		assertFalse(fetch.stale(rerun));
		assertTrue(fetch.settle(rerun));
	}
}
