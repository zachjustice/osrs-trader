package com.flipcopilot.auth;

/**
 * What one authorization attempt looks like to the Sidebar. Statuses never
 * carry a code, verifier or state; {@link #token()} is the one secret and only
 * on {@link Phase#AUTHORIZED}.
 */
public final class AuthorizationStatus
{
	public enum Phase
	{
		/** No attempt is running and none has finished since the last reset. */
		IDLE,
		/** The listener is up and the Browser has been asked to open the page. */
		AWAITING_BROWSER,
		/** The Browser answered with a code and the exchange is in flight. */
		EXCHANGING,
		/** The exchange returned a credential. */
		AUTHORIZED,
		/** The operator refused in the Browser. */
		DENIED,
		/** The two-minute deadline passed with no valid callback. */
		TIMED_OUT,
		/** The operator cancelled, or logout or shutdown ended the attempt. */
		CANCELLED,
		/** The Browser returned an OAuth error other than a denial. */
		REFUSED,
		/** The code exchange failed; another Browser authorization is needed. */
		EXCHANGE_FAILED,
		/** Neither loopback address bound; no attempt was created. */
		BIND_FAILED,
	}

	private final long attempt;
	private final Phase phase;
	private final String copyableUrl;
	private final AccessToken token;

	private AuthorizationStatus(long attempt, Phase phase, String copyableUrl, AccessToken token)
	{
		this.attempt = attempt;
		this.phase = phase;
		this.copyableUrl = copyableUrl;
		this.token = token;
	}

	static AuthorizationStatus of(long attempt, Phase phase)
	{
		return new AuthorizationStatus(attempt, phase, null, null);
	}

	static AuthorizationStatus awaitingBrowser(long attempt, String copyableUrl)
	{
		return new AuthorizationStatus(attempt, Phase.AWAITING_BROWSER, copyableUrl, null);
	}

	static AuthorizationStatus authorized(long attempt, AccessToken token)
	{
		return new AuthorizationStatus(attempt, Phase.AUTHORIZED, null, token);
	}

	/** The attempt this status belongs to; 0 when no attempt was created. */
	public long attempt()
	{
		return attempt;
	}

	public Phase phase()
	{
		return phase;
	}

	/**
	 * The authorization URL to show for copying, present on every
	 * {@link Phase#AWAITING_BROWSER} status because RuneLite's launcher never
	 * reports that the Browser failed to open. The listener stays up while it is
	 * shown.
	 */
	public String copyableUrl()
	{
		return copyableUrl;
	}

	/** The credential, on {@link Phase#AUTHORIZED} only. */
	public AccessToken token()
	{
		return token;
	}

	@Override
	public String toString()
	{
		return "AuthorizationStatus{attempt=" + attempt + ", phase=" + phase + "}";
	}
}
