package com.qualityflippingalgorithm.api;

import okhttp3.HttpUrl;

/**
 * What the authenticated transport needs to speak for one Linked device: the
 * deployment origin, the one-hour bearer access token, and the Linked device
 * the token was minted for. Nothing here selects an Account -- the server
 * resolves that from the token on every request.
 *
 * Plain HTTP is accepted only for a numeric loopback address (a developer's
 * own {@code flip web}); a bearer token is never offered over an unprotected
 * network path.
 */
public final class PluginCredential
{
	private final HttpUrl origin;
	private final String accessToken;
	private final String linkedDeviceId;

	public PluginCredential(String origin, String accessToken, String linkedDeviceId)
	{
		HttpUrl parsed = origin == null ? null : HttpUrl.parse(origin);
		if (parsed == null)
		{
			throw new IllegalArgumentException("server origin is not a URL");
		}
		if (!parsed.isHttps() && !isLoopback(parsed.host()))
		{
			throw new IllegalArgumentException("a bearer token requires an https origin");
		}
		if (accessToken == null || accessToken.isBlank())
		{
			throw new IllegalArgumentException("access token is required");
		}
		if (linkedDeviceId == null || linkedDeviceId.isBlank())
		{
			throw new IllegalArgumentException("linked device id is required");
		}
		this.origin = parsed.newBuilder().encodedPath("/").query(null).fragment(null).build();
		this.accessToken = accessToken;
		this.linkedDeviceId = linkedDeviceId;
	}

	private static boolean isLoopback(String host)
	{
		return host.equals("127.0.0.1") || host.equals("[::1]") || host.equals("::1");
	}

	HttpUrl url(String path)
	{
		return origin.newBuilder().encodedPath(path).build();
	}

	String authorization()
	{
		return "Bearer " + accessToken;
	}

	public String linkedDeviceId()
	{
		return linkedDeviceId;
	}

	/** Never prints the token. */
	@Override
	public String toString()
	{
		return "PluginCredential{origin=" + origin + ", linkedDeviceId=" + linkedDeviceId + "}";
	}
}
