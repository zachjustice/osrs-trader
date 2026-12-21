package com.qualityflippingalgorithm.auth;

import java.security.SecureRandom;
import java.time.Duration;
import java.util.Base64;
import java.util.HashMap;
import java.util.Map;
import java.util.function.BooleanSupplier;

/**
 * The saved-connection operations {@link PluginSession} uses, each one whole
 * under the origin's lock in {@link ConnectionStore}: resume a saved
 * connection with a bounded refresh, save the credential a verified Connect
 * received, and forget the state this process installed.
 *
 * <b>Resume</b> rereads the file, durably saves a fresh 256-bit refresh request
 * ID before anything is sent (or reuses one already saved, never minting a new
 * ID for that credential), makes one bounded refresh, and on success replaces
 * the credential and clears the pending ID in the same atomic write. Only then
 * is the lock released. A definitive {@code invalid_grant} removes the file it
 * just read; any other failure leaves the credential and its pending ID for
 * the next attempt.
 *
 * <b>Recovery</b>. A pending ID found on disk is an operation
 * that may have committed on the server without its answer being saved: a
 * timeout, a lost response, or a crash before the replacement write. Resume
 * retries it under that same ID, and for 24 hours the server returns the same
 * successor. When the recovered access credential has already expired the
 * answer carries only the successor ({@link TokenRefresher.Outcome.Kind#REFRESH_ONLY}):
 * it is saved with the pending ID cleared, exactly as a full answer would be,
 * and one more rotation under a fresh, durably saved ID follows inside the
 * same lock. A refusal of a resumed pending operation is reported as
 * {@link Resume#interrupted}, so the Sidebar can explain that recovery is no
 * longer possible without assuming why the server refused it.
 *
 * <b>Revisions and other processes</b>. Every RuneLite of one
 * installation shares this file, and each operation rereads it after taking
 * the lock instead of trusting anything it read before. This object
 * remembers the revision it last read or wrote per origin; {@link #forget}
 * deletes only that revision, so a file another process replaced since is
 * left alone. A Connect reads its baseline revision ({@link #revision}) when
 * it begins, the Browser approval runs with no lock held, and {@link #save}
 * installs the new credential only if the file still holds that baseline:
 * a connection another process saved or rotated in between is newer and is
 * never overwritten ({@link Result#OBSOLETE}). A connection saved where none
 * is starts at a random revision, so a file removed and saved again never
 * repeats a revision a peer still remembers.
 *
 * <b>Log out</b> is installation-wide. Under the lock it durably
 * records a logout revision above every revision so far in a non-secret
 * tombstone, then removes the saved credential, whatever its revision, and
 * hands that credential back for remote revocation; nothing that could
 * reconnect is kept. Revisions saved later are numbered above the tombstone,
 * and a saved connection at or below it is one a logout ended before it
 * could remove it. Each process remembers the tombstone it last saw: a
 * different one means another process logged out since, which
 * {@link #loggedOutSince} reports before personal work starts, and
 * {@link #resume} reports before anything is sent ({@link Resume.Kind#LOGGED_OUT}).
 * A Connect whose baseline predates the tombstone saves nothing
 * ({@link Result#LOGGED_OUT}); one begun after it saves as usual.
 *
 * Every method blocks on the file system and network: call it from a
 * background executor, never the Sidebar or client thread. Nothing here logs.
 */
final class SavedConnections
{
	/** How long an operation waits for another holder of the lock before deferring. */
	static final Duration LOCK_WAIT = Duration.ofSeconds(5);
	/**
	 * Refreshes one resume may send under the lock: the resumed or new operation,
	 * plus one rotation after a {@link TokenRefresher.Outcome.Kind#REFRESH_ONLY} answer.
	 */
	static final int MAX_SENDS = 2;
	/**
	 * Lock waits one Log out makes before giving up. A peer's refresh holds the
	 * lock for at most {@link #MAX_SENDS} bounded calls; Log out waits it out
	 * rather than leave the credential on disk.
	 */
	static final int LOGOUT_LOCK_ATTEMPTS = 12;
	/** The most a revision saved over a tombstone skips past it, so a removed file's revision is unlikely to repeat. */
	private static final long REVISION_SPREAD = 1L << 24;

