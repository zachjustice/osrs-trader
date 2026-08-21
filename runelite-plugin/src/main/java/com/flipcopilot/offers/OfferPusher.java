package com.flipcopilot.offers;

import com.flipcopilot.api.FlipApiClient;
import java.io.IOException;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Deque;
import java.util.List;
import java.util.concurrent.Executor;
import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;

/**
 * Turns finished offer events into a push queue for `flip web`'s
 * `/api/offers`, closing the staleness window a purely file-based sync
 * (the plugin writes `trades.json`, the server only re-imports it on
 * startup or a manual "Refresh") otherwise leaves open between a trade
 * finishing and the server knowing about it.
 *
 * Deliberately an in-memory queue fed directly by the caller ({@link
 * OfferTracker#appendWal} enqueues each entry as it's written to the WAL;
 * {@link OfferTracker#loadModel} enqueues whatever the crash-recovery WAL
 * replay finds) rather than something that re-derives "what's pending" by
 * re-reading the WAL file. The WAL file is a separate durability layer that
 * {@link OfferTracker} truncates on its own schedule (compaction) --
 * coupling this queue's state to that file's current contents would mean a
 * truncation this class doesn't know about silently invalidates it. The
 * queue does not survive a crash or plugin restart, and doesn't need to:
 * the server upserts by uuid, so re-pushing an entry it already accepted is
 * a harmless no-op, and anything lost from memory is re-enqueued from the
 * WAL's own replay at the next `register()`. This class exists purely to
 * avoid resending entries the server has already acknowledged, not to
 * guarantee exactly-once delivery.
 *
 * Every method here must only ever be called already running on {@link
 * OfferTracker}'s single-threaded write executor -- {@code pending} and
 * {@code pushInFlight} are touched with no synchronization of their own,
 * relying on that confinement (including from the OkHttp callback, which
 * runs on its own dispatcher thread and must hop back via the {@code
 * callbackExecutor} passed to {@link #drainPending}).
 */
@Slf4j
@Singleton
public class OfferPusher
{
	private final FlipApiClient apiClient;

	private final Deque<OfferHistoryWal.Entry> pending = new ArrayDeque<>();
	private boolean pushInFlight;

	/**
	 * Fired after the server has accepted a batch -- the moment those offers
	 * are readable through `flip web`'s own endpoints, which is what the
	 * Sidebar's Stats card waits for before it refetches the flip log.
	 * Deliberately not fired on a failed push: the offers are still only in
	 * this queue then, so a refetch would return the same numbers.
	 *
	 * volatile because it is set once from the client thread at plugin
	 * startup while everything else here is confined to the write executor.
	 */
	private volatile Runnable onBatchPushed;

	/** @param listener run on the write executor after each accepted batch; null clears it. */
	public void setOnBatchPushed(Runnable listener)
	{
		this.onBatchPushed = listener;
	}

	@Inject
	public OfferPusher(FlipApiClient apiClient)
	{
		this.apiClient = apiClient;
	}

	/** Queue one entry for push. */
	void enqueue(OfferHistoryWal.Entry entry)
	{
		pending.addLast(entry);
	}

	/** Queue a batch, in order -- {@link OfferTracker#loadModel}'s crash-recovery replay. */
	void enqueueAll(List<OfferHistoryWal.Entry> entries)
	{
		pending.addAll(entries);
	}

	/**
	 * POSTs everything currently queued as one batch, removing exactly what
	 * was sent once the server confirms it. A no-op if nothing is queued or
	 * a push is already in flight -- the next trigger (another enqueue, the
	 * periodic retry, or the next login) picks up wherever this one left
	 * off, including anything enqueued while this batch was in flight.
	 */
	void drainPending(Executor callbackExecutor)
	{
		if (pushInFlight || pending.isEmpty())
		{
			return;
		}

		List<OfferHistoryWal.Entry> batch = new ArrayList<>(pending);
		pushInFlight = true;
		apiClient.pushOffers(batch, new FlipApiClient.PushOffersCallback()
		{
			@Override
			public void onSuccess()
			{
				callbackExecutor.execute(() -> {
					// Only the entries actually sent -- more may have been
					// enqueued (always at the tail) while this batch was in
					// flight, and must survive to the next drain.
					for (int i = 0; i < batch.size(); i++)
					{
						pending.pollFirst();
					}
					pushInFlight = false;
					Runnable listener = onBatchPushed;
					if (listener != null)
					{
						listener.run();
					}
				});
			}

			@Override
			public void onFailure(IOException e)
			{
				log.debug("Offer push failed, will retry: {}", e.toString());
				callbackExecutor.execute(() -> pushInFlight = false);
			}
		});
	}
}
