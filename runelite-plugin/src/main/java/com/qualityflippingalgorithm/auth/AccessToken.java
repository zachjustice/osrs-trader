package com.qualityflippingalgorithm.auth;

/**
 * The bearer credential a successful exchange returns. It exists only in
 * memory: nothing in this package writes it to configuration, a file or a log,
 * and {@link #toString()} never prints it.
 *
 * It may carry the refresh credential issued with it. That one is written
 * only to the private saved-connection file ({@link SavedConnections}) and is
 * never handed to a personal request.
 */
public final class AccessToken
{
	private final String value;
	private final long expiresInSeconds;
	private final String scope;
	private final String refreshToken;

	AccessToken(String value, long expiresInSeconds, String scope)
	{
		this(value, expiresInSeconds, scope, null);
	}

	AccessToken(String value, long expiresInSeconds, String scope, String refreshToken)
	{
		this.value = value;
		this.expiresInSeconds = expiresInSeconds;
		this.scope = scope;
		this.refreshToken = refreshToken;
	}

	/** The secret itself; hand it to the authenticated transport and nowhere else. */
	public String value()
	{
		return value;
	}

	/** The server-stated lifetime, counted from the moment the exchange returned. */
	public long expiresInSeconds()
	{
		return expiresInSeconds;
	}

	public String scope()
	{
		return scope;
	}

	/** The refresh credential issued with this token, or null; for {@link SavedConnections} only. */
	String refreshToken()
	{
		return refreshToken;
	}

	/** The same access credential without its refresh credential. */
	AccessToken withoutRefresh()
	{
		return refreshToken == null ? this : new AccessToken(value, expiresInSeconds, scope);
	}

	@Override
	public String toString()
	{
		return "AccessToken{expiresInSeconds=" + expiresInSeconds + ", scope=" + scope + ", value=redacted"
			+ (refreshToken == null ? "" : ", refreshToken=redacted") + "}";
	}
}
