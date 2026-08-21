package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;

import com.flipcopilot.api.FlipApiClient;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import org.junit.Test;

/**
 * Verifies OfferPusher's in-memory queue/drain logic against a stub
 * FlipApiClient -- no real network calls, no WAL file involved (the queue
 * is fed directly, independent of OfferHistoryWal -- see class doc). Every
 * call here runs synchronously (Runnable::run as the callback executor,
 * with the stub client firing its callback inline), matching how
 * OfferTrackerTest exercises OfferTracker.
 */
public class OfferPusherTest
{
	@Test
	public void nothingQueued_doesNotCallTheClient()
	{
		StubApiClient client = new StubApiClient(true);
		OfferPusher pusher = new OfferPusher(client);

		pusher.drainPending(Runnable::run);

		assertEquals(0, client.callCount);
	}

	@Test
	public void success_removesExactlyTheSentEntries()
	{
		StubApiClient client = new StubApiClient(true);
		OfferPusher pusher = new OfferPusher(client);
		pusher.enqueue(entry("a"));
		pusher.enqueue(entry("b"));

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.callCount);
		assertEquals(2, client.lastBatch.size());

		// A second drain with nothing new enqueued must not call again.
		pusher.drainPending(Runnable::run);
		assertEquals(1, client.callCount);
	}

	@Test
	public void failure_leavesTheQueueIntactAndRetriesTheSameEntries()
	{
		StubApiClient client = new StubApiClient(false);
		OfferPusher pusher = new OfferPusher(client);
		pusher.enqueue(entry("a"));

		pusher.drainPending(Runnable::run);

		assertEquals(1, client.callCount);

		// Retrying should attempt the same (still-queued) entry again.
		pusher.drainPending(Runnable::run);
		assertEquals(2, client.callCount);
		assertEquals(1, client.lastBatch.size());
	}

	@Test
	public void success_notifiesTheListenerOnceThePushLanded()
	{
		StubApiClient client = new StubApiClient(true);
		OfferPusher pusher = new OfferPusher(client);
		int[] fired = {0};
		pusher.setOnBatchPushed(() -> fired[0]++);
		pusher.enqueue(entry("a"));

		pusher.drainPending(Runnable::run);

		assertEquals(1, fired[0]);
	}

	@Test
	public void failure_doesNotNotifyTheListener()
	{
		// The offers are still only in this queue, so anything derived from
		// them on the server cannot have changed -- telling a listener to go
		// look would just refetch the same numbers.
		StubApiClient client = new StubApiClient(false);
		OfferPusher pusher = new OfferPusher(client);
		int[] fired = {0};
		pusher.setOnBatchPushed(() -> fired[0]++);
		pusher.enqueue(entry("a"));

		pusher.drainPending(Runnable::run);

		assertEquals(0, fired[0]);
	}

	@Test
	public void entryEnqueuedWhileABatchIsInFlight_isNotLostAndIsNotResent()
	{
		// A client that never invokes its callback -- simulates a push
		// still in flight when a second entry is enqueued and a second
		// drain is attempted.
		StubApiClient client = new StubApiClient(null);
		OfferPusher pusher = new OfferPusher(client);
		pusher.enqueue(entry("a"));

		pusher.drainPending(Runnable::run);
		pusher.enqueue(entry("b"));
		pusher.drainPending(Runnable::run);

		assertEquals("a second drain while one is in flight must not issue another call",
			1, client.callCount);
		assertEquals(1, client.lastBatch.size());

		// Now let the in-flight push succeed, and confirm "b" (enqueued
		// after the batch was snapshotted) still gets sent on the next drain.
		client.fire(true);
		pusher.drainPending(Runnable::run);
		assertEquals(2, client.callCount);
		assertEquals("b", client.lastBatch.get(0).offer.uuid);
	}

	private static OfferHistoryWal.Entry entry(String uuid)
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = uuid;
		record.id = 554;
		record.buy = true;
		record.price = 5;
		record.state = "BOUGHT";
		record.completedAtMs = 1000L;
		return new OfferHistoryWal.Entry(554, "Fire rune", record);
	}

	/**
	 * {@code outcome}: {@code true} invokes {@code onSuccess} synchronously,
	 * {@code false} invokes {@code onFailure} synchronously, {@code null}
	 * invokes neither until {@link #fire} is called (simulates a push still
	 * in flight).
	 */
	private static class StubApiClient extends FlipApiClient
	{
		private final Boolean outcome;
		int callCount;
		List<OfferHistoryWal.Entry> lastBatch;
		private FlipApiClient.PushOffersCallback pendingCallback;

		StubApiClient(Boolean outcome)
		{
			super(null, null, null);
			this.outcome = outcome;
		}

		@Override
		public void pushOffers(List<OfferHistoryWal.Entry> batch, PushOffersCallback callback)
		{
			callCount++;
			lastBatch = new ArrayList<>(batch);
			if (Boolean.TRUE.equals(outcome))
			{
				callback.onSuccess();
			}
			else if (Boolean.FALSE.equals(outcome))
			{
				callback.onFailure(new IOException("simulated failure"));
			}
			else
			{
				pendingCallback = callback;
			}
		}

		void fire(boolean success)
		{
			if (success)
			{
				pendingCallback.onSuccess();
			}
			else
			{
				pendingCallback.onFailure(new IOException("simulated failure"));
			}
		}
	}
}
