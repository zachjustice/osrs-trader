package com.qualityflippingalgorithm.auth;

import java.io.IOException;
import java.time.Duration;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.CookieJar;
import okhttp3.FormBody;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;

/**
 * {@code POST /api/auth/revoke} with the refresh credential Log out removed
 * from disk: exactly {@code client_id}, {@code token} and
 * {@code token_type_hint=refresh_token} as a form, with no cookie,
 * Authorization header, owner or device, and no redirect followed, so the
 * credential reaches the configured origin and nowhere else. The server
 * answers 200 whether or not the credential was still live, so a 200 is the
 * only confirmation; anything else, a timeout included, is unconfirmed.
 */
public final class OkHttpTokenRevocation implements FamilyRevoker
{
	static final String REVOKE_PATH = "/api/auth/revoke";
	static final Duration CALL_TIMEOUT = Duration.ofSeconds(20);

	private final OkHttpClient client;

	public OkHttpTokenRevocation(OkHttpClient httpClient)
	{
		this.client = httpClient.newBuilder()
			.cookieJar(CookieJar.NO_COOKIES)
			.followRedirects(false)
			.followSslRedirects(false)
			.callTimeout(CALL_TIMEOUT)
			.build();
	}

	@Override
	public Scheduler.Cancellable revoke(ServerOrigin origin, String refreshToken, SessionEnder.Result result)
	{
		HttpUrl url = origin.url().newBuilder().encodedPath(REVOKE_PATH).build();
		Request request = new Request.Builder()
			.url(url)
			.header("Accept", "application/json")
			.post(new FormBody.Builder()
				.add("client_id", OkHttpTokenExchange.CLIENT_ID)
				.add("token", refreshToken)
				.add("token_type_hint", "refresh_token")
				.build())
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
					if (r.code() == 200)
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
