package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.PluginSession;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.auth.SessionAuthorization;
import com.qualityflippingalgorithm.auth.SessionView;
import java.io.IOException;
import java.time.Duration;
import java.util.concurrent.Executor;
import java.util.function.LongSupplier;
import javax.annotation.Nullable;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * Reports the Character logged in to the ordinary game to the connected
 * Account ({@code POST /api/character-detections}) and hands the server's
 * answer to the Connection card.
 *
 * <b>When.</b> The plugin calls {@link #observe} once per validated login with
 * what the game showed; the observation is sent now if an Account is
 * connected, else as soon as one is ({@link #sessionChanged}). Each
 * observation is answered once per bound origin, Account and Linked device: a
 * renewal of the same binding sends nothing, another binding sends it again.
 * A pause ends display authorization, so even automatic recovery of the
 * same binding must verify the Character again.
 * {@link #logout} (the game's login screen) forgets it. The website can change
 * an answered observation's link or access (confirming the Character,
 * assigning it a slot) without the game noticing, so {@link #refresh} asks
 * again for the same observation; nothing else would until the next login.
 *
 * <b>What it holds.</b> Only the last observation and whether it was answered.
 * The credential, the Linked device and the Plugin session hold no current
 * Character: two RuneLite windows on one installation may each report their
 * own. A linked Character, assigned or inactive, goes to this window's
 * {@link FlipApiClient}, which sends every Portfolio request under it: its
 * Offers are recorded and delivered whatever its access, and advice routes
 * say for themselves when it has none. A new observation, logout or binding
 * clears it first, so nothing is sent under the previous login. A refresh
 * keeps the card and the scoped Character until its answer replaces them,
 * and a failed check signals an outage while retaining the last good
 * answer. A response becomes the Portfolio target only on delivery to
 * the Sidebar. A second refresh can retire it in the UI queue. The
 * access revision dates from dispatch so a slow refresh cannot override
 * newer advice for the same Character. The request's {@code toString} omits
 * the account hash, so nothing here can log it.
 *
 * <b>Failures.</b> 401 goes to {@link PluginSession#reportUnauthorized} and
 * 403 to {@link PluginSession#reportForbidden}; the next connected view sends
 * the observation again. A 429 holds even a manual check until Retry-After
 * (or {@link #RETRY_DELAY_MS} when absent). A network failure or 5xx
 * schedules the default delay but allows an immediate manual check.
 * Automatic attempts stop at {@link #MAX_ATTEMPTS}. Any other refusal
 * waits for a manual check or a new observation.
 *
 * <b>Send state.</b> One {@link Send} value owns the current flight and the
 * retry deadline: ready (nothing out, waiting for a bearer), sending,
 * backoff until its timer, or settled until a reset. A renewal of the same
 * binding sends only from ready, so it never cuts a backoff short. Each
 * transition replaces the value, and a reply or timer acts only while the
 * value it was issued for is current, so a late one never settles a later
 * flight.
 *
 * <b>Threads.</b> Safe from any thread. Every {@link Listener} call is queued
 * on {@code ui} while the lock is held. A queued answer is delivered only
 * while its observation epoch and verified Account binding are still current,
 * including an in-place renewal of that binding.
 */
public final class CharacterDetector
{
	private static final Logger log = LoggerFactory.getLogger(CharacterDetector.class);

	static final long RETRY_DELAY_MS = 15_000;
	static final int MAX_ATTEMPTS = 3;

	/** Receives the card's Character on {@code ui}. */
	public interface Listener
	{
		/** Retire the old display and close its personal gate before changing the Portfolio target. */
		default void beforeDetection(CharacterDetection detection)
		{
		}

		/** A check failed for the current observation. Keep any earlier answer. */
		default void onUnavailable()
		{
		}

		/** The answer and binding, or both null to clear the card. Order access by send time. */
		void onDetection(@Nullable CharacterDetection detection, @Nullable String checkedBinding, long revision);
	}

	private final FlipApiClient api;
	private final PluginSession session;
	private final Executor ui;
	private final Scheduler scheduler;
	private final Listener listener;
	private final LongSupplier accessRevision;

	private enum Phase
	{
		/** Nothing out; sends once a bearer allows. Also where a 401 or 403 leaves it for the next connected view. */
		READY,
		SENDING,
		/** A manual check can replace the automatic retry. */
		BACKOFF,
		/** Even a manual check waits for the server's deadline. */
		RATE_LIMITED,
		/** Answered, refused for good or out of attempts, until the next reset. */
		SETTLED
	}

	/** Where the observation's send stands; compared by identity, so a late reply or timer matches no successor. */
	private static final class Send
	{
		final Phase phase;
		/** The timer that releases a backoff or rate limit. */
		@Nullable
		Scheduler.Cancellable retry;

		Send(Phase phase)
		{
			this.phase = phase;
		}
	}

	private final Object lock = new Object();
	@Nullable
	private CharacterDetectionRequest observed;
	/** The binding the observation was last sent under; another one sends it again. */
	private long bindingEpoch = -1;
	/** A new observation, logout or binding retires the previous send and its timer. */
	private Send state = new Send(Phase.READY);
	private int attempts;
	/** Invalidates queued UI deliveries when the observation or binding is retired. */
	private long observationEpoch;
	@Nullable
	private Runnable refreshSuccess;

	public CharacterDetector(FlipApiClient api, PluginSession session, Executor ui, Scheduler scheduler,
		LongSupplier accessRevision, Listener listener)
	{
		this.accessRevision = accessRevision;
		this.api = api;
		this.session = session;
		this.ui = ui;
		this.scheduler = scheduler;
		this.listener = listener;
	}

	/** The game shows {@code request}'s Character after a validated ordinary-world login. */
	public void observe(CharacterDetectionRequest request)
	{
		synchronized (lock)
		{
			boolean sameCharacter = request.sameCharacter(observed);
			observed = request;
			restart();
			if (!sameCharacter)
			{
				clearDisplay();
			}
			send();
		}
	}

	/**
	 * The website may have changed the logged-in Character's link or access:
	 * asks again for the current observation, keeping the card until the new
	 * answer arrives. An answer still in flight is dropped, since it may
	 * predate the change. Nothing is sent while no Character is observed.
	 */
	public void refresh()
	{
		refresh(() -> {});
	}

	/** Calls success on the UI executor after the current refresh is answered. */
	public void refresh(Runnable success)
	{
		synchronized (lock)
		{
			if (observed == null)
			{
				return;
			}
			if (state.phase == Phase.RATE_LIMITED)
			{
				// Start the latest requested check at the existing deadline, even
				// if the last automatic attempt used up the previous budget.
				attempts = 0;
				refreshSuccess = success;
				return;
			}
			reset();
			refreshSuccess = success;
			send();
		}
	}

	/** The game left for the login screen: no Character is in the game to report. */
	public void logout()
	{
		synchronized (lock)
		{
			observed = null;
			restart();
			clearDisplay();
		}
	}

	/** Keep the login observation for recovery, but retire the previous answer. */
	void paused()
	{
		synchronized (lock)
		{
			restart();
		}
	}

	/**
	 * The session moved. A newly bound origin, Account or Linked device clears
	 * the card's Character and is told about the observation; a renewal of the
	 * same binding changes nothing.
	 */
	public void sessionChanged()
	{
		synchronized (lock)
		{
			SessionAuthorization auth = session.authorization();
			if (auth != null)
			{
				rebind(auth);
				send();
			}
		}
	}

	private void rebind(SessionAuthorization auth)
	{
		if (auth.bindingEpoch() != bindingEpoch)
		{
			bindingEpoch = auth.bindingEpoch();
			restart();
			clearDisplay();
		}
	}

	private void send()
	{
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			return;
		}
		rebind(auth);
		if (observed == null || state.phase != Phase.READY || attempts >= MAX_ATTEMPTS)
		{
			return;
		}
		CharacterDetectionRequest request = observed;
		long revision = accessRevision.getAsLong();
		Send sent = new Send(Phase.SENDING);
		state = sent;
		attempts++;
		try
		{
			api.detectCharacter(auth.credential(), request, new FlipApiClient.CharacterDetectionCallback()
			{
				@Override
				public void onSuccess(CharacterDetection detection)
				{
					received(auth, sent, detection, revision);
				}

				@Override
				public void onFailure(IOException e)
				{
					refused(auth, sent, e);
				}
			});
		}
		catch (IllegalArgumentException e)
		{
			state = new Send(Phase.SETTLED);
			deliver(auth, listener::onUnavailable);
			log.warn("character detection not sent: {}", e.getMessage());
		}
	}

	private void received(SessionAuthorization auth, Send sent, CharacterDetection answer, long revision)
	{
		synchronized (lock)
		{
			if (state != sent)
			{
				return;
			}
			if (!session.isCurrent(auth))
			{
				retryWithSuccessor();
				return;
			}
			state = new Send(Phase.SETTLED);
			Runnable refreshed = refreshSuccess;
			refreshSuccess = null;
			show(answer, auth, refreshed, revision);
		}
	}

	/** A superseded request cannot settle this observation. Wait for the connected view if necessary. */
	private void retryWithSuccessor()
	{
		attempts--;
		state = new Send(Phase.READY);
		send();
	}

	private void refused(SessionAuthorization auth, Send sent, IOException failure)
	{
		report(auth, failure);
		synchronized (lock)
		{
			if (state != sent)
			{
				return;
			}
			long delay = retryDelayMs(failure);
			if (isSessionStop(failure) || !session.isCurrent(auth))
			{
				if (delay < 0)
				{
					retryWithSuccessor();
					return;
				}
				// Keep the deadline, including Retry-After, without reporting a
				// superseded request as an outage of the renewed connection.
				attempts--;
			}
			else
			{
				deliver(auth, listener::onUnavailable);
			}
			if (delay < 0)
			{
				state = new Send(Phase.SETTLED);
				log.warn("character detection refused: {}", failure.getClass().getSimpleName());
				return;
			}
			boolean limited = failure instanceof TransportException
				&& ((TransportException) failure).kind() == TransportException.Kind.RATE_LIMITED;
			if (attempts >= MAX_ATTEMPTS && !limited)
			{
				state = new Send(Phase.SETTLED);
				return;
			}
			Send backoff = new Send(limited ? Phase.RATE_LIMITED : Phase.BACKOFF);
			state = backoff;
			backoff.retry = scheduler.schedule(() -> {
				synchronized (lock)
				{
					if (state != backoff)
					{
						return;
					}
					state = new Send(attempts >= MAX_ATTEMPTS ? Phase.SETTLED : Phase.READY);
					send();
				}
			}, Duration.ofMillis(delay));
		}
	}

	private void report(SessionAuthorization auth, IOException failure)
	{
		if (!(failure instanceof TransportException))
		{
			return;
		}
		TransportException.Kind kind = ((TransportException) failure).kind();
		if (kind == TransportException.Kind.AUTHENTICATION)
		{
			session.reportUnauthorized(auth);
		}
		else if (kind == TransportException.Kind.SCOPE)
		{
			session.reportForbidden(auth);
		}
	}

	private static boolean isSessionStop(IOException failure)
	{
		if (!(failure instanceof TransportException))
		{
			return false;
		}
		TransportException.Kind kind = ((TransportException) failure).kind();
		return kind == TransportException.Kind.AUTHENTICATION || kind == TransportException.Kind.SCOPE;
	}

	/** How long to wait before sending again, or -1 for a refusal a retry cannot change. */
	private static long retryDelayMs(IOException failure)
	{
		if (!(failure instanceof TransportException))
		{
			return RETRY_DELAY_MS;
		}
		TransportException transport = (TransportException) failure;
		switch (transport.kind())
		{
			case RATE_LIMITED:
				return transport.retryAfterSeconds() >= 0 ? transport.retryAfterSeconds() * 1000 : RETRY_DELAY_MS;
			case UNAVAILABLE:
			case SERVER:
				return RETRY_DELAY_MS;
			default:
				return -1;
		}
	}

	private void restart()
	{
		api.clearDetectedCharacter();
		reset();
	}

	/** Forgets every send for the observation; a reply sent before this is dropped. */
	private void reset()
	{
		if (state.retry != null)
		{
			state.retry.cancel();
		}
		state = new Send(Phase.READY);
		observationEpoch++;
		refreshSuccess = null;
		attempts = 0;
	}

	private void clearDisplay()
	{
		show(null, null, null, accessRevision.getAsLong());
	}

	private void show(@Nullable CharacterDetection detection, @Nullable SessionAuthorization checked,
		@Nullable Runnable refreshed, long revision)
	{
		String checkedBinding = checked == null ? null : SessionView.displayBinding(checked);
		deliver(checked, () -> {
			if (detection != null)
			{
				// The same guard must protect both the label and the target of personal requests.
				listener.beforeDetection(detection);
				if (detection.character() == null)
				{
					api.clearDetectedCharacter();
				}
				else
				{
					api.setDetectedCharacter(new DetectedCharacter(
						detection.character().characterId(), observed.recordingKey()));
				}
			}
			if (refreshed != null)
			{
				refreshed.run();
			}
			listener.onDetection(detection, checkedBinding, revision);
		});
	}

	private void deliver(@Nullable SessionAuthorization checked, Runnable callback)
	{
		long epoch = observationEpoch;
		ui.execute(() -> {
			synchronized (lock)
			{
				if (epoch == observationEpoch && (checked == null || session.isCurrentBinding(checked)))
				{
					callback.run();
				}
			}
		});
	}
}
