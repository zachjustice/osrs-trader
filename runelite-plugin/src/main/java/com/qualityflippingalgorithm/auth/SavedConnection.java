package com.qualityflippingalgorithm.auth;

import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.util.UUID;

/**
 * What one installation keeps between runs for one server origin: the
 * canonical origin, the Linked device {@code /api/me} verified, the refresh
 * credential, a local revision that every write increments, and the refresh
 * request ID of an operation that may have reached the server and not come
 * back. The access credential is never part of it.
 *
 * Holds secrets: {@link #toString()} prints neither the credential nor the
 * request ID, and nothing here logs.
 */
final class SavedConnection
{
	static final int FORMAT = 1;
	/** Unpadded base64url of 256 bits, the spelling the server mints and accepts. */
	private static final int SECRET_CHARS = 43;

	private final String origin;
	private final String deviceId;
	private final String refreshToken;
	private final long revision;
	private final String pendingRequestId;

	SavedConnection(String origin, String deviceId, String refreshToken, long revision, String pendingRequestId)
	{
		this.origin = origin;
		this.deviceId = deviceId;
		this.refreshToken = refreshToken;
		this.revision = revision;
		this.pendingRequestId = pendingRequestId;
	}

	String origin()
	{
		return origin;
	}

	String deviceId()
	{
		return deviceId;
	}

	String refreshToken()
	{
		return refreshToken;
	}

	long revision()
	{
		return revision;
	}

	/** The saved ID of a refresh that may already have reached the server, or null. */
	String pendingRequestId()
	{
		return pendingRequestId;
	}

	/** The same credential with {@code requestId} saved as pending, one revision on. */
	SavedConnection pending(String requestId)
	{
		return new SavedConnection(origin, deviceId, refreshToken, revision + 1, requestId);
	}

	/** The replacement credential, the pending ID cleared, one revision on. */
	SavedConnection rotated(String replacement)
	{
		return new SavedConnection(origin, deviceId, replacement, revision + 1, null);
	}

	String toJson()
	{
		JsonObject object = new JsonObject();
		object.addProperty("format", FORMAT);
		object.addProperty("origin", origin);
		object.addProperty("device_id", deviceId);
		object.addProperty("refresh_token", refreshToken);
		object.addProperty("revision", revision);
		if (pendingRequestId != null)
		{
			object.addProperty("pending_request_id", pendingRequestId);
		}
		return object.toString();
	}

	/** The saved state, or null when {@code json} is not exactly this format for {@code expectedOrigin}. */
	static SavedConnection parse(String json, String expectedOrigin)
	{
		try
		{
			JsonObject object = new JsonParser().parse(json).getAsJsonObject();
			JsonElement format = object.get("format");
			JsonElement revision = object.get("revision");
			String origin = string(object, "origin");
			String deviceId = string(object, "device_id");
			String refresh = string(object, "refresh_token");
			String pending = string(object, "pending_request_id");
			if (format == null || !format.isJsonPrimitive() || format.getAsInt() != FORMAT
				|| revision == null || !revision.isJsonPrimitive() || !revision.getAsJsonPrimitive().isNumber()
				|| !expectedOrigin.equals(origin) || !isCanonicalUuid(deviceId) || !isSecret(refresh)
				|| (object.has("pending_request_id") && !isSecret(pending)))
			{
				return null;
			}
			long rev = revision.getAsLong();
			if (rev < 0 || rev != revision.getAsDouble())
			{
				return null;
			}
			return new SavedConnection(origin, deviceId, refresh, rev, pending);
		}
		catch (RuntimeException e)
		{
			return null;
		}
	}

	static boolean isSecret(String value)
	{
		if (value == null || value.length() != SECRET_CHARS)
		{
			return false;
		}
		for (int i = 0; i < value.length(); i++)
		{
			char c = value.charAt(i);
			if (!(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'))
			{
				return false;
			}
		}
		// 43 characters carry 258 bits; the last must leave the two spare bits zero.
		return "AEIMQUYcgkosw048".indexOf(value.charAt(SECRET_CHARS - 1)) >= 0;
	}

	private static boolean isCanonicalUuid(String raw)
	{
		try
		{
			return raw != null && UUID.fromString(raw).toString().equals(raw);
		}
		catch (IllegalArgumentException e)
		{
			return false;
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

	@Override
	public String toString()
	{
		return "SavedConnection{origin=" + origin + ", deviceId=" + deviceId + ", revision=" + revision
			+ ", pending=" + (pendingRequestId != null) + ", refreshToken=redacted}";
	}
}
