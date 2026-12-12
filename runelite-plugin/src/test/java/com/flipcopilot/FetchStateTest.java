package com.flipcopilot;

import static org.junit.Assert.assertFalse;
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
		FetchState.Ticket ticket = fetch.begin();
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
		FetchState.Ticket first = fetch.begin();
		fetch.request(0);
		fetch.settle(first);
		FetchState.Ticket second = fetch.begin();
		fetch.settle(second);
		assertFalse("the rerun went out as the second flight", fetch.takeRerun());
	}

	@Test
	public void noRerunWithoutARequestInFlight()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket ticket = fetch.begin();
		fetch.settle(ticket);
		assertFalse(fetch.takeRerun());
	}

	@Test
	public void aFailureBacksOffUntilItsTime()
	{
		FetchState fetch = new FetchState();
		fetch.settle(fetch.begin());
		fetch.fail(1_000);
		assertTrue(fetch.failed());
		assertFalse(fetch.request(999));
		assertFalse("a held request queues no rerun", fetch.takeRerun());
		assertTrue(fetch.request(1_000));
		assertTrue("still failed until a success", fetch.failed());

		fetch.settle(fetch.begin());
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
		FetchState.Ticket old = fetch.begin();
		fetch.request(0);
		fetch.reset();
		assertTrue(fetch.stale(old));
		assertFalse("reset drops the flight", fetch.inFlight());
		assertFalse("and its queued rerun", fetch.takeRerun());

		FetchState.Ticket current = fetch.begin();
		assertFalse(fetch.stale(current));
		assertFalse("the old reply settles nothing", fetch.settle(old));
		assertTrue("the current flight is still out", fetch.inFlight());
		assertTrue(fetch.settle(current));
	}

	@Test
	public void aReplySettlesOnlyOnce()
	{
		FetchState fetch = new FetchState();
		FetchState.Ticket first = fetch.begin();
		assertTrue(fetch.settle(first));
		FetchState.Ticket second = fetch.begin();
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
}
