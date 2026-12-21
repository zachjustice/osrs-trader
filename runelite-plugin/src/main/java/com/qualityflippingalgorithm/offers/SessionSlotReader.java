package com.qualityflippingalgorithm.offers;

import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.PluginSession;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.auth.ServerOrigin;
import com.qualityflippingalgorithm.auth.SessionAuthorization;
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
	 * checking the gate remembers detection in case the gate misses it.
	 * An outstanding fetch is left alone. Safe from any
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

	private enum Phase { WAITING, CHECKING, DETECTED, FETCHING, FAILING, ANSWERED, CANCELLED }

	private final class Read
	{
		private final String origin;
		private final String userId;
		private final String deviceId;
		private final Listener listener;
		private volatile Phase phase = Phase.WAITING;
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

		private synchronized boolean owns(int attempt, Phase expected)
		{
			return phase == expected && attempt == current;
		}

		void attempt(int attempt)
		{
			synchronized (this)
			{
				if (!owns(attempt, Phase.WAITING))
				{
					return;
				}
				phase = Phase.CHECKING;
				retry = null;
			}
			SessionAuthorization authorization = session.authorization();
			if (authorization == null || !origin.equals(authorization.origin().toString())
				|| !userId.equals(authorization.identity().userId())
				|| !deviceId.equals(authorization.identity().deviceId()))
			{
				failed(attempt, 0);
				return;
			}
			boolean detected = api.detectedCharacter() != null;
			synchronized (this)
			{
				if (phase == Phase.CANCELLED)
				{
					return;
				}
				if (detected)
				{
					phase = Phase.FETCHING;
				}
			}
			if (!detected)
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
						boolean valid = session.isCurrent(authorization);
						synchronized (Read.this)
						{
							if (!owns(attempt, Phase.FETCHING))
							{
								return;
							}
							phase = valid ? Phase.ANSWERED : Phase.FAILING;
						}
						if (!valid)
						{
							failed(attempt, 0);
							return;
						}
						clientThread.execute(() -> {
							if (phase != Phase.CANCELLED)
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
			synchronized (this)
			{
				if (!owns(attempt, Phase.FETCHING))
				{
					return;
				}
				phase = Phase.FAILING;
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
			log.info("Slot read failed; adoption and departures wait for a retry: {}", TransportException.category(failure));
			failed(attempt, atLeastMs);
		}

		/**
		 * The retry is scheduled before the failure is reported, so whoever
		 * handles the report on the client thread already sees it.
		 */
		private void failed(int attempt, long atLeastMs)
		{
			boolean retryDetection;
			synchronized (this)
			{
				if (phase == Phase.CANCELLED || attempt != current)
				{
					return;
				}
				retryDetection = phase == Phase.DETECTED;
				phase = Phase.WAITING;
				current++;
				if (!retryDetection)
				{
					long delay = Math.max(backoffMs, atLeastMs);
					backoffMs = Math.min(backoffMs * 2, MAX_RETRY_MS);
					int next = current;
					retry = scheduler.schedule(() -> attempt(next), Duration.ofMillis(delay));
				}
				else
				{
					backoffMs = FIRST_RETRY_MS;
				}
			}
			if (retryDetection)
			{
				attempt(attempt + 1);
				return;
			}
			clientThread.execute(() -> {
				if (owns(attempt + 1, Phase.WAITING))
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
				if (phase == Phase.CHECKING)
				{
					phase = Phase.DETECTED;
					return;
				}
				if (phase != Phase.WAITING || retry == null)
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
				phase = Phase.CANCELLED;
				if (retry != null)
				{
					retry.cancel();
					retry = null;
				}
			}
		}
	}
}
