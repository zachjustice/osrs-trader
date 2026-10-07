package com.flipcopilot.auth;

import java.time.Clock;
import java.time.Duration;
import java.util.Objects;
import java.util.concurrent.Executor;
import java.util.concurrent.ScheduledExecutorService;
import okhttp3.OkHttpClient;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * The one owner of the Plugin session: the configured {@link ServerOrigin},
 * the in-memory bearer credential, the Account and Linked device it is bound
 * to, a monotonically increasing generation, and the reconnect state. Every
 * personal request gets its bearer here ({@link #authorization()}) and nowhere
 * else.
 *
 * <b>Binding.</b> Every Browser authorization ends with {@code GET /api/me}.
 * The session binds only a complete Plugin identity from that answer, never
 * the device hint it offered. The verified Linked device ID, and only that,
 * is remembered per origin in {@link LinkedDeviceHints}; a new installation
 * offers no hint. When the server answers for a different device than the
 * remembered one, nothing is bound until the operator accepts the change
 * ({@link #acceptDeviceChange()}) or keeps the old device
 * ({@link #keepDevice()}).
 *
 * <b>Generations.</b> Connect, cancel, binding, a device change, an origin
 * change, a 401 and expiry each bump the generation. Every asynchronous
 * result (a Browser status, the identity read, the expiry timer) carries the
 * attempt or generation it began under and does nothing once that is no
 * longer current, so a late success after cancel or reconnect is ignored.
 *
 * <b>Exits.</b> Restart (nothing is persisted but the hint), expiry, a 401
 * and an origin change all drop the credential without retrying; the next
 * credential always needs another Browser approval.
 *
 * <b>Threads.</b> Operator actions and Browser statuses run on the
 * {@code work} executor, which must be a background thread and never the
 * caller's own (statuses arrive under the authorization lock). HTTP runs on
 * OkHttp's dispatcher and hops back to {@code work}. Sidebar snapshots go out
 * on {@code ui}, in order. {@link #authorization()}, {@link #isCurrent},
 * {@link #reportUnauthorized} and {@link #reportForbidden} are safe from any
 * thread. Nothing here touches the game client or a Grand Exchange prompt.
 */
public final class PluginSession
{
	private static final Logger log = LoggerFactory.getLogger(PluginSession.class);

	/** Receives every Sidebar snapshot, on the {@code ui} executor. */
	public interface Listener
	{
		void onChange(SessionView view);
	}

	/** Everything outside the state machine, so tests control it without sleeping. */
	static final class Parts
	{
		BrowserAuthorization.Parts authorization = new BrowserAuthorization.Parts();
		IdentityReader identity;
		SessionEnder ender;
		Executor work;
		Executor ui;
		Scheduler scheduler;
		Clock clock = Clock.systemUTC();
		LinkedDeviceHints hints;
	}

	private final Object lock = new Object();
	private final Parts parts;
	private final Listener listener;
	private final BrowserAuthorization authorization;

	private ServerOrigin origin;
	private String originError;
	private SessionView.Phase phase = SessionView.Phase.LOCAL;
	private SessionView.Outcome outcome = SessionView.Outcome.NONE;
	private long generation;
	/** The Browser attempt this session follows; 0 when none. */
	private long attempt;
	/** The remembered device ID offered as the hint for the running attempt. */
	private String offeredHint;
	private String copyableUrl;
	private AccessToken token;
	private long tokenExpiresAtMs;
	/** Bound (connected or paused), or the server's answer on DEVICE_CHANGED. */
	private PluginIdentity identity;
	/** The identity a paused session is re-checking against, else null. */
	private PluginIdentity rechecking;
	private Scheduler.Cancellable identityCall;
	private Scheduler.Cancellable expiry;
	private boolean shutDown;
	/** The generation Log out left behind; a failed server call speaks only while it is still current. */
	private long loggedOutGeneration = -1;

	/**
	 * @param work a background executor of its own: operator actions, Browser
	 *             statuses, the hint file and the expiry timer run there
	 * @param ui   the Sidebar's thread ({@code SwingUtilities::invokeLater})
	 */
	public PluginSession(OkHttpClient http, ScheduledExecutorService work, Executor ui, LinkedDeviceHints hints,
		String deviceName, Listener listener)
	{
		this(partsFor(http, work, ui, hints), deviceName, listener);
	}

	private static Parts partsFor(OkHttpClient http, ScheduledExecutorService work, Executor ui,
		LinkedDeviceHints hints)
	{
		Parts parts = new Parts();
		parts.identity = new OkHttpIdentityCheck(http);
		parts.ender = new OkHttpSessionLogout(http);
		parts.work = work;
		parts.ui = ui;
		parts.scheduler = Scheduler.of(work);
		parts.hints = hints;
		parts.authorization.exchanger = new OkHttpTokenExchange(http);
		return parts;
	}

	PluginSession(Parts parts, String deviceName, Listener listener)
	{
		this.parts = parts;
		this.listener = listener;
		BrowserAuthorization.Parts auth = parts.authorization;
		auth.io = parts.work;
		auth.scheduler = parts.scheduler;
		auth.clock = parts.clock;
		auth.hints = parts.hints;
		this.authorization = new BrowserAuthorization(auth, deviceName,
			status -> parts.work.execute(() -> onStatus(status)));
	}

	// -- operator actions (EDT or config thread; the work runs on `work`) ----

	/** Applies the server-origin setting: empty is local mode, anything else must be an accepted origin. */
	public void configure(String rawOrigin)
	{
		parts.work.execute(() -> applyOrigin(rawOrigin));
	}

	/** Connect, or Reconnect: starts a Browser authorization against the configured origin. */
	public void connect()
	{
		parts.work.execute(this::startAttempt);
	}

	/** Cancels a pending Browser approval or the check that follows it. */
	public void cancel()
	{
		parts.work.execute(this::cancelAttempt);
	}

	/** Binds the new Linked device the server answered for, replacing the remembered one. */
	public void acceptDeviceChange()
	{
		parts.work.execute(() -> {
			synchronized (lock)
			{
				if (!shutDown && phase == SessionView.Phase.DEVICE_CHANGED)
				{
					bind(identity);
				}
			}
		});
	}

	/** Refuses the new Linked device: drops its credential and keeps the remembered device. */
	public void keepDevice()
	{
		parts.work.execute(() -> {
			synchronized (lock)
			{
				if (!shutDown && phase == SessionView.Phase.DEVICE_CHANGED)
				{
					endWith(SessionView.Outcome.DEVICE_KEPT);
				}
			}
		});
	}

	/** Asks {@code /api/me} again for a paused session, which resumes if the Account is active. */
	public void recheck()
	{
		parts.work.execute(() -> {
			synchronized (lock)
			{
				if (shutDown || phase != SessionView.Phase.PAUSED || expireIfDue())
				{
					return;
				}
				rechecking = identity;
				generation++;
				phase = SessionView.Phase.FINISHING;
				publish();
				verify();
			}
		});
	}

	/**
	 * Log out: everything personal stops and the credential and Account leave the
	 * Sidebar before any network call. Then, best effort, the server session is
	 * ended with the bearer held until now. The server's answer never re-enables
	 * personal traffic; a failure only tells the operator the session may live on.
	 * The remembered Linked device stays, so the next Connect offers the same hint.
	 */
	public void logout()
	{
		parts.work.execute(this::endSession);
	}

	/** Plugin shutdown: ends any attempt, drops the credential, and ignores everything after. */
	public void shutdown()
	{
		synchronized (lock)
		{
			shutDown = true;
			attempt = 0;
			clearCredential();
			generation++;
		}
		authorization.shutdown();
	}

	// -- personal requests (any thread) --------------------------------------

	/** The bearer for one personal request, or null unless connected with a live credential. */
	public SessionAuthorization authorization()
	{
		synchronized (lock)
		{
			if (shutDown || expireIfDue() || phase != SessionView.Phase.CONNECTED)
			{
				return null;
			}
			return new SessionAuthorization(generation, origin, identity, token);
		}
	}

	/** True while the session that issued {@code issued} is still connected and bound. */
	public boolean isCurrent(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			return issued != null && !shutDown && issued.generation() == generation
				&& phase == SessionView.Phase.CONNECTED && identity != null;
		}
	}

	/** A personal request got 401: drop the credential and ask for Reconnect. Never retried. */
	public void reportUnauthorized(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			if (!shutDown && issued != null && issued.generation() == generation && token != null)
			{
				signOut(SessionView.Outcome.SIGNED_OUT);
			}
		}
	}

	/** A personal request got 403: pause personal work, keeping the credential for {@link #recheck()}. */
	public void reportForbidden(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			if (!shutDown && issued != null && issued.generation() == generation
				&& phase == SessionView.Phase.CONNECTED)
			{
				phase = SessionView.Phase.PAUSED;
				publish();
			}
		}
	}

	/** The current snapshot. */
	public SessionView view()
	{
		synchronized (lock)
		{
			return snapshot();
		}
	}

	// -- transitions (on `work`, under the lock) -----------------------------

	private void applyOrigin(String raw)
	{
		ServerOrigin next = null;
		String error = null;
		if (!ServerOrigin.isLocalMode(raw))
		{
			try
			{
				next = ServerOrigin.parse(raw);
			}
			catch (IllegalArgumentException e)
			{
				error = e.getMessage();
			}
		}
		synchronized (lock)
		{
			if (shutDown || (Objects.equals(next, origin) && Objects.equals(error, originError)))
			{
				return;
			}
			attempt = 0;
			authorization.logout();
			clearCredential();
			generation++;
			origin = next;
			originError = error;
			outcome = SessionView.Outcome.NONE;
			phase = restingPhase();
			log.debug("plugin session origin changed to {}", origin);
			publish();
		}
	}

	private void endSession()
	{
		synchronized (lock)
		{
			if (shutDown || origin == null)
			{
				return;
			}
			AccessToken held = token;
			ServerOrigin heldOrigin = origin;
			attempt = 0;
			authorization.logout();
			clearCredential();
			generation++;
			loggedOutGeneration = generation;
			outcome = SessionView.Outcome.LOGGED_OUT;
			phase = restingPhase();
			log.debug("plugin session logged out");
			if (held == null)
			{
				publish();
				return;
			}
			long asked = generation;
			SessionView loggedOut = snapshot();
			parts.ui.execute(() -> {
				listener.onChange(loggedOut);
				parts.work.execute(() -> endRemoteSession(heldOrigin, held, asked));
			});
		}
	}

	private void endRemoteSession(ServerOrigin heldOrigin, AccessToken held, long asked)
	{
		parts.ender.end(heldOrigin, held, new SessionEnder.Result()
		{
			@Override
			public void onEnded()
			{
			}

			@Override
			public void onUnconfirmed()
			{
				parts.work.execute(() -> logoutUnconfirmed(asked));
			}
		});
	}

	private void logoutUnconfirmed(long asked)
	{
		synchronized (lock)
		{
			if (shutDown || asked != generation || asked != loggedOutGeneration
				|| outcome != SessionView.Outcome.LOGGED_OUT)
			{
				return;
			}
			outcome = SessionView.Outcome.LOGOUT_UNCONFIRMED;
			publish();
		}
	}

	private void startAttempt()
	{
		synchronized (lock)
		{
			if (shutDown || origin == null)
			{
				return;
			}
			clearCredential();
			generation++;
			offeredHint = parts.hints.hint(hintKey());
			outcome = SessionView.Outcome.NONE;
			phase = SessionView.Phase.AWAITING_BROWSER;
			try
			{
				attempt = authorization.connect(origin.url().toString());
			}
			catch (RuntimeException e)
			{
				attempt = 0;
			}
			if (attempt == 0)
			{
				endWith(SessionView.Outcome.FAILED);
				return;
			}
			publish();
		}
	}

	private void cancelAttempt()
	{
		synchronized (lock)
		{
			if (shutDown || (phase != SessionView.Phase.AWAITING_BROWSER && phase != SessionView.Phase.FINISHING))
			{
				return;
			}
			if (rechecking != null)
			{
				// Cancelling a re-check leaves the paused session as it was.
				identityCall = cancel(identityCall);
				rechecking = null;
				generation++;
				phase = SessionView.Phase.PAUSED;
				publish();
				return;
			}
			attempt = 0;
			authorization.cancel();
			endWith(SessionView.Outcome.CANCELLED);
		}
	}

	private void onStatus(AuthorizationStatus status)
	{
		synchronized (lock)
		{
			if (shutDown || attempt == 0 || status.attempt() != attempt)
			{
				return;
			}
			switch (status.phase())
			{
				case AWAITING_BROWSER:
					copyableUrl = status.copyableUrl();
					publish();
					break;
				case EXCHANGING:
					copyableUrl = null;
					phase = SessionView.Phase.FINISHING;
					publish();
					break;
				case AUTHORIZED:
					attempt = 0;
					token = status.token();
					tokenExpiresAtMs = parts.clock.millis() + token.expiresInSeconds() * 1000;
					// This session is the credential's only holder.
					authorization.invalidate();
					copyableUrl = null;
					phase = SessionView.Phase.FINISHING;
					publish();
					verify();
					break;
				case DENIED:
					endWith(SessionView.Outcome.DENIED);
					break;
				case TIMED_OUT:
					endWith(SessionView.Outcome.TIMED_OUT);
					break;
				case CANCELLED:
					endWith(SessionView.Outcome.CANCELLED);
					break;
				default:
					endWith(SessionView.Outcome.FAILED);
					break;
			}
		}
	}

	/** Reads {@code /api/me} with the held credential; the answer counts only under this generation. */
	private void verify()
	{
		long asked = generation;
		identityCall = parts.identity.check(origin, token, new IdentityReader.Result()
		{
			@Override
			public void onIdentity(PluginIdentity answer)
			{
				parts.work.execute(() -> identified(asked, answer, null));
			}

			@Override
			public void onFailure(IdentityReader.Failure failure)
			{
				parts.work.execute(() -> identified(asked, null, failure));
			}
		});
	}

	private void identified(long asked, PluginIdentity answer, IdentityReader.Failure failure)
	{
		synchronized (lock)
		{
			if (shutDown || asked != generation || phase != SessionView.Phase.FINISHING)
			{
				return;
			}
			identityCall = null;
			PluginIdentity before = rechecking;
			rechecking = null;
			if (failure == IdentityReader.Failure.UNAUTHORIZED)
			{
				signOut(SessionView.Outcome.SIGNED_OUT);
				return;
			}
			if (failure == IdentityReader.Failure.MALFORMED)
			{
				log.debug("plugin session refused an incomplete identity");
				endWith(SessionView.Outcome.IDENTITY_REJECTED);
				return;
			}
			if (failure != null)
			{
				if (before != null)
				{
					phase = SessionView.Phase.PAUSED;
					publish();
					return;
				}
				endWith(SessionView.Outcome.FAILED);
				return;
			}
			if (before != null)
			{
				if (!before.userId().equals(answer.userId()) || !before.deviceId().equals(answer.deviceId()))
				{
					endWith(SessionView.Outcome.IDENTITY_REJECTED);
					return;
				}
				bind(answer);
				return;
			}
			if (offeredHint != null && !offeredHint.equals(answer.deviceId()))
			{
				identity = answer;
				generation++;
				phase = SessionView.Phase.DEVICE_CHANGED;
				log.debug("plugin session: the server linked a different device than the hint");
				publish();
				return;
			}
			bind(answer);
		}
	}

	private void bind(PluginIdentity verified)
	{
		if (!verified.deviceId().equals(parts.hints.hint(hintKey())))
		{
			parts.hints.remember(hintKey(), verified.deviceId());
		}
		identity = verified;
		offeredHint = verified.deviceId();
		generation++;
		outcome = SessionView.Outcome.NONE;
		phase = verified.status() == PluginIdentity.AccountStatus.ACTIVE
			? SessionView.Phase.CONNECTED : SessionView.Phase.PAUSED;
		expiry = cancel(expiry);
		long left = Math.max(0, tokenExpiresAtMs - parts.clock.millis());
		expiry = parts.scheduler.schedule(() -> parts.work.execute(this::expireOnTimer), Duration.ofMillis(left));
		log.debug("plugin session bound: {} ({})", verified, phase);
		publish();
	}

	private void expireOnTimer()
	{
		synchronized (lock)
		{
			if (!shutDown)
			{
				expireIfDue();
			}
		}
	}

	/** Signs out when the held credential has reached its lifetime; true when there is none left. */
	private boolean expireIfDue()
	{
		if (token != null && parts.clock.millis() >= tokenExpiresAtMs)
		{
			signOut(SessionView.Outcome.EXPIRED);
			return true;
		}
		return token == null;
	}

	/** The credential is gone: Reconnect, without retrying anything. */
	private void signOut(SessionView.Outcome why)
	{
		clearCredential();
		generation++;
		outcome = why;
		phase = SessionView.Phase.RECONNECT_REQUIRED;
		log.debug("plugin session signed out: {}", why);
		publish();
	}

	/** An attempt ended without a binding. */
	private void endWith(SessionView.Outcome why)
	{
		attempt = 0;
		clearCredential();
		generation++;
		outcome = why;
		phase = restingPhase();
		log.debug("plugin session attempt ended: {}", why);
		publish();
	}

	private void clearCredential()
	{
		token = null;
		identity = null;
		rechecking = null;
		copyableUrl = null;
		identityCall = cancel(identityCall);
		expiry = cancel(expiry);
	}

	private SessionView.Phase restingPhase()
	{
		if (origin == null)
		{
			return originError != null ? SessionView.Phase.INVALID_ORIGIN : SessionView.Phase.LOCAL;
		}
		return parts.hints.hint(hintKey()) != null
			? SessionView.Phase.RECONNECT_REQUIRED : SessionView.Phase.DISCONNECTED;
	}

	private String hintKey()
	{
		return origin.url().toString();
	}

	private static Scheduler.Cancellable cancel(Scheduler.Cancellable handle)
	{
		if (handle != null)
		{
			handle.cancel();
		}
		return null;
	}

	private void publish()
	{
		SessionView view = snapshot();
		parts.ui.execute(() -> listener.onChange(view));
	}

	private SessionView snapshot()
	{
		boolean showsIdentity = phase == SessionView.Phase.CONNECTED || phase == SessionView.Phase.PAUSED
			|| phase == SessionView.Phase.DEVICE_CHANGED;
		return new SessionView(phase, outcome, origin == null ? null : origin.toString(),
			phase == SessionView.Phase.INVALID_ORIGIN ? originError : null,
			phase == SessionView.Phase.AWAITING_BROWSER ? copyableUrl : null,
			showsIdentity ? identity : null,
			phase == SessionView.Phase.DEVICE_CHANGED ? offeredHint : null,
			generation);
	}

	@Override
	public String toString()
	{
		synchronized (lock)
		{
			return "PluginSession{phase=" + phase + ", origin=" + origin + ", generation=" + generation + "}";
		}
	}
}
