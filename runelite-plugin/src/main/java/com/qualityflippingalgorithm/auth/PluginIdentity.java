package com.qualityflippingalgorithm.auth;

import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.util.UUID;

/**
 * The Account and Linked device a Plugin credential speaks for, exactly as
 * {@code GET /api/me} reported it. This is the only source of identity: a
 * device hint the Plugin sent is never trusted in its place.
 */
public final class PluginIdentity
{
	/** Account statuses the server reports; anything else is a malformed identity. */
	public enum AccountStatus
	{
		ACTIVE, PENDING, DISABLED, DEACTIVATED;

		static AccountStatus of(String wire)
		{
			switch (wire)
			{
				case "active":
					return ACTIVE;
				case "pending":
					return PENDING;
				case "disabled":
					return DISABLED;
				case "deactivated":
					return DEACTIVATED;
				default:
					return null;
			}
		}
	}

	static final long MAX_BODY_CHARS = 16 * 1024;
	private static final int MAX_USER_ID_CHARS = 128;
	private static final int MAX_DISPLAY_NAME_CHARS = 64;

	private final String userId;
	private final String displayName;
	private final AccountStatus status;
	private final String deviceId;

	PluginIdentity(String userId, String displayName, AccountStatus status, String deviceId)
	{
		this.userId = userId;
		this.displayName = displayName;
		this.status = status;
		this.deviceId = deviceId;
	}

	/**
	 * The identity in a {@code /api/me} body, or null unless {@code user_id},
	 * Account {@code status}, a canonical-UUID {@code device_id} and
	 * {@code auth_kind:"plugin"} are all present and well formed. A missing or
	 * odd display name is tolerated and shown as blank.
	 */
	static PluginIdentity parse(String body)
	{
		if (body == null || body.length() > MAX_BODY_CHARS)
		{
			return null;
		}
		try
		{
			JsonObject root = new JsonParser().parse(body).getAsJsonObject();
			JsonElement userElement = root.get("user");
			if (!"plugin".equals(string(root, "auth_kind")) || userElement == null || !userElement.isJsonObject())
			{
				return null;
			}
			JsonObject user = userElement.getAsJsonObject();
			String userId = string(user, "user_id");
			String status = string(user, "status");
			String deviceId = string(root, "device_id");
			if (userId == null || userId.isEmpty() || userId.length() > MAX_USER_ID_CHARS
				|| !userId.equals(userId.trim()) || userId.chars().anyMatch(Character::isISOControl)
				|| status == null || AccountStatus.of(status) == null || !canonicalUuid(deviceId))
			{
				return null;
			}
			return new PluginIdentity(userId, cleanDisplayName(string(user, "display_name")),
				AccountStatus.of(status), deviceId);
		}
		catch (RuntimeException e)
		{
			return null;
		}
	}

	private static String cleanDisplayName(String raw)
	{
		if (raw == null)
		{
			return "";
		}
		String clean = raw.replaceAll("\\p{Cntrl}", " ").trim();
		return clean.length() > MAX_DISPLAY_NAME_CHARS ? clean.substring(0, MAX_DISPLAY_NAME_CHARS) : clean;
	}

	static boolean canonicalUuid(String raw)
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

	public String userId()
	{
		return userId;
	}

	/** The Account's display name, plain text (not HTML-escaped), possibly blank. */
	public String displayName()
	{
		return displayName;
	}

	public AccountStatus status()
	{
		return status;
	}

	/** The Linked device ID, a canonical UUID. Not a secret. */
	public String deviceId()
	{
		return deviceId;
	}

	@Override
	public String toString()
	{
		return "PluginIdentity{userId=" + userId + ", status=" + status + ", deviceId=" + deviceId + "}";
	}
}
