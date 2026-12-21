package com.qualityflippingalgorithm.auth;

import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.io.IOException;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.CookieJar;
import okhttp3.FormBody;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

/**
 * The code-for-token leg: one HTTPS {@code POST /api/auth/token} carrying
 * exactly {@code grant_type}, {@code client_id}, {@code code},
 * {@code redirect_uri} and {@code code_verifier} as a form. It sends no
 * cookie, no Authorization header, no client secret, no Account or device id
 * and no requested owner, and follows no redirect: the server names the
 * Account from the code alone. The answer's refresh credential, when present,
 * rides on the {@link AccessToken} to the session, which saves it privately.
 */
public final class OkHttpTokenExchange implements TokenExchanger
{
	static final String CLIENT_ID = "flip-runelite";
	static final String TOKEN_PATH = "/api/auth/token";
	private static final long MAX_RESPONSE_BYTES = 8 * 1024;

	private final OkHttpClient client;

	public OkHttpTokenExchange(OkHttpClient httpClient)
	{
		this.client = httpClient.newBuilder()
			.cookieJar(CookieJar.NO_COOKIES)
			.followRedirects(false)
			.followSslRedirects(false)
			.build();
	}

	@Override
	public Scheduler.Cancellable exchange(HttpUrl origin, Grant grant, Result result)
	{
		HttpUrl url = origin.newBuilder().encodedPath(TOKEN_PATH).build();
		Request request = new Request.Builder()
			.url(url)
			.header("Accept", "application/json")
			.post(new FormBody.Builder()
				.add("grant_type", "authorization_code")
				.add("client_id", CLIENT_ID)
				.add("code", grant.code)
				.add("redirect_uri", grant.redirectUri)
				.add("code_verifier", grant.verifier)
				.build())
			.build();
		Call call = client.newCall(request);
		call.enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				result.onFailure("network");
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (r.code() != 200 || body == null)
					{
						result.onFailure(r.code() >= 500 ? "server" : "rejected");
						return;
					}
					AccessToken token = parse(r.peekBody(MAX_RESPONSE_BYTES + 1).string(), false);
					if (token == null)
					{
						result.onFailure("malformed");
						return;
					}
					result.onToken(token);
				}
				catch (IOException e)
				{
					result.onFailure("network");
				}
			}
		});
		return call::cancel;
	}

	/**
	 * The token in a strictly shaped success body, or null when anything is off.
	 * A refresh_token member, when present, must be a 256-bit unpadded
	 * base64url value; {@code requireRefresh} makes it mandatory.
	 */
	static AccessToken parse(String body, boolean requireRefresh)
	{
		if (body.length() > MAX_RESPONSE_BYTES)
		{
			return null;
		}
		try
		{
			JsonObject object = new JsonParser().parse(body).getAsJsonObject();
			String token = string(object, "access_token");
			String type = string(object, "token_type");
			String scope = string(object, "scope");
			JsonElement expires = object.get("expires_in");
			if (token == null || token.trim().isEmpty() || !"Bearer".equalsIgnoreCase(type) || scope == null
				|| expires == null || !expires.isJsonPrimitive() || !expires.getAsJsonPrimitive().isNumber())
			{
				return null;
			}
			double seconds = expires.getAsDouble();
			if (seconds < 1 || seconds != Math.rint(seconds) || seconds > 366L * 24 * 3600)
			{
				return null;
			}
			String refresh = string(object, "refresh_token");
			if ((object.has("refresh_token") || requireRefresh) && !SavedConnection.isSecret(refresh))
			{
				return null;
			}
			return new AccessToken(token, (long) seconds, scope, refresh);
		}
		catch (RuntimeException e)
		{
			return null;
		}
	}

	/**
	 * The refresh credential of a recovered refresh answer whose access credential
	 * had already expired, or null. That answer has {@code token_type} Bearer, a
	 * {@code scope} and a 256-bit {@code refresh_token}, and no {@code access_token}
	 * or {@code expires_in} member at all; anything else is not this shape.
	 */
	static String parseRefreshOnly(String body)
	{
		if (body.length() > MAX_RESPONSE_BYTES)
		{
			return null;
		}
		try
		{
			JsonObject object = new JsonParser().parse(body).getAsJsonObject();
			String refresh = string(object, "refresh_token");
			if (object.has("access_token") || object.has("expires_in")
				|| !"Bearer".equalsIgnoreCase(string(object, "token_type")) || string(object, "scope") == null
				|| !SavedConnection.isSecret(refresh))
			{
				return null;
			}
			return refresh;
		}
		catch (RuntimeException e)
		{
			return null;
		}
	}

	private static String string(JsonObject object, String member)
	{
		JsonElement value = object.get(member);
		if (value == null || !value.isJsonPrimitive() || !value.getAsJsonPrimitive().isString())
		{
			return null;
		}
		return value.getAsString();
	}
}