	/** What {@link #resume} found. */
	static final class Resume
	{
		enum Kind
		{
			/** Nothing saved for this origin. */
			NONE,
			/** Refreshed: {@link #token} is live and {@link #deviceId} is the saved, verified device. */
			RESUMED,
			/** The server refused the saved credential for good; the file is gone. */
			REJECTED,
			/** No usable answer, or another RuneLite held the lock; the saved state is kept. */
			UNAVAILABLE,
			/** The private file could not be used safely; {@link #failure} says why. */
			STORAGE,
			/** Another process logged out since this one last looked; nothing was sent. */
			LOGGED_OUT,
		}

		final Kind kind;
		final AccessToken token;
		final String deviceId;
		final ConnectionStore.Failure failure;
		/** On {@link Kind#REJECTED}: the refused request was an interrupted operation resumed by its saved ID. */
		final boolean interrupted;
		final long retryAfterSeconds;
		final boolean protocol;
		/** On {@link Kind#UNAVAILABLE}: the server refused the refresh with a client error other than invalid_grant. */
		final boolean incompatible;

		private Resume(Kind kind, AccessToken token, String deviceId, ConnectionStore.Failure failure)
		{
			this(kind, token, deviceId, failure, false, -1, false, false);
		}

		private Resume(Kind kind, AccessToken token, String deviceId, ConnectionStore.Failure failure, boolean interrupted)
		{
			this(kind, token, deviceId, failure, interrupted, -1, false, false);
		}

		private Resume(Kind kind, AccessToken token, String deviceId, ConnectionStore.Failure failure,
			boolean interrupted, long retryAfterSeconds, boolean protocol, boolean incompatible)
		{
			this.incompatible = incompatible;
			this.kind = kind;
			this.token = token;
			this.deviceId = deviceId;
			this.failure = failure;
			this.interrupted = interrupted;
			this.retryAfterSeconds = retryAfterSeconds;
			this.protocol = protocol;
		}

		@Override
		public String toString()
		{
			return "SavedConnections.Resume{" + kind + (failure == null ? "" : ", " + failure)
				+ (interrupted ? ", interrupted" : "") + "}";
		}
	}

	/** What {@link #save} and {@link #forget} did. */
	enum Result
	{
		DONE,
		/** {@link #save}: the session no longer wanted it. {@link #forget}: a newer revision is not this process's. */
		SKIPPED,
		/**
		 * {@link #save}: the file no longer holds the Connect's baseline; another
		 * process saved or rotated a connection since, and nothing was written.
		 */
		OBSOLETE,
		/** The store refused or failed; see the session's outcome. */
		FAILED,
		/** {@link #save}: a Log out happened after the Connect's baseline; nothing was written. */
		LOGGED_OUT,
	}

	/** What {@link #logout} did, and the credential it removed for remote revocation. */
	static final class Logout
	{
		final Result result;
		/** The removed refresh credential (current or a consumed predecessor), or null when none was saved. */
		final String refreshToken;

		Logout(Result result, String refreshToken)
		{
			this.result = result;
			this.refreshToken = refreshToken;
		}

		@Override
		public String toString()
		{
			return "SavedConnections.Logout{" + result + ", credential=" + (refreshToken != null) + "}";
		}
	}

	/** Result of the unlocked logout-tombstone check before personal work. */
	static final class LogoutCheck
	{
		final boolean loggedOut;
		final ConnectionStore.Failure failure;

		LogoutCheck(boolean loggedOut, ConnectionStore.Failure failure)
		{
			this.loggedOut = loggedOut;
			this.failure = failure;
		}
	}

	/** A save's result and the exact revision it installed, if any. */
	static final class Save
	{
		final Result result;
		final Long revision;

		Save(Result result, Long revision)
		{
			this.result = result;
			this.revision = revision;
		}
	}

