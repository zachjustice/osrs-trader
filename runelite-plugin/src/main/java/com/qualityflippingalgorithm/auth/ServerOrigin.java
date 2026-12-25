package com.qualityflippingalgorithm.auth;

import java.util.Locale;
import okhttp3.HttpUrl;

/**
 * A normalized server origin: an {@code https} origin, or an
 * explicit {@code http} origin on a numeric loopback address
 * ({@code 127.0.0.1} or {@code [::1]}). It never carries user info, a query,
 * a fragment or a path beyond one trailing slash, and two spellings of the
 * same scheme, host and effective port are equal, so they select the same
 * authorization, device hint and local partition. The released plugin uses
 * one fixed origin; the development client may name a local one.
 */
public final class ServerOrigin
{
	private final HttpUrl url;

	private ServerOrigin(HttpUrl url)
	{
		this.url = url;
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
			throw new IllegalArgumentException("Use only the scheme, host and port of the server origin.");
		}
		int authority = trimmed.indexOf("://");
		String scheme = authority < 0 ? "" : trimmed.substring(0, authority).toLowerCase(Locale.ROOT);
		if (!scheme.equals("https") && !scheme.equals("http"))
		{
			throw new IllegalArgumentException("Use an https:// server origin.");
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
			throw new IllegalArgumentException("The server origin must not contain a user name or password.");
		}
		if (!tail.isEmpty() && !tail.equals("/"))
		{
			throw new IllegalArgumentException("Use only the scheme, host and port of the server origin.");
		}

		HttpUrl url = HttpUrl.parse(trimmed);
		if (url == null || url.host().isEmpty() || url.host().endsWith("."))
		{
			throw new IllegalArgumentException("The server origin is not a valid URL.");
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
