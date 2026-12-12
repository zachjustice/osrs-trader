package com.flipcopilot;

import com.flipcopilot.api.CharacterDetection;
import com.flipcopilot.api.CharacterDetectionRequest;
import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.PluginSession;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.SessionAuthorization;
import java.io.IOException;
import java.time.Duration;
import java.util.concurrent.Executor;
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
 * and a refresh that fails changes neither: the operator keeps the last good
 * answer. The
 * request's {@code toString} omits the account hash, so nothing here can log
 * it.
 *
 * <b>Failures.</b> 401 goes to {@link PluginSession#reportUnauthorized} and
 * 403 to {@link PluginSession#reportForbidden}; the next connected view sends
 * the observation again. A 429, 503, other 5xx or network failure retries
 * after its Retry-After or {@link #RETRY_DELAY_MS}, at most
 * {@link #MAX_ATTEMPTS} sends per observation. Any other refusal is not
 * retried: the same observation would be refused again.
 *
 * <b>Threads.</b> Safe from any thread. Every {@link Listener} call is queued
 * on {@code ui} while the lock is held, so the card sees answers and clears in
 * the order they were decided.
 */
public final class CharacterDetector
{
	private static final Logger log = LoggerFactory.getLogger(CharacterDetector.class);

	static final long RETRY_DELAY_MS = 15_000;
	static final int MAX_ATTEMPTS = 3;

	/** Receives the card's Character on {@code ui}. */
	public interface Listener
	{
		/** The server's answer for the logged-in Character, or null when the card should name none. */
		void onDetection(@Nullable CharacterDetection detection);
	}

	private final FlipApiClient api;
	private final PluginSession session;
	private final Executor ui;
	private final Scheduler scheduler;
	private final Listener listener;

	private final Object lock = new Object();
	@Nullable
	private CharacterDetectionRequest observed;
	/** The binding the observation was last sent under; another one sends it again. */
	@Nullable
	private String binding;
	/**
	 * Reset by every new observation, logout and binding; a reply sent before
	 * then is dropped. An answer, or a refusal a retry cannot change, holds it
	 * until the next reset. Nothing here reads a clock: the only hold is for
	 * good, so {@link #send} checks it at time 0.
	 */
	private final FetchState detection = new FetchState();
	private int attempts;
	@Nullable
	private Runnable refreshSuccess;
	@Nullable
	private Scheduler.Cancellable retry;

	public CharacterDetector(FlipApiClient api, PluginSession session, Executor ui, Scheduler scheduler,
		Listener listener)
	{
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
				show(null);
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
			show(null);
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
		String now = auth.origin().url() + "|" + auth.identity().userId() + "|" + auth.identity().deviceId();
		if (!now.equals(binding))
		{
			binding = now;
			restart();
			show(null);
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
		if (observed == null || !detection.ready(0) || attempts >= MAX_ATTEMPTS)
		{
			return;
		}
		CharacterDetectionRequest request = observed;
		FetchState.Ticket sent = detection.begin();
		attempts++;
		try
		{
			api.detectCharacter(auth.credential(), request, new FlipApiClient.CharacterDetectionCallback()
			{
				@Override
				public void onSuccess(CharacterDetection detection)
				{
					received(auth, sent, detection);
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
			detection.settle(sent);
			detection.hold(Long.MAX_VALUE);
			log.warn("character detection not sent: {}", e.getMessage());
		}
	}

	private void received(SessionAuthorization auth, FetchState.Ticket sent, CharacterDetection answer)
	{
		synchronized (lock)
		{
			if (!detection.settle(sent))
			{
				return;
			}
			if (!session.isCurrent(auth))
			{
				// A renewal replaced the bearer; ask again under the successor.
				attempts--;
				send();
				return;
			}
			detection.hold(Long.MAX_VALUE);
			if (answer.character() != null)
			{
				api.setDetectedCharacter(new DetectedCharacter(answer.character().characterId(), observed.recordingKey()));
			}
			else
			{
				// A refresh found the link gone; nothing may stay scoped to it.
				api.clearDetectedCharacter();
			}
			if (refreshSuccess != null)
			{
				ui.execute(refreshSuccess);
				refreshSuccess = null;
			}
			show(answer);
		}
	}

	private void refused(SessionAuthorization auth, FetchState.Ticket sent, IOException failure)
	{
		report(auth, failure);
		synchronized (lock)
		{
			if (!detection.settle(sent))
			{
				return;
			}
			if (isSessionStop(failure))
			{
				// The session renews or pauses; its next connected view asks again.
				attempts--;
				return;
			}
			long delay = retryDelayMs(failure);
			if (delay < 0)
			{
				detection.hold(Long.MAX_VALUE);
				log.warn("character detection refused: {}", failure.getClass().getSimpleName());
				return;
			}
			if (attempts >= MAX_ATTEMPTS)
			{
				return;
			}
			retry = scheduler.schedule(() -> {
				synchronized (lock)
				{
					if (detection.stale(sent))
					{
						return;
					}
					retry = null;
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
		detection.reset();
		refreshSuccess = null;
		attempts = 0;
		if (retry != null)
		{
			retry.cancel();
			retry = null;
		}
	}

	private void show(@Nullable CharacterDetection detection)
	{
		ui.execute(() -> listener.onDetection(detection));
	}
}
