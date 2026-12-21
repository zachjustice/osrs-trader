package com.qualityflippingalgorithm.auth;

import java.security.SecureRandom;
import java.time.Clock;
import java.time.Duration;
import java.util.Objects;
import java.util.concurrent.Executor;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ThreadLocalRandom;
import java.util.function.DoubleSupplier;
import net.runelite.client.util.Filepath;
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
 * <b>Saved connection.</b> Once {@code /api/me} verified a Browser
 * authorization, the refresh credential it carried is saved privately per
 * origin ({@link SavedConnections}) before the session binds; the access
 * credential never leaves memory. When
 * the session starts, or the origin changes to one with a saved connection, it
 * renews that connection with one refresh and binds only if {@code /api/me}
 * names the saved Linked device ({@link SessionView.Phase#RESUMING}). A
 * definitive refusal or a different device removes the saved state; no answer,
 * or a failed read or write of the file, keeps it
 * ({@link SessionView.Phase#UNREACHABLE}), and checking again resumes an
 * interrupted refresh under its saved request. A refusal of that resumed
 * request ends in {@link SessionView.Outcome#RECOVERY_INTERRUPTED}. Shutdown keeps
 * it.
 *
 * <b>Log out</b> stops personal work and drops every callback at once, then,
 * under the shared lock and behind any refresh of this or another process,
 * records a logout tombstone and removes the saved credential ({@link
 * SavedConnections#logout}). Once the Sidebar shows the logout and the file is
 * gone, the removed refresh credential revokes its family on the server ({@link
 * FamilyRevoker}) -- with no live access credential, and even when it is the
 * consumed predecessor of a refresh whose answer never arrived; with nothing
 * saved, the held bearer ends its session instead. No credential is kept for a
 * later attempt: a failure leaves this process logged out and reports {@link
 * SessionView.Outcome#LOGOUT_UNCONFIRMED}. Another process observes the
 * tombstone before its next personal request ({@link #authorization()}),
 * binding or refresh, and logs out too. If the tombstone cannot be read,
 * personal work stops with a storage failure, without claiming logout or remote
 * revocation. A request already in flight may finish. A Connect begun before
 * the logout installs nothing and ends its own server session; one begun after
 * it connects.
 *
 * <b>Other RuneLite processes</b> share the saved connection of
 * one installation, each with its own in-memory access credential; a peer's
 * refresh never ends this one. Connect reads the saved revision on the
 * storage executor when it begins and holds no lock while the Browser is
 * open. Its credential is saved only if that revision is still current; if
 * another process saved or rotated a connection meanwhile, the approval is
 * obsolete: its own unused server session is ended with its own access
 * credential (never touching the newer family) and the session resumes the
 * newer connection instead. A saved connection answering for another device
 * is removed only if it is still the revision this process resumed; a newer
 * one is resumed in turn.
 *
 * <b>Continuity.</b> A minute before expiry (half the lifetime for a bearer
 * issued for less than two minutes), after sleep, or on a current bearer's
 * 401, personal work pauses while the saved connection rotates under its
 * durable request ID and filesystem lock. One in-process renewal serves
 * concurrent callers. While it runs, and while it waits to retry, the
 * snapshot still names the verified Account and Linked device
 * ({@link SessionView#renewing()}), so the Plugin keeps that binding and its
 * local work; only {@link #authorization()} is withheld. Unavailable answers
 * keep the file and retry with bounded jittered backoff; Retry-After is a
 * minimum delay for every attempt, Check again included. A refresh refused
 * with another client error is {@link SessionView.Outcome#INCOMPATIBLE_SERVER}
 * and keeps the file too. A new bearer is used only after /api/me verifies the
 * original Account and Linked device. A late 401 cannot affect the successor;
 * a successor's own 401 within a minute of the renewal keeps the saved
 * connection and waits a growing backoff
 * ({@link SessionView.Outcome#AUTHENTICATION_FAILED}) instead of renewing at
 * once. An origin change still drops the binding.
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
	/** Answers for ending an obsolete Connect's unused server session, which nothing waits on. */
	private static final SessionEnder.Result IGNORED = new SessionEnder.Result()
	{
		@Override
		public void onEnded()
		{
		}

		@Override
		public void onUnconfirmed()
		{
			// It expires on its own; nothing on this side refers to it.
		}
	};

	private static final long RENEW_EARLY_MS = 60_000;
	private static final long MAX_RETRY_MS = 300_000;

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
		/** Revokes a removed refresh credential's family on Log out; null falls back to {@link #ender}. */
		FamilyRevoker revoker;
		Executor work;
		Executor ui;
		Scheduler scheduler;
		Clock clock = Clock.systemUTC();
		DoubleSupplier jitter = () -> ThreadLocalRandom.current().nextDouble();
		LinkedDeviceHints hints;
		/** The saved-connection operations; they block, so they run on {@code storage} only. */
		SavedConnections connections;
		/** A background executor of its own that runs one saved-connection operation at a time, in order. */
		Executor storage;
	}

	private final Object lock = new Object();
	// Serialize shutdown with Sidebar delivery without holding the state lock across UI callbacks.
	private final Object deliveryLock = new Object();
	private final Parts parts;
	private final Listener listener;
	private final BrowserAuthorization authorization;

	private ServerOrigin origin;
	private String originError;
	private SessionView.Phase phase = SessionView.Phase.DISCONNECTED;
	private SessionView.Outcome outcome = SessionView.Outcome.NONE;
	private long generation;
	/** Generation at which the binding was verified, retained through its in-place renewals. */
	private long bindingEpoch;
	/** The Browser attempt this session follows; 0 when none. */
	private long attempt;
	/** The remembered device ID offered as the hint for the running attempt. */
	private String offeredHint;
	private String copyableUrl;
	private AccessToken token;
	/** When the held bearer is renewed: a minute before expiry, or half its lifetime when shorter. */
	private long renewAtMs;
	/** Bound (connected or paused), or the server's answer on DEVICE_CHANGED. */
	private PluginIdentity identity;
	/** The identity a paused session is re-checking against, else null. */
	private PluginIdentity rechecking;
	private Scheduler.Cancellable identityCall;
	private Scheduler.Cancellable expiry;
	private Scheduler.Cancellable retry;
	private int failures;
	/** No refresh is sent before this, by the timer or by Check again: a Retry-After or an authentication backoff. */
	private long retryNotBeforeMs = Long.MIN_VALUE;
	/** Prevent a just-refreshed bearer that also gets 401 from driving a renewal loop. */
	private long last401RenewalAtMs = Long.MIN_VALUE;
	/** Successive successors refused with 401 since the last Connect; grows the wait before the next check. */
	private int unauthorizedStreak;
	/** Identity already verified for this connection, kept while renewal is unavailable. */
	private PluginIdentity renewalIdentity;
	/** The generation Log out left behind; a failed server call speaks only while it is still current. */
	private long loggedOutGeneration = -1;
	/** The generation current when shutdown began, so a Connect bound just before it is still saved. */
	private long shutdownGeneration = -1;
	/** The refresh credential of a Browser authorization awaiting its binding; saved, then dropped. */
	private String unsavedRefresh;
	/** The saved revision read before the running Connect opened Browser; null means none. */
	private Long connectBaseline;
	/** The saved Linked device a resumed credential must match; null outside resume. */
	private String savedDevice;
	/** Fixed operator-facing explanation for {@link SessionView.Outcome#STORAGE_FAILED}. */
	private String storageProblem;
	/** The storage executor this session made for itself, shut down with it; null in tests. */
	private final ExecutorService ownedStorage;

	/**
	 * @param work        a background executor of its own: operator actions, Browser
	 *                    statuses, the hint file and the expiry timer run there
	 * @param ui          the Sidebar's thread ({@code SwingUtilities::invokeLater})
	 * @param connections the private directory for saved connections, one file per origin
	 */
	public PluginSession(OkHttpClient http, ScheduledExecutorService work, Executor ui, LinkedDeviceHints hints,
		Filepath connections, String deviceName, Listener listener)
	{
		this(partsFor(http, work, ui, hints, connections), deviceName, listener);
	}

	private static Parts partsFor(OkHttpClient http, ScheduledExecutorService work, Executor ui,
		LinkedDeviceHints hints, Filepath connections)
	{
		Parts parts = new Parts();
		parts.identity = new OkHttpIdentityCheck(http);
		parts.ender = new OkHttpSessionLogout(http);
		parts.revoker = new OkHttpTokenRevocation(http);
		parts.work = work;
		parts.ui = ui;
		parts.scheduler = Scheduler.of(work);
		parts.hints = hints;
		parts.authorization.exchanger = new OkHttpTokenExchange(http);
		parts.connections = new SavedConnections(new ConnectionStore(connections), new OkHttpTokenRefresh(http),
			new SecureRandom());
		parts.storage = Executors.newSingleThreadExecutor(task -> {
			Thread thread = new Thread(task, "qfa-connection");
			// Shutdown drains queued saves and Log out deletions. A daemon thread
			// could be killed after RuneLite closes but before the file is replaced.
			return thread;
		});
		return parts;
	}

	PluginSession(Parts parts, String deviceName, Listener listener)
	{
		this.parts = parts;
		this.listener = listener;
		this.ownedStorage = parts.storage instanceof ExecutorService ? (ExecutorService) parts.storage : null;
		BrowserAuthorization.Parts auth = parts.authorization;
		auth.io = parts.work;
		auth.scheduler = parts.scheduler;
		auth.clock = parts.clock;
		auth.hints = parts.hints;
		this.authorization = new BrowserAuthorization(auth, deviceName,
			status -> parts.work.execute(() -> onStatus(status)));
	}

	// -- operator actions (EDT or config thread; the work runs on `work`) ----

	/** Applies the server-origin setting: empty leaves the session disconnected, anything else must be an accepted origin. */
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
				if (!stopped() && phase == SessionView.Phase.DEVICE_CHANGED)
				{
					complete(identity);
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
				if (!stopped() && phase == SessionView.Phase.DEVICE_CHANGED)
				{
					endWith(SessionView.Outcome.DEVICE_KEPT);
				}
			}
		});
	}

	/**
	 * Asks {@code /api/me} again for a paused session, which resumes if the
	 * Account is active, or retries an unreachable saved connection.
	 */
	public void recheck()
	{
		parts.work.execute(() -> {
			synchronized (lock)
			{
				if (!stopped() && phase == SessionView.Phase.UNREACHABLE && origin != null)
				{
					if (parts.clock.millis() < retryNotBeforeMs)
					{
						// The server's stated delay, or the authentication backoff, still runs;
						// the scheduled retry stays armed for it.
						log.debug("plugin session check again deferred until the retry delay passes");
						return;
					}
					startResume();
					return;
				}
				if (stopped() || phase != SessionView.Phase.PAUSED || expireIfDue())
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
	 * Sidebar before any file or network work. Then the saved connection is
	 * removed for every RuneLite of this installation and its family revoked on
	 * the server with the removed refresh credential (or, with nothing saved, the
	 * bearer held until now). The server's answer never re-enables personal
	 * traffic; a failure only tells the operator remote revocation is unconfirmed.
	 * The remembered Linked device stays, so the next Connect offers the same hint.
	 */
	public void logout()
	{
		// Record Log out before shutdown can close the work executor. Everything
		// this method does on the caller thread is local; disk and HTTP run on
		// the storage executor after the personal credential is dropped.
		endSession();
	}

	/** Ends this installation's connection and forgets its Linked device before a new Connect. */
	public void startOver()
	{
		parts.work.execute(() -> {
			synchronized (lock)
			{
				if (!stopped() && origin != null)
				{
					parts.hints.forget(hintKey());
				}
			}
			endSession();
		});
	}

	/**
	 * Plugin shutdown: ends any attempt, drops the credential and identity from
	 * memory, and rests in {@link SessionView.Phase#STOPPED}, ignoring everything
	 * after. The saved connection stays, so the next start resumes it; a save or
	 * refresh already running finishes on its own thread.
	 */
	public void shutdown()
	{
		synchronized (deliveryLock)
		{
			synchronized (lock)
			{
				if (!stopped())
				{
					shutdownGeneration = generation;
				}
				attempt = 0;
				clearCredential();
				resetRenewal();
				resetUnauthorized();
				generation++;
				// Terminal: every transition checks stopped() first, and the snapshot names no one.
				phase = SessionView.Phase.STOPPED;
				outcome = SessionView.Outcome.NONE;
				offeredHint = null;
				publish();
			}
		}
		authorization.shutdown();
		if (ownedStorage != null)
		{
			ownedStorage.shutdown();
		}
	}

	// -- personal requests (any thread) --------------------------------------

	/** The bearer for one personal request, or null unless connected with a live credential. */
	public SessionAuthorization authorization()
	{
		synchronized (lock)
		{
			if (stopped() || expireIfDue() || phase != SessionView.Phase.CONNECTED || loggedOutElsewhere())
			{
				return null;
			}
			return new SessionAuthorization(this, generation, bindingEpoch, origin, identity, token);
		}
	}

	/** True while the session that issued {@code issued} is still connected and bound. */
	public boolean isCurrent(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			return issued != null && issued.issuedBy(this) && !stopped() && !loggedOutElsewhere() && !expireIfDue()
				&& issued.generation() == generation
				&& phase == SessionView.Phase.CONNECTED && identity != null;
		}
	}

	/** True when a verified reply still belongs to this binding, including an in-place renewal. */
	public boolean isCurrentBinding(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			return issued != null && issued.issuedBy(this) && issued.bindingEpoch() == bindingEpoch
				&& (phase == SessionView.Phase.CONNECTED || ((phase == SessionView.Phase.RESUMING
					|| phase == SessionView.Phase.UNREACHABLE) && renewalIdentity != null))
				&& !loggedOutElsewhere();
		}
	}

	/**
	 * A current bearer got 401: renew its saved family once; a late 401 is
	 * ignored. A 401 for the successor within a minute keeps the saved
	 * connection and waits out a growing backoff instead of renewing again.
	 */
	public void reportUnauthorized(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			if (!stopped() && issued != null && issued.issuedBy(this) && issued.generation() == generation
				&& !loggedOutElsewhere() && token != null)
			{
				long now = parts.clock.millis();
				if (last401RenewalAtMs != Long.MIN_VALUE && now >= last401RenewalAtMs
					&& now - last401RenewalAtMs < RENEW_EARLY_MS)
				{
					refusedSuccessor();
					return;
				}
				last401RenewalAtMs = now;
				startRenewal();
			}
		}
	}

	/** A personal request got 403: pause personal work, keeping the credential for {@link #recheck()}. */
	public void reportForbidden(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			if (!stopped() && issued != null && issued.issuedBy(this) && issued.generation() == generation
				&& !loggedOutElsewhere() && phase == SessionView.Phase.CONNECTED)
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
		if (!ServerOrigin.isUnset(raw))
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
			if (stopped() || (Objects.equals(next, origin) && Objects.equals(error, originError)))
			{
				return;
			}
			attempt = 0;
			authorization.logout();
			clearCredential();
			resetRenewal();
			resetUnauthorized();
			generation++;
			origin = next;
			originError = error;
			outcome = SessionView.Outcome.NONE;
			phase = restingPhase();
			log.debug("plugin session origin changed to {}", origin);
			if (origin != null && parts.connections != null && parts.connections.exists(origin))
			{
				startResume();
				return;
			}
			publish();
		}
	}

	/**
	 * Renews the saved connection for the current origin on the storage
	 * executor. Its answer counts only under this generation and origin, so an
	 * origin change, Connect or Log out in between makes it do nothing here.
	 */
	private void startResume()
	{
		ServerOrigin target = origin;
		retry = cancel(retry);
		clearCredential();
		generation++;
		long asked = generation;
		outcome = SessionView.Outcome.NONE;
		phase = SessionView.Phase.RESUMING;
		publish();
		parts.storage.execute(() -> {
			SavedConnections.Resume result = parts.connections.resume(target,
				() -> current(asked, target, SessionView.Phase.RESUMING));
			onWork(() -> resumed(asked, target, result));
		});
	}

	/** Stop personal work immediately, then use the same locked, durable operation as startup recovery. */
	private void startRenewal()
	{
		if ((phase != SessionView.Phase.CONNECTED && phase != SessionView.Phase.PAUSED) || token == null)
		{
			return;
		}
		renewalIdentity = identity;
		startResume();
	}

	/**
	 * Arms the automatic retry after a bounded jittered backoff. A Retry-After
	 * is also recorded as the earliest moment any attempt, Check again
	 * included, may send.
	 */
	private void scheduleRetry(long retryAfterSeconds)
	{
		failures = Math.min(failures + 1, 20);
		long serverDelay = retryAfterSeconds < 0 ? 0 : Math.min(Long.MAX_VALUE / 1000, retryAfterSeconds) * 1000;
		if (serverDelay > 0)
		{
			retryNotBeforeMs = saturatingAdd(parts.clock.millis(), serverDelay);
		}
		retryIn(Math.max(backoff(failures), serverDelay));
	}

	private long backoff(int attempts)
	{
		long base = Math.min(MAX_RETRY_MS, 1000L << Math.min(attempts - 1, 8));
		return Math.min(MAX_RETRY_MS, base + (long) (base * parts.jitter.getAsDouble()));
	}

	private void retryIn(long delay)
	{
		retry = cancel(retry);
		long asked = generation;
		retry = parts.scheduler.schedule(() -> parts.work.execute(() -> {
			synchronized (lock)
			{
				if (stopped() || asked != generation || phase != SessionView.Phase.UNREACHABLE)
				{
					return;
				}
				long now = parts.clock.millis();
				if (now < retryNotBeforeMs)
				{
					retryIn(retryNotBeforeMs - now);
					return;
				}
				startResume();
			}
		}), Duration.ofMillis(delay));
	}

	/**
	 * The successor of a renewal got 401 as well. Nothing definitive happened
	 * (no invalid_grant, no other identity), so the saved connection and the
	 * verified binding stay; personal traffic waits, the Sidebar says why, and
	 * the next check, automatic or Check again, waits a backoff that grows with
	 * each such refusal.
	 */
	private void refusedSuccessor()
	{
		unauthorizedStreak = Math.min(unauthorizedStreak + 1, 20);
		renewalIdentity = identity;
		clearCredential();
		generation++;
		outcome = SessionView.Outcome.AUTHENTICATION_FAILED;
		phase = SessionView.Phase.UNREACHABLE;
		log.debug("plugin session: a renewed bearer was refused too; waiting before checking again");
		publish();
		long delay = backoff(unauthorizedStreak);
		retryNotBeforeMs = saturatingAdd(parts.clock.millis(), delay);
		retryIn(delay);
	}

	private void resetRenewal()
	{
		renewalIdentity = null;
		retry = cancel(retry);
		failures = 0;
		retryNotBeforeMs = Long.MIN_VALUE;
	}

	private void resetUnauthorized()
	{
		last401RenewalAtMs = Long.MIN_VALUE;
		unauthorizedStreak = 0;
	}

	private static long saturatingAdd(long start, long duration)
	{
		return duration > Long.MAX_VALUE - start ? Long.MAX_VALUE : start + duration;
	}

	/** Holds {@code next} and sets when it is renewed; a short-lived bearer still gets a positive wait. */
	private void hold(AccessToken next)
	{
		token = next;
		long lifetime = next.expiresInSeconds() * 1000;
		renewAtMs = saturatingAdd(parts.clock.millis(), lifetime - Math.min(RENEW_EARLY_MS, lifetime / 2));
	}

	private void forgetSaved()
	{
		if (parts.connections != null)
		{
			ServerOrigin target = origin;
			parts.storage.execute(() -> parts.connections.forget(target));
		}
	}

	private void unreachable(SessionView.Outcome why)
	{
		unreachable(why, -1);
	}

	private void unreachable(SessionView.Outcome why, long retryAfterSeconds)
	{
		clearCredential();
		generation++;
		outcome = why;
		phase = SessionView.Phase.UNREACHABLE;
		publish();
		scheduleRetry(retryAfterSeconds);
	}

	/**
	 * Hands a storage answer back to the work executor. The storage thread
	 * outlives the session on purpose, so the work executor may already be shut
	 * down; the answer is then dropped, as its generation check would anyway.
	 */
	private void onWork(Runnable task)
	{
		try
		{
			parts.work.execute(task);
		}
		catch (RejectedExecutionException e)
		{
			// The session has shut down; nobody is left to act on the answer.
		}
	}

	private boolean current(long asked, ServerOrigin target, SessionView.Phase expected)
	{
		synchronized (lock)
		{
			return !stopped() && asked == generation && target.equals(origin) && phase == expected;
		}
	}

	private void resumed(long asked, ServerOrigin target, SavedConnections.Resume result)
	{
		synchronized (lock)
		{
			if (!current(asked, target, SessionView.Phase.RESUMING))
			{
				return;
			}
			log.debug("plugin session resume: {}", result);
			switch (result.kind)
			{
				case RESUMED:
					hold(result.token);
					savedDevice = result.deviceId;
					verify();
					break;
				case LOGGED_OUT:
					log.debug("plugin session: another RuneLite logged out");
					resetUnauthorized();
					endWith(SessionView.Outcome.LOGGED_OUT);
					break;
				case REJECTED:
					// The server also refuses recovery when the family is revoked before its deadline.
					signOut(result.interrupted ? SessionView.Outcome.RECOVERY_INTERRUPTED : SessionView.Outcome.SIGNED_OUT);
					break;
				case UNAVAILABLE:
					outcome = result.incompatible ? SessionView.Outcome.INCOMPATIBLE_SERVER
						: result.protocol ? SessionView.Outcome.PROTOCOL_FAILED : SessionView.Outcome.NONE;
					phase = SessionView.Phase.UNREACHABLE;
					publish();
					scheduleRetry(result.retryAfterSeconds);
					break;
				case STORAGE:
					storageProblem = result.failure.message();
					outcome = SessionView.Outcome.STORAGE_FAILED;
					// A failed read or write kept the file as it was, pending request
					// included, so checking again may still recover. Other storage
					// failures need the operator, then Reconnect.
					phase = result.failure == ConnectionStore.Failure.IO
						? SessionView.Phase.UNREACHABLE : SessionView.Phase.RECONNECT_REQUIRED;
					publish();
					if (phase == SessionView.Phase.UNREACHABLE)
					{
						scheduleRetry(-1);
					}
					break;
				default:
					phase = restingPhase();
					publish();
					break;
			}
		}
	}

	private void endSession()
	{
		synchronized (lock)
		{
			if (stopped() || origin == null)
			{
				return;
			}
			AccessToken held = token;
			ServerOrigin heldOrigin = origin;
			attempt = 0;
			authorization.logout();
			clearCredential();
			resetRenewal();
			resetUnauthorized();
			generation++;
			loggedOutGeneration = generation;
			outcome = SessionView.Outcome.LOGGED_OUT;
			phase = restingPhase();
			log.debug("plugin session logged out");
			RemoteLogout remote = new RemoteLogout(heldOrigin, held, generation);
			if (parts.connections != null)
			{
				// Queued behind any save or refresh of this process, and it waits for
				// another process's under the shared lock, so the credential it removes
				// is the newest one. The executor drains it even if RuneLite shuts down
				// immediately.
				parts.storage.execute(() -> remote.removed(parts.connections.logout(heldOrigin)));
			}
			else
			{
				remote.removed(null);
			}
			SessionView loggedOut = snapshot();
			parts.ui.execute(() -> {
				listener.onChange(loggedOut);
				remote.shown();
			});
		}
	}

	/**
	 * A peer logout or unreadable logout record stops personal work and invalidates
	 * callbacks. A confirmed peer logout offers the held bearer to the server;
	 * a storage failure leaves the shared credential untouched and reports the
	 * unreadable state without making a remote revocation claim.
	 */
	private boolean loggedOutElsewhere()
	{
		if (parts.connections == null || origin == null)
		{
			return false;
		}
		SavedConnections.LogoutCheck check = parts.connections.loggedOutSince(origin);
		if (!check.loggedOut && check.failure == null)
		{
			return false;
		}
		AccessToken held = token;
		ServerOrigin heldOrigin = origin;
		attempt = 0;
		authorization.logout();
		clearCredential();
		resetRenewal();
		resetUnauthorized();
		generation++;
		outcome = check.failure == null ? SessionView.Outcome.LOGGED_OUT : SessionView.Outcome.STORAGE_FAILED;
		if (check.failure != null)
		{
			storageProblem = "The shared logout record cannot be read safely. The saved connection may still be active. Check the connections folder, then reconnect.";
		}
		phase = restingPhase();
		log.debug("plugin session: {}", check.failure == null ? "another RuneLite logged out" : "shared logout record unreadable");
		publish();
		if (check.failure == null && held != null)
		{
			onWork(() -> parts.ender.end(heldOrigin, held, IGNORED));
		}
		return true;
	}

	/**
	 * The server half of one Log out. It starts only once the Sidebar shows the
	 * logout and the saved credential is off disk, whichever comes last: with
	 * the removed refresh credential when there was one, else with the bearer
	 * this process held. Nothing is kept for a later attempt. Failed shared
	 * removal or no credential to send reports unconfirmed, even if a fallback
	 * bearer request succeeds. A failed revocation only reports
	 * {@link SessionView.Outcome#LOGOUT_UNCONFIRMED} while that logout is current.
	 */
	private final class RemoteLogout
	{
		private final ServerOrigin target;
		private final AccessToken held;
		private final long asked;
		private boolean shown;
		private boolean done;
		private SavedConnections.Logout removed;

		RemoteLogout(ServerOrigin target, AccessToken held, long asked)
		{
			this.target = target;
			this.held = held;
			this.asked = asked;
		}

		void shown()
		{
			boolean ready;
			synchronized (this)
			{
				shown = true;
				ready = done;
			}
			if (ready)
			{
				dispatch();
			}
		}

		void removed(SavedConnections.Logout result)
		{
			boolean ready;
			synchronized (this)
			{
				done = true;
				removed = result;
				ready = shown;
			}
			if (ready)
			{
				dispatch();
			}
		}

		/** On the work executor; after shutdown it still goes out, since nothing else holds the credential. */
		private void dispatch()
		{
			try
			{
				parts.work.execute(this::send);
			}
			catch (RejectedExecutionException e)
			{
				send();
			}
		}

		private void send()
		{
			String refresh = removed == null ? null : removed.refreshToken;
			boolean kept = removed != null && removed.result == SavedConnections.Result.FAILED;
			if (kept || (refresh == null && held == null))
			{
				onWork(() -> logoutUnconfirmed(asked));
			}
			SessionEnder.Result answer = new SessionEnder.Result()
			{
				@Override
				public void onEnded()
				{
				}

				@Override
				public void onUnconfirmed()
				{
					onWork(() -> logoutUnconfirmed(asked));
				}
			};
			if (refresh != null && parts.revoker != null)
			{
				parts.revoker.revoke(target, refresh, answer);
			}
			else if (held != null)
			{
				parts.ender.end(target, held, answer);
			}
		}
	}

	private void logoutUnconfirmed(long asked)
	{
		synchronized (lock)
		{
			if (stopped() || asked != generation || asked != loggedOutGeneration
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
			if (stopped() || origin == null)
			{
				return;
			}
			clearCredential();
			resetRenewal();
			resetUnauthorized();
			generation++;
			offeredHint = parts.hints.hint(hintKey());
			outcome = SessionView.Outcome.NONE;
			phase = SessionView.Phase.AWAITING_BROWSER;
			ServerOrigin target = origin;
			long asked = generation;
			// The baseline read can wait on another installation's file lock. Tell
			// the Sidebar that this attempt has replaced any current credential
			// before that read completes, so it can offer Cancel meanwhile.
			publish();
			if (parts.connections == null)
			{
				baselineRead(asked, target, null);
			}
			else
			{
				parts.storage.execute(() -> {
					Long baseline = parts.connections.revision(target,
						() -> current(asked, target, SessionView.Phase.AWAITING_BROWSER));
					onWork(() -> baselineRead(asked, target, baseline));
				});
			}
		}
	}

	/** Starts Browser only after the original origin's locked baseline read has completed. */
	private void baselineRead(long asked, ServerOrigin target, Long baseline)
	{
		synchronized (lock)
		{
			if (!current(asked, target, SessionView.Phase.AWAITING_BROWSER))
			{
				return;
			}
			connectBaseline = baseline;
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
			if (stopped() || (phase != SessionView.Phase.AWAITING_BROWSER && phase != SessionView.Phase.FINISHING))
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
			if (stopped() || attempt == 0 || status.attempt() != attempt)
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
					unsavedRefresh = status.token().refreshToken();
					hold(status.token().withoutRefresh());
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
				parts.work.execute(() -> identified(asked, answer, null, -1));
			}

			@Override
			public void onFailure(IdentityReader.Failure failure)
			{
				onFailure(failure, -1);
			}

			@Override
			public void onFailure(IdentityReader.Failure failure, long retryAfterSeconds)
			{
				parts.work.execute(() -> identified(asked, null, failure, retryAfterSeconds));
			}
		});
	}

	private void identified(long asked, PluginIdentity answer, IdentityReader.Failure failure, long retryAfterSeconds)
	{
		synchronized (lock)
		{
			if (stopped() || asked != generation
				|| (phase != SessionView.Phase.FINISHING && phase != SessionView.Phase.RESUMING))
			{
				return;
			}
			identityCall = null;
			PluginIdentity before = rechecking;
			rechecking = null;
			if (savedDevice != null)
			{
				resumedIdentity(answer, failure, retryAfterSeconds);
				return;
			}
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
			complete(answer);
		}
	}

	/** Binds a resumed credential only to the Linked device the saved connection verified. */
	private void resumedIdentity(PluginIdentity answer, IdentityReader.Failure failure, long retryAfterSeconds)
	{
		String expected = savedDevice;
		savedDevice = null;
		if (failure == IdentityReader.Failure.UNAUTHORIZED)
		{
			forgetSaved();
			signOut(SessionView.Outcome.SIGNED_OUT);
			return;
		}
		if (failure == IdentityReader.Failure.MALFORMED)
		{
			// The replacement refresh credential was saved; a bad /api/me answer
			// does not invalidate it. Retry the identity check with a new access token.
			unreachable(SessionView.Outcome.PROTOCOL_FAILED);
			return;
		}
		if (failure != null)
		{
			unreachable(SessionView.Outcome.NONE, retryAfterSeconds);
			return;
		}
		if (!expected.equals(answer.deviceId()) || (renewalIdentity != null
			&& !renewalIdentity.userId().equals(answer.userId())))
		{
			log.debug("plugin session: the saved connection answered for another device");
			ServerOrigin mismatched = origin;
			signOut(SessionView.Outcome.IDENTITY_REJECTED);
			long asked = generation;
			// Removes only the revision this process resumed. Another process
			// replaced it if that is skipped, so the newer state is read instead.
			parts.storage.execute(() -> {
				if (parts.connections.forget(mismatched) == SavedConnections.Result.SKIPPED)
				{
					onWork(() -> reread(asked, mismatched));
				}
			});
			return;
		}
		bind(answer);
	}

	/** Resumes the saved connection again, unless anything happened since {@code asked}. */
	private void reread(long asked, ServerOrigin target)
	{
		synchronized (lock)
		{
			if (!stopped() && asked == generation && target.equals(origin))
			{
				startResume();
			}
		}
	}

	/**
	 * A verified Browser authorization: its refresh credential is saved first,
	 * then the session binds. Without a credential to save (or without saved
	 * connections) it binds at once.
	 */
	private void complete(PluginIdentity verified)
	{
		String refresh = unsavedRefresh;
		unsavedRefresh = null;
		if (refresh == null || parts.connections == null)
		{
			bind(verified);
			return;
		}
		if (phase != SessionView.Phase.FINISHING)
		{
			phase = SessionView.Phase.FINISHING;
			publish();
		}
		save(verified, refresh);
	}

	private void bind(PluginIdentity verified)
	{
		if (loggedOutElsewhere())
		{
			return;
		}
		if (!verified.deviceId().equals(parts.hints.hint(hintKey())))
		{
			parts.hints.remember(hintKey(), verified.deviceId());
		}
		identity = verified;
		offeredHint = verified.deviceId();
		generation++;
		if (renewalIdentity == null || !verified.userId().equals(renewalIdentity.userId())
			|| !verified.deviceId().equals(renewalIdentity.deviceId()))
		{
			bindingEpoch = generation;
		}
		outcome = SessionView.Outcome.NONE;
		phase = verified.status() == PluginIdentity.AccountStatus.ACTIVE
			? SessionView.Phase.CONNECTED : SessionView.Phase.PAUSED;
		resetRenewal();
		expiry = cancel(expiry);
		long left = Math.max(0, renewAtMs - parts.clock.millis());
		expiry = parts.scheduler.schedule(() -> parts.work.execute(this::expireOnTimer), Duration.ofMillis(left));
		log.debug("plugin session bound: {} ({})", verified, phase);
		publish();
	}

	/**
	 * Saves a Connect's refresh credential for the verified device on the
	 * storage executor, unless a Log out, another Connect or an origin change
	 * happened before the store's lock was held, or another process saved a
	 * newer connection or logged out since this Connect began. A credential not
	 * saved ends its own server session. Shutdown while saving still saves it.
	 * The session binds only when the answer comes back.
	 */
	private void save(PluginIdentity verified, String refresh)
	{
		ServerOrigin target = origin;
		long asked = generation;
		AccessToken held = token;
		Long baseline = connectBaseline;
		parts.storage.execute(() -> {
			SavedConnections.Save saved = parts.connections.save(target, baseline, verified.deviceId(),
				refresh, () -> saveStillWanted(asked, target));
			SavedConnections.Result result = saved.result;
			boolean unused = result == SavedConnections.Result.OBSOLETE || result == SavedConnections.Result.LOGGED_OUT
				|| result == SavedConnections.Result.SKIPPED;
			if (saved.revision != null && !saveStillWanted(asked, target))
			{
				parts.connections.forgetIfRevision(target, saved.revision);
				unused = true;
			}
			if (unused)
			{
				// The approval created a server session nothing will use. End it with
				// its own credential, which can only end its own family.
				parts.ender.end(target, held, IGNORED);
			}
			ConnectionStore.Failure why = result == SavedConnections.Result.FAILED
				? parts.connections.lastFailure() : null;
			onWork(() -> saved(asked, target, verified, saved, why));
		});
	}

	private boolean saveStillWanted(long asked, ServerOrigin target)
	{
		synchronized (lock)
		{
			return target.equals(origin) && (stopped() ? asked == shutdownGeneration : asked == generation);
		}
	}

	private void saved(long asked, ServerOrigin target, PluginIdentity verified, SavedConnections.Save saved,
		ConnectionStore.Failure why)
	{
		synchronized (lock)
		{
			if (stopped() || asked != generation || !target.equals(origin) || phase != SessionView.Phase.FINISHING)
			{
				if (!stopped() && saved.revision != null)
				{
					parts.storage.execute(() -> parts.connections.forgetIfRevision(target, saved.revision));
				}
				return;
			}
			switch (saved.result)
			{
				case DONE:
					bind(verified);
					break;
				case FAILED:
					// The connection works for this run; only the next start needs Connect again.
					bind(verified);
					storageProblem = why == null ? null : why.message();
					outcome = SessionView.Outcome.STORAGE_FAILED;
					publish();
					break;
				case OBSOLETE:
					log.debug("plugin session: another RuneLite saved a newer connection; resuming it");
					startResume();
					break;
				case LOGGED_OUT:
					log.debug("plugin session: another RuneLite logged out after this Connect began");
					endWith(SessionView.Outcome.LOGGED_OUT);
					break;
				default:
					break;
			}
		}
	}

	private void expireOnTimer()
	{
		synchronized (lock)
		{
			if (!stopped())
			{
				if ((phase == SessionView.Phase.CONNECTED || phase == SessionView.Phase.PAUSED)
					&& parts.clock.millis() >= renewAtMs)
				{
					last401RenewalAtMs = Long.MIN_VALUE;
					startRenewal();
				}
			}
		}
	}

	/** Starts renewal after sleep if scheduled work did not run; true while work must pause. */
	private boolean expireIfDue()
	{
		if (token != null && parts.clock.millis() >= renewAtMs
			&& (phase == SessionView.Phase.CONNECTED || phase == SessionView.Phase.PAUSED))
		{
			last401RenewalAtMs = Long.MIN_VALUE;
			startRenewal();
			return true;
		}
		return token == null;
	}

	/** The credential is gone: Reconnect, without retrying anything. */
	private void signOut(SessionView.Outcome why)
	{
		clearCredential();
		resetRenewal();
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
		resetRenewal();
		generation++;
		outcome = why;
		phase = restingPhase();
		log.debug("plugin session attempt ended: {}", why);
		publish();
	}

	private void clearCredential()
	{
		token = null;
		unsavedRefresh = null;
		savedDevice = null;
		identity = null;
		rechecking = null;
		copyableUrl = null;
		identityCall = cancel(identityCall);
		expiry = cancel(expiry);
	}

	/** After {@link #shutdown()}; nothing changes the session again. */
	private boolean stopped()
	{
		return phase == SessionView.Phase.STOPPED;
	}

	private SessionView.Phase restingPhase()
	{
		if (origin == null)
		{
			return originError != null ? SessionView.Phase.INVALID_ORIGIN : SessionView.Phase.DISCONNECTED;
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
		parts.ui.execute(() -> {
			synchronized (deliveryLock)
			{
				synchronized (lock)
				{
					// A previously queued Sidebar snapshot must not outlive shutdown. The
					// terminal snapshot itself still tells a live listener that its binding ended.
					if (stopped() && view.phase() != SessionView.Phase.STOPPED)
					{
						return;
					}
				}
				listener.onChange(view);
			}
		});
	}

	private SessionView snapshot()
	{
		boolean showsIdentity = phase == SessionView.Phase.CONNECTED || phase == SessionView.Phase.PAUSED
			|| phase == SessionView.Phase.DEVICE_CHANGED;
		// An in-place renewal still names the binding it verified; a startup resume has none yet.
		boolean renewing = phase == SessionView.Phase.RESUMING || phase == SessionView.Phase.UNREACHABLE;
		return new SessionView(phase, outcome, origin == null ? null : origin.toString(),
			phase == SessionView.Phase.INVALID_ORIGIN ? originError : null,
			phase == SessionView.Phase.AWAITING_BROWSER ? copyableUrl : null,
			showsIdentity ? identity : renewing ? renewalIdentity : null,
			phase == SessionView.Phase.DEVICE_CHANGED ? offeredHint : null,
			generation,
			outcome == SessionView.Outcome.STORAGE_FAILED ? storageProblem : null);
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
