package com.qualityflippingalgorithm.auth;

import java.io.IOException;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.CookieJar;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.RequestBody;
import okhttp3.Response;

/**
 * {@code POST /api/auth/logout} with the bearer captured before the session
 * cleared it: no body, no query, no cookie and no CSRF token, and no redirect
 * followed, so the credential reaches the configured origin and nowhere else.
 */
public final class OkHttpSessionLogout implements SessionEnder
{
	static final String LOGOUT_PATH = "/api/auth/logout";

	private final OkHttpClient client;

	public OkHttpSessionLogout(OkHttpClient httpClient)
	{
		this.client = httpClient.newBuilder()
			.cookieJar(CookieJar.NO_COOKIES)
			.followRedirects(false)
			.followSslRedirects(false)
			.build();
	}

	@Override
	public Scheduler.Cancellable end(ServerOrigin origin, AccessToken token, Result result)
	{
		HttpUrl url = origin.url().newBuilder().encodedPath(LOGOUT_PATH).build();
		Request request = new Request.Builder()
			.url(url)
			.header("Authorization", "Bearer " + token.value())
			.header("Accept", "application/json")
			.post(RequestBody.create(null, new byte[0]))
			.build();
		Call call = client.newCall(request);
		call.enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				result.onUnconfirmed();
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response)
				{
					if (r.isSuccessful() || r.code() == 401)
					{
						result.onEnded();
					}
					else
					{
						result.onUnconfirmed();
					}
				}
			}
		});
		return call::cancel;
	}
}