	private final ConnectionStore store;
	private final TokenRefresher refresher;
	private final SecureRandom random;
	private final Duration lockWait;
	private final Map<ServerOrigin, Long> known = new HashMap<>();
	/** The tombstone this process last saw per origin, null meaning none; absent until it first looked. */
	private final Map<ServerOrigin, Long> seenLogout = new HashMap<>();
	private volatile ConnectionStore.Failure lastFailure;

	SavedConnections(ConnectionStore store, TokenRefresher refresher, SecureRandom random)
	{
		this(store, refresher, random, LOCK_WAIT);
	}

	SavedConnections(ConnectionStore store, TokenRefresher refresher, SecureRandom random, Duration lockWait)
	{
		this.store = store;
		this.refresher = refresher;
		this.random = random;
		this.lockWait = lockWait;
	}

	/** True when something is saved for {@code origin}. Reads no secret. */
	boolean exists(ServerOrigin origin)
	{
		return store.exists(origin);
	}

	/** The failure behind the last {@link Result#FAILED}, for the Sidebar's wording. */
	ConnectionStore.Failure lastFailure()
	{
		return lastFailure;
	}

	Resume resume(ServerOrigin origin, BooleanSupplier current)
	{
		try
		{
			return store.locked(origin, lockWait, current, file -> {
				SavedConnection saved = file.read();
				Long logout = file.logoutRevision();
				boolean loggedOutSince = see(origin, logout);
				if (saved != null && ended(saved, logout))
				{
					// A Log out recorded its tombstone and stopped before removing this.
					file.delete();
					forgetRevision(origin);
					return new Resume(Resume.Kind.LOGGED_OUT, null, null, null);
				}
				if (loggedOutSince)
				{
					// Observe the logout before refreshing; a newer Connect's file is left alone.
					forgetRevision(origin);
					return new Resume(Resume.Kind.LOGGED_OUT, null, null, null);
				}
				if (saved == null)
				{
					forgetRevision(origin);
					return new Resume(Resume.Kind.NONE, null, null, null);
				}
				boolean interrupted = saved.pendingRequestId() != null;
				for (int sends = 1; ; sends++)
				{
					String requestId = saved.pendingRequestId();
					if (requestId == null)
					{
						// Durable before anything is sent: a failed write sends nothing.
						saved = saved.pending(newRequestId());
						requestId = saved.pendingRequestId();
						file.write(saved);
					}
					remember(origin, saved.revision());
					TokenRefresher.Outcome outcome = refresher.refresh(origin, saved.refreshToken(), requestId);
					switch (outcome.kind)
					{
						case ISSUED:
							SavedConnection next = saved.rotated(outcome.token.refreshToken());
							file.write(next);
							remember(origin, next.revision());
							return new Resume(Resume.Kind.RESUMED, outcome.token.withoutRefresh(), saved.deviceId(), null);
						case REFRESH_ONLY:
							saved = saved.rotated(outcome.refreshToken);
							file.write(saved);
							remember(origin, saved.revision());
							interrupted = false;
							if (sends >= MAX_SENDS)
							{
								return new Resume(Resume.Kind.UNAVAILABLE, null, null, null);
							}
							break;
						case REJECTED:
							file.delete();
							forgetRevision(origin);
							return new Resume(Resume.Kind.REJECTED, null, null, null, interrupted);
						default:
							return new Resume(Resume.Kind.UNAVAILABLE, null, null, null, false,
								outcome.retryAfterSeconds, outcome.protocol, outcome.incompatible);
					}
				}
			});
		}
		catch (ConnectionStore.StoreException e)
		{
			if (e.failure() == ConnectionStore.Failure.BUSY)
			{
				return new Resume(Resume.Kind.UNAVAILABLE, null, null, null);
			}
			return new Resume(Resume.Kind.STORAGE, null, null, e.failure());
		}
	}

