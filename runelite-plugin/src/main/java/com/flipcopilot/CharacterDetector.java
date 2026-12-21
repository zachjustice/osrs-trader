package com.flipcopilot;

import com.flipcopilot.api.CharacterDetection;
import com.flipcopilot.api.CharacterDetectionRequest;
import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.PluginSession;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.SessionAuthorization;
import com.flipcopilot.auth.SessionView;
import java.io.IOException;
import java.time.Duration;
import java.util.Objects;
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
		/** The answer and its verified binding, or both null when the card should name none. */
		void onDetection(@Nullable CharacterDetection detection, @Nullable String checkedBinding);
	}

	private final FlipApiClient api;
	private final PluginSession session;
	private final Executor ui;
	private final Scheduler scheduler;
	private final Listener listener;

	private enum Phase
	{
		/** Nothing out; sends once a bearer allows. Also where a 401 or 403 leaves it for the next connected view. */
		READY,
		SENDING,
		/** Waits for its retry timer; nothing else sends. */
		BACKOFF,
		/** Answered, refused for good or out of attempts, until the next reset. */
		SETTLED
	}

	/** Where the observation's send stands; compared by identity, so a late reply or timer matches no successor. */
	private static final class Send
	{
		final Phase phase;
		/** The timer that ends a {@link Phase#BACKOFF}. */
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
	@Nullable
	private String binding;
	/** Replaced by every transition; every new observation, logout, binding and refresh resets it to ready. */
	private Send state = new Send(Phase.READY);
	private int attempts;
	/** Invalidates queued UI deliveries when the observation or binding is retired. */
	private long observationEpoch;
	@Nullable
	private Runnable refreshSuccess;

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
		String now = bindingOf(auth);
		if (!now.equals(binding))
		{
			binding = now;
			restart();
			show(null);
		}
	}

	private static String bindingOf(SessionAuthorization auth)
	{
		return auth.origin() + "|" + auth.identity().userId() + "|" + auth.identity().deviceId();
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
			state = new Send(Phase.SETTLED);
			log.warn("character detection not sent: {}", e.getMessage());
		}
	}

	private void received(SessionAuthorization auth, Send sent, CharacterDetection answer)
	{
		synchronized (lock)
		{
			if (state != sent)
			{
				return;
			}
			if (!session.isCurrent(auth))
			{
				// A renewal replaced the bearer; ask again under the successor.
				attempts--;
				state = new Send(Phase.READY);
				send();
				return;
			}
			state = new Send(Phase.SETTLED);
			if (answer.character() != null)
			{
				api.setDetectedCharacter(new DetectedCharacter(answer.character().characterId(), observed.recordingKey()));
			}
			else
			{
				// A refresh found the link gone; nothing may stay scoped to it.
				api.clearDetectedCharacter();
			}
			Runnable refreshed = refreshSuccess;
			refreshSuccess = null;
			show(answer, refreshed);
		}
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
			if (isSessionStop(failure))
			{
				// The session renews or pauses; its next connected view asks again.
				attempts--;
				state = new Send(Phase.READY);
				return;
			}
			long delay = retryDelayMs(failure);
			if (delay < 0)
			{
				state = new Send(Phase.SETTLED);
				log.warn("character detection refused: {}", failure.getClass().getSimpleName());
				return;
			}
			if (attempts >= MAX_ATTEMPTS)
			{
				state = new Send(Phase.SETTLED);
				return;
			}
			Send backoff = new Send(Phase.BACKOFF);
			state = backoff;
			backoff.retry = scheduler.schedule(() -> {
				synchronized (lock)
				{
					if (state != backoff)
					{
						return;
					}
					state = new Send(Phase.READY);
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

	private void show(@Nullable CharacterDetection detection)
	{
		show(detection, null);
	}

	private void show(@Nullable CharacterDetection detection, @Nullable Runnable refreshed)
	{
		long epoch = observationEpoch;
		String checkedBinding = binding;
		ui.execute(() -> {
			synchronized (lock)
			{
				if (epoch != observationEpoch || !Objects.equals(checkedBinding, binding))
				{
					return;
				}
				if (detection != null)
				{
					// A live bearer is needed for new requests, but an in-place renewal
					// still holds the verified binding of this already received answer.
					SessionAuthorization current = session.authorization();
					SessionView view = session.view();
					String viewedBinding = view.origin() + "|" + view.accountId() + "|" + view.deviceId();
					boolean live = view.phase() == SessionView.Phase.CONNECTED && current != null
						&& checkedBinding.equals(bindingOf(current));
					if ((!live && !view.renewing()) || !checkedBinding.equals(viewedBinding))
					{
						return;
					}
				}
				if (refreshed != null)
				{
					refreshed.run();
				}
				listener.onDetection(detection, detection == null ? null : checkedBinding);
			}
		});
	}
}
