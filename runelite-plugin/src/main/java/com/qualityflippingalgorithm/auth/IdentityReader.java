package com.qualityflippingalgorithm.auth;

/** The seam between the session and the {@code GET /api/me} identity read. */
interface IdentityReader
{
	/** Starts one identity read with {@code token}; the returned handle cancels it. */
	Scheduler.Cancellable check(ServerOrigin origin, AccessToken token, Result result);

	/** Why no identity came back. Fixed words only; never server text. */
	enum Failure
	{
		/** 401: the credential is not (or no longer) valid. */
		UNAUTHORIZED,
		/** 403: the server refused this credential the identity read. */
		FORBIDDEN,
		/** A 200 whose body is not a complete Plugin identity, or any other status. */
		MALFORMED,
		/** No answer: a network error, a timeout, or a redirect the check refused to follow. */
		NETWORK,
		/** 5xx. */
		SERVER,
	}

	/** Receives exactly one outcome, on an HTTP dispatcher thread. */
	interface Result
	{
		void onIdentity(PluginIdentity identity);

		void onFailure(Failure failure);

		/** A retryable failure with the server's minimum retry delay, in seconds. */
		default void onFailure(Failure failure, long retryAfterSeconds)
		{
			onFailure(failure);
		}
	}
}
