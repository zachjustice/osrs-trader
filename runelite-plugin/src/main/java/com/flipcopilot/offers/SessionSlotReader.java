package com.flipcopilot.offers;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.PluginSession;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.ServerOrigin;
import com.flipcopilot.auth.SessionAuthorization;
import java.io.IOException;
import java.time.Duration;
import java.util.concurrent.Executor;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * {@code GET .../slots} under the Plugin session, for login reconciliation.
 * An attempt goes out only while the session is connected as exactly the
 * partition's origin, Account and Linked device and detection has named the
 * logged-in Character, and its answer applies only while that session is
 * still current; otherwise it counts as a failure.
 * Failures back off from {@link #FIRST_RETRY_MS} to {@link #MAX_RETRY_MS},
 * or wait out a 429's {@code Retry-After}. A 401 goes to
 * {@link PluginSession#reportUnauthorized}, which renews the connection in
 * place, and a 403 pauses the session; either way the next attempts wait
 * without sending until the same Account and device are connected again, then
 * read under the verified successor. The Offer Tracker cancels the read when a
 * renewal ends the binding instead.
 *
 * <p>Detection usually resolves a few ticks after the login transition that
 * starts the read, so the first attempt often fails the gate. {@link
 * #characterDetected} then replaces the waiting retry with an immediate
 * attempt, so the server's view reaches reconciliation promptly instead of
 * after the backoff.
 *
 * <p>Each attempt is numbered, and only the current one may answer, fail or
 * schedule the next. A retry timer whose cancel lost the race to its dispatch,
 * or a callback arriving after its attempt was settled, does nothing.
 */
public final class SessionSlotReader implements SlotReader
{
	private static final Logger log = LoggerFactory.getLogger(SessionSlotReader.class);

	public static final long FIRST_RETRY_MS = 5_000;
	public static final long MAX_RETRY_MS = 120_000;
	static final long DEFAULT_RETRY_AFTER_SECONDS = 60;

	private final FlipApiClient api;
	private final PluginSession session;
	private final Executor clientThread;
	private final Scheduler scheduler;
	private volatile Read live;

	/**
	 * @param clientThread RuneLite's client thread, where every answer lands
	 * @param scheduler    fires the background retries
	 */
	public SessionSlotReader(FlipApiClient api, PluginSession session, Executor clientThread, Scheduler scheduler)
	{
		this.api = api;
		this.session = session;
		this.clientThread = clientThread;
		this.scheduler = scheduler;
	}

	@Override
	public Scheduler.Cancellable read(String origin, String userId, String deviceId, Listener listener)
	{
		Read read = new Read(ServerOrigin.parse(origin).toString(), userId, deviceId, listener);
		live = read;
		read.attempt(0);
		return read::cancel;
	}

	/**
	 * Detection has named a Character. A live read waiting out a retry
	 * attempts again now, from the first backoff step; a read that is
	 * cancelled, finished or already attempting is left alone. Safe from any
	 * thread: the read checks the session itself.
	 */
	public void characterDetected()
	{
		Read read = live;
		if (read != null)
		{
			read.retryNow();
		}
	}

	private final class Read
	{
		private final String origin;
		private final String userId;
		private final String deviceId;
		private final Listener listener;
		private volatile boolean cancelled;
		private volatile boolean answered;
		// Guarded by this.
		private long backoffMs = FIRST_RETRY_MS;
		private Scheduler.Cancellable retry;
		private int current;

		Read(String origin, String userId, String deviceId, Listener listener)
		{
			this.origin = origin;
			this.userId = userId;
			this.deviceId = deviceId;
			this.listener = listener;
		}

		private synchronized boolean owns(int attempt)
		{
			return !cancelled && !answered && attempt == current;
		}

		void attempt(int attempt)
		{
			synchronized (this)
			{
				if (!owns(attempt))
				{
					return;
				}
				retry = null;
			}
			SessionAuthorization authorization = session.authorization();
			if (authorization == null || !origin.equals(authorization.origin().toString())
				|| !userId.equals(authorization.identity().userId())
				|| !deviceId.equals(authorization.identity().deviceId())
				|| api.detectedCharacter() == null)
			{
				failed(attempt, 0);
				return;
			}
			try
			{
				api.fetchSlots(authorization.credential(), new FlipApiClient.SlotsCallback()
				{
					@Override
					public void onSuccess(OfferObservation.SlotsResponse view)
					{
						if (!session.isCurrent(authorization))
						{
							failed(attempt, 0);
							return;
						}
						synchronized (Read.this)
						{
							if (!owns(attempt))
							{
								return;
							}
							answered = true;
						}
						clientThread.execute(() -> {
							if (!cancelled)
							{
								listener.onSlots(view);
							}
						});
					}

					@Override
					public void onFailure(IOException failure)
					{
						failedWith(attempt, authorization, failure);
					}
				});
			}
			catch (RuntimeException e)
			{
				failedWith(attempt, authorization, new IOException(e));
			}
		}

		private void failedWith(int attempt, SessionAuthorization authorization, IOException failure)
		{
			if (!owns(attempt))
			{
				return;
			}
			long atLeastMs = 0;
			if (failure instanceof TransportException)
			{
				TransportException transport = (TransportException) failure;
				switch (transport.kind())
				{
					case AUTHENTICATION:
						session.reportUnauthorized(authorization);
						break;
					case SCOPE:
						session.reportForbidden(authorization);
						break;
					case RATE_LIMITED:
						long seconds = transport.retryAfterSeconds() >= 0
							? transport.retryAfterSeconds() : DEFAULT_RETRY_AFTER_SECONDS;
						atLeastMs = seconds * 1000;
						break;
					default:
						break;
				}
			}
			log.info("Slot read failed; adoption and departures wait for a retry: {}", failure.toString());
			failed(attempt, atLeastMs);
		}

		/**
		 * The retry is scheduled before the failure is reported, so whoever
		 * handles the report on the client thread already sees it.
		 */
		private void failed(int attempt, long atLeastMs)
		{
			synchronized (this)
			{
				if (!owns(attempt))
				{
					return;
				}
				long delay = Math.max(backoffMs, atLeastMs);
				backoffMs = Math.min(backoffMs * 2, MAX_RETRY_MS);
				int next = ++current;
				retry = scheduler.schedule(() -> attempt(next), Duration.ofMillis(delay));
			}
			clientThread.execute(() -> {
				if (!cancelled)
				{
					listener.onFailure();
				}
			});
		}

		void retryNow()
		{
			int next;
			synchronized (this)
			{
				if (cancelled || answered || retry == null)
				{
					return;
				}
				retry.cancel();
				retry = null;
				backoffMs = FIRST_RETRY_MS;
				next = ++current;
			}
			attempt(next);
		}

		void cancel()
		{
			synchronized (this)
			{
				cancelled = true;
				if (retry != null)
				{
					retry.cancel();
					retry = null;
				}
			}
		}
	}
}
