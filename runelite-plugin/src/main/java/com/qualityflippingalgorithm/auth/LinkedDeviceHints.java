package com.qualityflippingalgorithm.auth;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.UUID;
import net.runelite.client.config.ConfigManager;

/**
 * The only thing this Plugin keeps between runs about its authorization: the
 * non-secret Linked device ID, per server origin, offered on the next Connect
 * as an untrusted hint. It grants nothing; the server decides, and a refused
 * hint is never adopted. Nothing here ever stores a credential.
 *
 * The attempt state machine only reads this store. It is written solely by the
 * caller that has verified the Account and device with the server.
 */
public final class LinkedDeviceHints
{
	/** Where the hints live: RuneLite configuration in the Plugin, a map in tests. */
	public interface Storage
	{
		String get(String key);

		void set(String key, String value);

		void unset(String key);
	}

	private final Storage storage;

	public LinkedDeviceHints(Storage storage)
	{
		this.storage = storage;
	}

	public static Storage configStorage(ConfigManager configManager, String group)
	{
		return new Storage()
		{
			@Override
			public String get(String key)
			{
				return configManager.getConfiguration(group, key);
			}

			@Override
			public void set(String key, String value)
			{
				configManager.setConfiguration(group, key, value);
			}

			@Override
			public void unset(String key)
			{
				configManager.unsetConfiguration(group, key);
			}
		};
	}

	/** The remembered device ID for {@code origin}, or null when none (or unreadable). */
	public String hint(String origin)
	{
		String stored = storage.get(key(origin));
		return stored == null ? null : canonicalUuid(stored);
	}

	/** Remembers a server-verified device ID. Anything but a canonical UUID is refused. */
	public void remember(String origin, String deviceId)
	{
		String canonical = canonicalUuid(deviceId);
		if (canonical == null)
		{
			throw new IllegalArgumentException("linked device id is not a canonical UUID");
		}
		storage.set(key(origin), canonical);
	}

	public void forget(String origin)
	{
		storage.unset(key(origin));
	}

	private static String canonicalUuid(String raw)
	{
		try
		{
			UUID parsed = UUID.fromString(raw);
			return parsed.toString().equals(raw) ? raw : null;
		}
		catch (IllegalArgumentException | NullPointerException e)
		{
			return null;
		}
	}

	/** A config-safe key per origin; the origin itself may hold characters keys do not. */
	private static String key(String origin)
	{
		try
		{
			byte[] digest = MessageDigest.getInstance("SHA-256").digest(origin.getBytes(StandardCharsets.UTF_8));
			StringBuilder hex = new StringBuilder("linkedDeviceId.");
			for (int i = 0; i < 8; i++)
			{
				hex.append(String.format("%02x", digest[i]));
			}
			return hex.toString();
		}
		catch (NoSuchAlgorithmException e)
		{
			throw new IllegalStateException(e);
		}
	}
}
