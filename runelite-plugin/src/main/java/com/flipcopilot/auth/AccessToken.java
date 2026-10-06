package com.flipcopilot.auth;

/**
 * The bearer credential a successful exchange returns. It exists only in
 * memory: nothing in this package writes it to configuration, a file or a log,
 * and {@link #toString()} never prints it.
 */
public final class AccessToken
{
	private final String value;
	private final long expiresInSeconds;
	private final String scope;

	AccessToken(String value, long expiresInSeconds, String scope)
	{
		this.value = value;
		this.expiresInSeconds = expiresInSeconds;
		this.scope = scope;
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

	@Override
	public String toString()
	{
		return "AccessToken{expiresInSeconds=" + expiresInSeconds + ", scope=" + scope + ", value=redacted}";
	}
}