	/**
	 * The revision of the state for {@code origin} now: a Connect's baseline,
	 * read under the lock before its Browser approval and passed to
	 * {@link #save}. It is the live saved connection's revision, else the logout
	 * tombstone's. Null when neither is there or the file could not be read,
	 * which {@link #save} treats as "no connection to keep" but older than any
	 * logout.
	 */
	Long revision(ServerOrigin origin, BooleanSupplier stillWanted)
	{
		try
		{
			return store.locked(origin, lockWait, stillWanted, file -> {
				SavedConnection current = file.read();
				Long logout = file.logoutRevision();
				see(origin, logout);
				return current != null && !ended(current, logout) ? Long.valueOf(current.revision()) : logout;
			});
		}
		catch (ConnectionStore.StoreException e)
		{
			return null;
		}
	}

	/**
	 * Saves the credential a Connect received for the verified {@code deviceId},
	 * but only if {@code stillWanted} holds once the lock is held (a Log out or
	 * another Connect in between means this credential must not be installed)
	 * and the file still holds {@code baseline}, the revision {@link #revision}
	 * read when the Connect began. Nothing saved, or an unreadable file, is
	 * replaced whatever the baseline was (no connection can be lost by it),
	 * unless a Log out recorded since the baseline: then nothing is written
	 * ({@link Result#LOGGED_OUT}), so a Connect begun before it cannot undo it.
	 * Anything else is a newer connection and is left as it is
	 * ({@link Result#OBSOLETE}).
	 */
	Save save(ServerOrigin origin, Long baseline, String deviceId, String refreshToken, BooleanSupplier stillWanted)
	{
		try
		{
			return store.locked(origin, lockWait, stillWanted, file -> {
				SavedConnection current = null;
				try
				{
					current = file.read();
				}
				catch (ConnectionStore.StoreException e)
				{
					if (e.failure() != ConnectionStore.Failure.CORRUPT)
					{
						throw e;
					}
				}
				Long logout = file.logoutRevision();
				if (current != null && ended(current, logout))
				{
					current = null;
				}
				if (current != null && (baseline == null || current.revision() != baseline))
				{
					return new Save(Result.OBSOLETE, null);
				}
				if (current == null && logout != null && (baseline == null || baseline < logout))
				{
					return new Save(Result.LOGGED_OUT, null);
				}
				long revision = current != null ? current.revision() + 1
					: logout != null ? logout + 1 + Math.floorMod(random.nextLong(), REVISION_SPREAD) : freshRevision();
				file.write(new SavedConnection(origin.toString(), deviceId, refreshToken, revision, null));
				remember(origin, revision);
				see(origin, logout);
				return new Save(Result.DONE, revision);
			});
		}
		catch (ConnectionStore.StoreException e)
		{
			if (!stillWanted.getAsBoolean())
			{
				return new Save(Result.SKIPPED, null);
			}
			lastFailure = e.failure();
			return new Save(Result.FAILED, null);
		}
	}

	/** Delete only the particular credential written by a stale Connect. */
	Result forgetIfRevision(ServerOrigin origin, long revision)
	{
		try
		{
			return store.locked(origin, lockWait, file -> {
				SavedConnection current = file.read();
				if (current == null || current.revision() != revision)
				{
					return Result.SKIPPED;
				}
				file.delete();
				forgetRevision(origin);
				return Result.DONE;
			});
		}
		catch (ConnectionStore.StoreException e)
		{
			lastFailure = e.failure();
			return Result.FAILED;
		}
	}

	/**
	 * Removes the saved state for {@code origin} if it is still the revision this
	 * process last read or wrote. Nothing saved counts as done.
	 */
	Result forget(ServerOrigin origin)
	{
		try
		{
			return store.locked(origin, lockWait, file -> {
				SavedConnection current;
				try
				{
					current = file.read();
				}
				catch (ConnectionStore.StoreException e)
				{
					if (e.failure() != ConnectionStore.Failure.CORRUPT)
					{
						throw e;
					}
					// An unreadable file cannot sign anyone in; it is replaced on the next Connect.
					return Result.DONE;
				}
				Long mine = revisionOf(origin);
				if (current == null)
				{
					forgetRevision(origin);
					return Result.DONE;
				}
				if (mine == null || current.revision() != mine)
				{
					return Result.SKIPPED;
				}
				file.delete();
				forgetRevision(origin);
				return Result.DONE;
			});
		}
		catch (ConnectionStore.StoreException e)
		{
			lastFailure = e.failure();
			return Result.FAILED;
		}
	}

