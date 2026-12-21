package com.qualityflippingalgorithm.auth;

import java.io.IOException;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.CookieJar;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

/**
 * {@code GET /api/me} with a fresh bearer: no query, no body, no cookie, and
 * no redirect followed, so the credential reaches the configured origin and
 * nowhere else. The answer is the identity to bind, or why there is none.
 */
public final class OkHttpIdentityCheck implements IdentityReader
{
	static final String ME_PATH = "/api/me";

	private final OkHttpClient client;

	public OkHttpIdentityCheck(OkHttpClient httpClient)
	{
		this.client = httpClient.newBuilder()
			.cookieJar(CookieJar.NO_COOKIES)
			.followRedirects(false)
			.followSslRedirects(false)
			.build();
	}

	@Override
	public Scheduler.Cancellable check(ServerOrigin origin, AccessToken token, Result result)
	{
		HttpUrl url = origin.url().newBuilder().encodedPath(ME_PATH).build();
		Request request = new Request.Builder()
			.url(url)
			.header("Authorization", "Bearer " + token.value())
			.header("Accept", "application/json")
			.get()
			.build();
		Call call = client.newCall(request);
		call.enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				result.onFailure(Failure.NETWORK);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					int code = r.code();
					if (code == 401)
					{
						result.onFailure(Failure.UNAUTHORIZED);
						return;
					}
					if (code == 403)
					{
						result.onFailure(Failure.FORBIDDEN);
						return;
					}
					if (code >= 300 && code < 400)
					{
						result.onFailure(Failure.NETWORK);
						return;
					}
					if (code >= 500)
					{
						result.onFailure(Failure.SERVER, retryAfterSeconds(r.header("Retry-After")));
						return;
					}
					if (code == 429)
					{
						result.onFailure(Failure.NETWORK, retryAfterSeconds(r.header("Retry-After")));
						return;
					}
					if (code != 200 || body == null)
					{
						result.onFailure(Failure.MALFORMED);
						return;
					}
					PluginIdentity identity = PluginIdentity.parse(r.peekBody(PluginIdentity.MAX_BODY_CHARS + 1).string());
					if (identity == null)
					{
						result.onFailure(Failure.MALFORMED);
						return;
					}
					result.onIdentity(identity);
				}
				catch (IOException e)
				{
					result.onFailure(Failure.NETWORK);
				}
			}
		});
		return call::cancel;
	}

	private static long retryAfterSeconds(String header)
	{
		try
		{
			return header == null ? -1 : Math.max(-1, Long.parseLong(header.trim()));
		}
		catch (NumberFormatException e)
		{
			return -1;
		}
	}
}
