package com.flipcopilot.auth;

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
 * <b>Recovery</b> (issue #233). A pending ID found on disk is an operation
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
 * <b>Revisions and other processes</b> (issue #234). Every RuneLite of one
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

	Resume resume(ServerOrigin origin)
	{
		try
		{
			return store.locked(origin, lockWait, file -> {
				SavedConnection saved = file.read();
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
	 * The revision saved for {@code origin} now: a Connect's baseline, read
	 * under the lock before its Browser approval and passed to {@link #save}.
	 * Null when nothing readable is saved or the file could not be read, which
	 * {@link #save} treats as "no connection to keep".
	 */
	Long revision(ServerOrigin origin)
	{
		try
		{
			return store.locked(origin, lockWait, file -> {
				SavedConnection current = file.read();
				return current == null ? null : current.revision();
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
	 * replaced whatever the baseline was: no connection can be lost by it.
	 * Anything else is a newer connection and is left as it is
	 * ({@link Result#OBSOLETE}).
	 */
	Save save(ServerOrigin origin, Long baseline, String deviceId, String refreshToken, BooleanSupplier stillWanted)
	{
		try
		{
			return store.locked(origin, lockWait, file -> {
				if (!stillWanted.getAsBoolean())
				{
					return new Save(Result.SKIPPED, null);
				}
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
				if (current != null && (baseline == null || current.revision() != baseline))
				{
					return new Save(Result.OBSOLETE, null);
				}
				long revision = current == null ? freshRevision() : current.revision() + 1;
				file.write(new SavedConnection(origin.toString(), deviceId, refreshToken, revision, null));
				remember(origin, revision);
				return new Save(Result.DONE, revision);
			});
		}
		catch (ConnectionStore.StoreException e)
		{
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
