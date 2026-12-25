package com.qualityflippingalgorithm.auth;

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
 *
 * A 200 is either the full credential answer or, for a recovered refresh whose
 * access credential had expired, exactly {@code token_type},
 * {@code scope} and {@code refresh_token} with neither {@code access_token} nor
 * {@code expires_in}: {@link Outcome.Kind#REFRESH_ONLY}. Any other body,
 * including half of that pair, is unusable and keeps the pending request. A
 * 400 {@code invalid_grant} is the only definitive refusal; any other client
 * error but 408 and 429 is {@link Outcome#incompatible}, which also keeps it.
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
				if (token != null)
				{
					return Outcome.issued(token);
				}
				String refreshOnly = OkHttpTokenExchange.parseRefreshOnly(text);
				return refreshOnly == null ? Outcome.unusableSuccess() : Outcome.refreshOnly(refreshOnly);
			}
			if (response.code() == 400 && isInvalidGrant(text))
			{
				return Outcome.rejected();
			}
			if (isIncompatible(response.code()))
			{
				return Outcome.incompatible();
			}
			String retryAfter = response.header("Retry-After");
			if (retryAfter != null)
			{
				try
				{
					return Outcome.unavailable(Math.max(-1, Long.parseLong(retryAfter.trim())));
				}
				catch (RuntimeException ignored)
				{
					// A missing or malformed header uses the normal backoff.
				}
			}
			return Outcome.unavailable();
		}
		catch (IOException | RuntimeException e)
		{
			return Outcome.unavailable();
		}
	}

	/**
	 * A client error that waiting cannot cure: anything 4xx but a timeout (408) or a rate limit (429).
	 * Only invalid_grant ends the saved credential, so this keeps it and asks the operator to check
	 * that the plugin and server versions match.
	 */
	static boolean isIncompatible(int status)
	{
		return status >= 400 && status < 500 && status != 408 && status != 429;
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
