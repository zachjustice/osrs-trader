package com.qualityflippingalgorithm.auth;

/** The seam between the session and {@code POST /api/auth/logout}. */
interface SessionEnder
{
	/** Starts one logout with {@code token}; the returned handle cancels it. */
	Scheduler.Cancellable end(ServerOrigin origin, AccessToken token, Result result);

	/** Receives exactly one outcome, on an HTTP dispatcher thread. */
	interface Result
	{
		/** The server ended the session, or already considered the credential invalid (401). */
		void onEnded();

		/** No confirmation: a network error, a timeout, a redirect, or any other status. */
		void onUnconfirmed();
	}
}
