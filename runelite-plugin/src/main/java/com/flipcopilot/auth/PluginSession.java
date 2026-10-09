package com.flipcopilot.auth;

import java.nio.file.Path;
import java.security.SecureRandom;
import java.time.Clock;
import java.time.Duration;
import java.util.Objects;
import java.util.concurrent.Executor;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.RejectedExecutionException;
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
 * it; Log out removes the state this process installed before ending the
 * server session.
 *
 * <b>Other RuneLite processes</b> (issue #234) share the saved connection of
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
 * <b>Exits.</b> Expiry, a 401 and an origin change drop the credential without
 * retrying; restart resumes a saved connection, and anything else needs
 * another Browser approval.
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
		/** The saved-connection operations; they block, so they run on {@code storage} only. */
		SavedConnections connections;
		/** A background executor of its own that runs one saved-connection operation at a time, in order. */
		Executor storage;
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
	/** The generation current when shutdown began, so a Connect bound just before it is still saved. */
	private long shutdownGeneration = -1;
	/** The refresh credential of a Browser authorization awaiting its binding; saved, then dropped. */
	private String unsavedRefresh;
	/** The saved revision read before the running Connect opened Browser; null means none. */
	private Long connectBaseline;
	/** The saved Linked device a resumed credential must match; null outside resume. */
	private String savedDevice;
	/** Why the saved connection is unusable, for {@link SessionView.Outcome#STORAGE_FAILED}. */
	private ConnectionStore.Failure storageFailure;
	/** The storage executor this session made for itself, shut down with it; null in tests. */
	private final ExecutorService ownedStorage;

	/**
	 * @param work        a background executor of its own: operator actions, Browser
	 *                    statuses, the hint file and the expiry timer run there
	 * @param ui          the Sidebar's thread ({@code SwingUtilities::invokeLater})
	 * @param connections the private directory for saved connections, one file per origin
	 */
	public PluginSession(OkHttpClient http, ScheduledExecutorService work, Executor ui, LinkedDeviceHints hints,
		Path connections, String deviceName, Listener listener)
	{
		this(partsFor(http, work, ui, hints, connections), deviceName, listener);
	}

	private static Parts partsFor(OkHttpClient http, ScheduledExecutorService work, Executor ui,
		LinkedDeviceHints hints, Path connections)
	{
		Parts parts = new Parts();
		parts.identity = new OkHttpIdentityCheck(http);
		parts.ender = new OkHttpSessionLogout(http);
		parts.work = work;
		parts.ui = ui;
		parts.scheduler = Scheduler.of(work);
		parts.hints = hints;
		parts.authorization.exchanger = new OkHttpTokenExchange(http);
		parts.connections = new SavedConnections(new ConnectionStore(connections), new OkHttpTokenRefresh(http),
			new SecureRandom());
		parts.storage = Executors.newSingleThreadExecutor(task -> {
			Thread thread = new Thread(task, "flip-copilot-connection");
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
				if (!shutDown && phase == SessionView.Phase.DEVICE_CHANGED)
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
				if (!shutDown && phase == SessionView.Phase.UNREACHABLE && origin != null)
				{
					startResume();
					return;
				}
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
		// Record Log out before shutdown can close the work executor. Everything
		// this method does on the caller thread is local; disk and HTTP run on
		// the storage executor after the personal credential is dropped.
		endSession();
	}

	/**
	 * Plugin shutdown: ends any attempt, drops the credential from memory, and
	 * ignores everything after. The saved connection stays, so the next start
	 * resumes it; a save or refresh already running finishes on its own thread.
	 */
	public void shutdown()
	{
		synchronized (lock)
		{
			shutDown = true;
			attempt = 0;
			shutdownGeneration = generation;
			clearCredential();
			generation++;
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
			if (shutDown || expireIfDue() || phase != SessionView.Phase.CONNECTED)
			{
				return null;
			}
			return new SessionAuthorization(this, generation, origin, identity, token);
		}
	}

	/** True while the session that issued {@code issued} is still connected and bound. */
	public boolean isCurrent(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			return issued != null && issued.issuedBy(this) && !shutDown && issued.generation() == generation
				&& phase == SessionView.Phase.CONNECTED && identity != null;
		}
	}

	/** A personal request got 401: drop the credential and ask for Reconnect. Never retried. */
	public void reportUnauthorized(SessionAuthorization issued)
	{
		synchronized (lock)
		{
			if (!shutDown && issued != null && issued.issuedBy(this) && issued.generation() == generation && token != null)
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
			if (!shutDown && issued != null && issued.issuedBy(this) && issued.generation() == generation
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
		clearCredential();
		generation++;
		long asked = generation;
		outcome = SessionView.Outcome.NONE;
		phase = SessionView.Phase.RESUMING;
		publish();
		parts.storage.execute(() -> {
			SavedConnections.Resume result = parts.connections.resume(target);
			onWork(() -> resumed(asked, target, result));
		});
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

	private void resumed(long asked, ServerOrigin target, SavedConnections.Resume result)
	{
		synchronized (lock)
		{
			if (shutDown || asked != generation || !target.equals(origin) || phase != SessionView.Phase.RESUMING)
			{
				return;
			}
			log.debug("plugin session resume: {}", result);
			switch (result.kind)
			{
				case RESUMED:
					token = result.token;
					tokenExpiresAtMs = parts.clock.millis() + token.expiresInSeconds() * 1000;
					savedDevice = result.deviceId;
					verify();
					break;
				case REJECTED:
					// The server also refuses recovery when the family is revoked before its deadline.
					signOut(result.interrupted ? SessionView.Outcome.RECOVERY_INTERRUPTED : SessionView.Outcome.SIGNED_OUT);
					break;
				case UNAVAILABLE:
					phase = SessionView.Phase.UNREACHABLE;
					publish();
					break;
				case STORAGE:
					storageFailure = result.failure;
					outcome = SessionView.Outcome.STORAGE_FAILED;
					// A failed read or write kept the file as it was, pending request
					// included, so checking again may still recover. Other storage
					// failures need the operator, then Reconnect.
					phase = result.failure == ConnectionStore.Failure.IO
						? SessionView.Phase.UNREACHABLE : SessionView.Phase.RECONNECT_REQUIRED;
					publish();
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
			long asked = generation;
			if (parts.connections != null)
			{
				// Queued behind any save or refresh of this process, so the revision
				// it removes is the newest one this process installed. The executor
				// drains this deletion even if RuneLite shuts down immediately.
				parts.storage.execute(() -> {
					if (parts.connections.forget(heldOrigin) == SavedConnections.Result.FAILED)
					{
						onWork(() -> logoutUnconfirmed(asked));
					}
				});
			}
			if (held == null)
			{
				publish();
				return;
			}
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
					Long baseline = parts.connections.revision(target);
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
			if (shutDown || asked != generation || !target.equals(origin)
				|| phase != SessionView.Phase.AWAITING_BROWSER)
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
					unsavedRefresh = status.token().refreshToken();
					token = status.token().withoutRefresh();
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
			if (shutDown || asked != generation
				|| (phase != SessionView.Phase.FINISHING && phase != SessionView.Phase.RESUMING))
			{
				return;
			}
			identityCall = null;
			PluginIdentity before = rechecking;
			rechecking = null;
			if (savedDevice != null)
			{
				resumedIdentity(answer, failure);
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
	private void resumedIdentity(PluginIdentity answer, IdentityReader.Failure failure)
	{
		String expected = savedDevice;
		savedDevice = null;
		if (failure == IdentityReader.Failure.UNAUTHORIZED)
		{
			signOut(SessionView.Outcome.SIGNED_OUT);
			return;
		}
		if (failure == IdentityReader.Failure.MALFORMED)
		{
			log.debug("plugin session refused an incomplete identity");
			signOut(SessionView.Outcome.IDENTITY_REJECTED);
			return;
		}
		if (failure != null)
		{
			clearCredential();
			generation++;
			phase = SessionView.Phase.UNREACHABLE;
			publish();
			return;
		}
		if (!expected.equals(answer.deviceId()))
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
			if (!shutDown && asked == generation && target.equals(origin))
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

	/**
	 * Saves a Connect's refresh credential for the verified device on the
	 * storage executor, unless a Log out, another Connect or an origin change
	 * happened before the store's lock was held, or another process saved a
	 * newer connection since this Connect began. Shutdown while saving still
	 * saves it. The session binds only when the answer comes back.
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
			if (saved.revision != null && !saveStillWanted(asked, target))
			{
				parts.connections.forgetIfRevision(target, saved.revision);
			}
			if (result == SavedConnections.Result.OBSOLETE)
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
			return target.equals(origin) && (shutDown ? asked == shutdownGeneration : asked == generation);
		}
	}

	private void saved(long asked, ServerOrigin target, PluginIdentity verified, SavedConnections.Save saved,
		ConnectionStore.Failure why)
	{
		synchronized (lock)
		{
			if (shutDown || asked != generation || !target.equals(origin) || phase != SessionView.Phase.FINISHING)
			{
				if (!shutDown && saved.revision != null)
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
					storageFailure = why;
					outcome = SessionView.Outcome.STORAGE_FAILED;
					publish();
					break;
				case OBSOLETE:
					log.debug("plugin session: another RuneLite saved a newer connection; resuming it");
					startResume();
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
		unsavedRefresh = null;
		savedDevice = null;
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
			generation,
			outcome == SessionView.Outcome.STORAGE_FAILED && storageFailure != null ? storageFailure.message() : null);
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
