package com.qualityflippingalgorithm.auth;

/**
 * The seam between {@link SavedConnections} and the refresh_token grant. It is
 * synchronous on purpose: the caller holds the saved connection's lock for the
 * whole bounded exchange, so the call must return (or time out) before the
 * lock is released.
 */
interface TokenRefresher
{
	/** Sends one refresh of {@code refreshToken} under {@code requestId}. Never throws. */
	Outcome refresh(ServerOrigin origin, String refreshToken, String requestId);

	/** What one refresh came back with. */
	final class Outcome
	{
		enum Kind
		{
			/** A strictly shaped success: a new access credential and its replacement refresh credential. */
			ISSUED,
			/**
			 * A recovered success whose access credential had already expired: the server
			 * returned only the replacement refresh credential ({@link #refreshToken}). It must
			 * be saved, then rotated again for a usable access credential.
			 */
			REFRESH_ONLY,
			/** A definitive {@code invalid_grant}: the saved credential can never work again. */
			REJECTED,
			/**
			 * No usable answer: a network failure, timeout, redirect, 429, 5xx,
			 * another refusal ({@link #incompatible}) or an unusable success body
			 * ({@link #protocol}). The saved credential and its pending request stay
			 * for a later attempt.
			 */
			UNAVAILABLE,
		}

		final Kind kind;
		/** On {@link Kind#ISSUED} only; carries the replacement refresh credential. */
		final AccessToken token;
		/** On {@link Kind#REFRESH_ONLY} only: the replacement refresh credential. */
		final String refreshToken;
		/** Retry-After on an unavailable response, in seconds; -1 when absent. */
		final long retryAfterSeconds;
		/** A successful HTTP response whose body cannot be used. */
		final boolean protocol;
		/**
		 * A client error other than {@code invalid_grant}, 408 or 429: the server does not
		 * take this request, so the address or the server's version is wrong for this plugin.
		 */
		final boolean incompatible;

		private Outcome(Kind kind, AccessToken token, String refreshToken, long retryAfterSeconds)
		{
			this(kind, token, refreshToken, retryAfterSeconds, false, false);
		}

		private Outcome(Kind kind, AccessToken token, String refreshToken, long retryAfterSeconds, boolean protocol,
			boolean incompatible)
		{
			this.incompatible = incompatible;
			this.kind = kind;
			this.token = token;
			this.refreshToken = refreshToken;
			this.retryAfterSeconds = retryAfterSeconds;
			this.protocol = protocol;
		}

		private Outcome(Kind kind, AccessToken token)
		{
			this(kind, token, null, -1);
		}

		static Outcome issued(AccessToken token)
		{
			return new Outcome(Kind.ISSUED, token);
		}

		static Outcome refreshOnly(String refreshToken)
		{
			return new Outcome(Kind.REFRESH_ONLY, null, refreshToken, -1);
		}

		static Outcome rejected()
		{
			return new Outcome(Kind.REJECTED, null);
		}

		static Outcome unavailable()
		{
			return new Outcome(Kind.UNAVAILABLE, null);
		}

		static Outcome unavailable(long retryAfterSeconds)
		{
			return new Outcome(Kind.UNAVAILABLE, null, null, retryAfterSeconds);
		}

		static Outcome unusableSuccess()
		{
			return new Outcome(Kind.UNAVAILABLE, null, null, -1, true, false);
		}

		static Outcome incompatible()
		{
			return new Outcome(Kind.UNAVAILABLE, null, null, -1, false, true);
		}

		@Override
		public String toString()
		{
			return "TokenRefresher.Outcome{" + kind + "}";
		}
	}
}