	/**
	 * Log out of the installation: under the lock, durably record a logout
	 * revision above the saved one and any earlier tombstone, then remove the
	 * saved credential whatever its revision, and return it so the caller can
	 * revoke its family. The tombstone is written first, so a crash in between
	 * leaves a connection {@link #resume} recognizes as ended. A lock held
	 * elsewhere, by a peer's bounded refresh, is waited for up to
	 * {@link #LOGOUT_LOCK_ATTEMPTS} times; the credential it rotated is the one
	 * removed and returned.
	 */
	Logout logout(ServerOrigin origin)
	{
		for (int attempt = 1; ; attempt++)
		{
			try
			{
				return store.locked(origin, lockWait, file -> {
					SavedConnection current;
					try
					{
						current = file.read();
					}
					catch (ConnectionStore.StoreException e)
					{
						if (e.failure() != ConnectionStore.Failure.CORRUPT)
						{
							throw e;
						}
						// Unreadable: no credential to revoke, but it is removed all the same.
						current = null;
					}
					Long logout = file.logoutRevision();
					long revision = current == null && logout == null ? freshRevision()
						: Math.max(current == null ? 0 : current.revision(), logout == null ? 0 : logout) + 1;
					file.writeLogout(revision);
					file.delete();
					forgetRevision(origin);
					see(origin, revision);
					return new Logout(Result.DONE, current == null ? null : current.refreshToken());
				});
			}
			catch (ConnectionStore.StoreException e)
			{
				if (e.failure() == ConnectionStore.Failure.BUSY && attempt < LOGOUT_LOCK_ATTEMPTS)
				{
					continue;
				}
				lastFailure = e.failure();
				return new Logout(Result.FAILED, null);
			}
		}
	}

	/**
	 * True when another process logged out of {@code origin} since this one last
	 * looked under the lock. Reads the non-secret tombstone without the lock and
	 * never blocks on another process, so a personal request can ask before it
	 * starts. An unreadable tombstone returns a storage failure, which also
	 * blocks personal work but does not establish that a peer logged out.
	 */
	LogoutCheck loggedOutSince(ServerOrigin origin)
	{
		Long now;
		try
		{
			now = store.peekLogout(origin);
		}
		catch (ConnectionStore.StoreException e)
		{
			return new LogoutCheck(false, e.failure());
		}
		synchronized (this)
		{
			return new LogoutCheck(now != null && seenLogout.containsKey(origin)
				&& !now.equals(seenLogout.get(origin)), null);
		}
	}

	/** A saved connection a logout ended: at or below the tombstone's revision. */
	private static boolean ended(SavedConnection saved, Long logout)
	{
		return logout != null && saved.revision() <= logout;
	}

	/**
	 * Records {@code logout} as the tombstone this process has seen for
	 * {@code origin}, and reports whether it differs from one seen before.
	 */
	private synchronized boolean see(ServerOrigin origin, Long logout)
	{
		boolean looked = seenLogout.containsKey(origin);
		Long before = seenLogout.put(origin, logout);
		return looked && logout != null && !logout.equals(before);
	}

	/**
	 * A random first revision in [1, 2^40]: far below where a revision stops
	 * being exact in JSON, and unlikely to repeat one a peer remembers from a
	 * file that was removed since.
	 */
	private long freshRevision()
	{
		return 1 + (random.nextLong() >>> 24);
	}

	private String newRequestId()
	{
		byte[] raw = new byte[32];
		random.nextBytes(raw);
		return Base64.getUrlEncoder().withoutPadding().encodeToString(raw);
	}

	private synchronized void remember(ServerOrigin origin, long revision)
	{
		known.put(origin, revision);
	}

	private synchronized Long revisionOf(ServerOrigin origin)
	{
		return known.get(origin);
	}

	private synchronized void forgetRevision(ServerOrigin origin)
	{
		known.remove(origin);
	}

	@Override
	public String toString()
	{
		return "SavedConnections";
	}
}
