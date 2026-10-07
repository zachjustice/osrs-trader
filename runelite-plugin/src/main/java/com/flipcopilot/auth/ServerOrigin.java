package com.flipcopilot.auth;

import java.util.Locale;
import okhttp3.HttpUrl;

/**
 * The normalized server-origin setting: an {@code https} origin, or an
 * explicit {@code http} origin on a numeric loopback address
 * ({@code 127.0.0.1} or {@code [::1]}). It never carries user info, a query,
 * a fragment or a path beyond one trailing slash, and two spellings of the
 * same scheme, host and effective port are equal, so they select the same
 * authorization, device hint and (later) local partition.
 *
 * An empty setting is not an origin: it keeps the loopback {@code flip web}
 * local mode exactly as it was ({@link #isLocalMode}).
 */
public final class ServerOrigin
{
	private final HttpUrl url;

	private ServerOrigin(HttpUrl url)
	{
		this.url = url;
	}

	/** True when the setting is empty, which keeps today's host/port local mode. */
	public static boolean isLocalMode(String raw)
	{
		return raw == null || raw.trim().isEmpty();
	}

	/**
	 * @throws IllegalArgumentException with a short, secret-free reason when
	 *                                  {@code raw} is not an accepted origin
	 */
	public static ServerOrigin parse(String raw)
	{
		String trimmed = raw == null ? "" : raw.trim();
		if (trimmed.indexOf('\\') >= 0)
		{
			throw new IllegalArgumentException("Use only the scheme, host and port of the server address.");
		}
		int authority = trimmed.indexOf("://");
		String scheme = authority < 0 ? "" : trimmed.substring(0, authority).toLowerCase(Locale.ROOT);
		if (!scheme.equals("https") && !scheme.equals("http"))
		{
			throw new IllegalArgumentException("Use an https:// server address.");
		}
		// HttpUrl would quietly resolve "/./" or drop an empty query, so the raw
		// text after the authority is checked before it gets the chance.
		int rest = authority + 3;
		while (rest < trimmed.length() && "/?#".indexOf(trimmed.charAt(rest)) < 0)
		{
			rest++;
		}
		String tail = trimmed.substring(rest);
		if (trimmed.substring(authority + 3, rest).contains("@"))
		{
			throw new IllegalArgumentException("The server address must not contain a user name or password.");
		}
		if (!tail.isEmpty() && !tail.equals("/"))
		{
			throw new IllegalArgumentException("Use only the scheme, host and port of the server address.");
		}

		HttpUrl url = HttpUrl.parse(trimmed);
		if (url == null || url.host().isEmpty() || url.host().endsWith("."))
		{
			throw new IllegalArgumentException("The server address is not a valid URL.");
		}
		if (!url.isHttps() && !isNumericLoopback(url.host()))
		{
			throw new IllegalArgumentException("Plain http is allowed only for 127.0.0.1 or [::1].");
		}
		return new ServerOrigin(url.newBuilder().encodedPath("/").query(null).fragment(null).build());
	}

	private static boolean isNumericLoopback(String host)
	{
		return host.equals("127.0.0.1") || host.equals("::1");
	}

	/** The bare origin with a {@code /} path, for building request URLs. */
	public HttpUrl url()
	{
		return url;
	}

	/** True when {@code other} has this origin's scheme, host and effective port. */
	public boolean sameOrigin(HttpUrl other)
	{
		return other != null && other.scheme().equals(url.scheme()) && other.host().equals(url.host())
			&& other.port() == url.port();
	}

	@Override
	public boolean equals(Object o)
	{
		return o instanceof ServerOrigin && ((ServerOrigin) o).url.equals(url);
	}

	@Override
	public int hashCode()
	{
		return url.hashCode();
	}

	/** The canonical spelling without the trailing slash, for display. */
	@Override
	public String toString()
	{
		String full = url.toString();
		return full.substring(0, full.length() - 1);
	}
}
