package com.flipcopilot.auth;

import com.google.gson.JsonElement;
import com.google.gson.JsonParser;
import java.io.IOException;
import java.time.Duration;
import okhttp3.CookieJar;
import okhttp3.FormBody;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

/**
 * The refresh leg: one {@code POST /api/auth/token} to the configured origin
 * carrying exactly {@code grant_type=refresh_token}, {@code client_id},
 * {@code refresh_token} and {@code refresh_request_id} as a form. Like the code
 * exchange it sends no cookie, Authorization header, client secret, scope,
 * Account or device id, and follows no redirect. The whole call is bounded by
 * {@link #CALL_TIMEOUT}, because the saved connection stays locked while it
 * runs, and it is sent once: OkHttp's silent retry after a lost connection is
 * off, so every resend is an explicit later attempt under the saved request ID.
 */
public final class OkHttpTokenRefresh implements TokenRefresher
{
	static final Duration CALL_TIMEOUT = Duration.ofSeconds(20);
	private static final long MAX_RESPONSE_BYTES = 8 * 1024;

	private final OkHttpClient client;

	public OkHttpTokenRefresh(OkHttpClient httpClient)
	{
		this.client = httpClient.newBuilder()
			.cookieJar(CookieJar.NO_COOKIES)
			.followRedirects(false)
			.followSslRedirects(false)
			.retryOnConnectionFailure(false)
			.callTimeout(CALL_TIMEOUT)
			.build();
	}

	@Override
	public Outcome refresh(ServerOrigin origin, String refreshToken, String requestId)
	{
		HttpUrl url = origin.url().newBuilder().encodedPath(OkHttpTokenExchange.TOKEN_PATH).build();
		Request request = new Request.Builder()
			.url(url)
			.header("Accept", "application/json")
			.post(new FormBody.Builder()
				.add("grant_type", "refresh_token")
				.add("client_id", OkHttpTokenExchange.CLIENT_ID)
				.add("refresh_token", refreshToken)
				.add("refresh_request_id", requestId)
				.build())
			.build();
		try (Response response = client.newCall(request).execute(); ResponseBody body = response.body())
		{
			String text = body == null ? "" : response.peekBody(MAX_RESPONSE_BYTES + 1).string();
			if (response.code() == 200)
			{
				AccessToken token = OkHttpTokenExchange.parse(text, true);
				return token == null ? Outcome.unavailable() : Outcome.issued(token);
			}
			if (response.code() == 400 && isInvalidGrant(text))
			{
				return Outcome.rejected();
			}
			return Outcome.unavailable();
		}
		catch (IOException | RuntimeException e)
		{
			return Outcome.unavailable();
		}
	}

	/** True only for an OAuth error body whose error is exactly invalid_grant. */
	static boolean isInvalidGrant(String body)
	{
		if (body.length() > MAX_RESPONSE_BYTES)
		{
			return false;
		}
		try
		{
			JsonElement error = new JsonParser().parse(body).getAsJsonObject().get("error");
			return error != null && error.isJsonPrimitive() && error.getAsJsonPrimitive().isString()
				&& "invalid_grant".equals(error.getAsString());
		}
		catch (RuntimeException e)
		{
			return false;
		}
	}
}
