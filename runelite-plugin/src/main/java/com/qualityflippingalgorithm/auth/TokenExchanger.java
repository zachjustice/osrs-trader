package com.qualityflippingalgorithm.auth;

import okhttp3.HttpUrl;

/** The seam between the attempt state machine and the HTTPS code exchange. */
interface TokenExchanger
{
	/** Starts one exchange; the returned handle cancels it. */
	Scheduler.Cancellable exchange(HttpUrl origin, Grant grant, Result result);

	/** What one exchange sends. Holds secrets; never printed. */
	final class Grant
	{
		final String code;
		final String redirectUri;
		final String verifier;

		Grant(String code, String redirectUri, String verifier)
		{
			this.code = code;
			this.redirectUri = redirectUri;
			this.verifier = verifier;
		}

		@Override
		public String toString()
		{
			return "Grant{redacted}";
		}
	}

	/** Receives exactly one outcome, on an HTTP dispatcher thread. */
	interface Result
	{
		void onToken(AccessToken token);

		/** {@code reason} is a fixed word (network, rejected, server, malformed), never server text. */
		void onFailure(String reason);
	}
}
