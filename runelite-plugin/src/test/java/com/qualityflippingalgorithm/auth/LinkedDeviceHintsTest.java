package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import java.util.HashMap;
import java.util.Map;
import org.junit.Test;

public class LinkedDeviceHintsTest
{
	private static final String DEVICE = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";
	private static final String ORIGIN = "https://flip.example/";

	private final Map<String, String> stored = new HashMap<>();
	private final LinkedDeviceHints hints = new LinkedDeviceHints(new LinkedDeviceHints.Storage()
	{
		@Override
		public String get(String key)
		{
			return stored.get(key);
		}

		@Override
		public void set(String key, String value)
		{
			stored.put(key, value);
		}

		@Override
		public void unset(String key)
		{
			stored.remove(key);
		}
	});

	@Test
	public void aNewInstallationHasNoHint()
	{
		assertNull(hints.hint(ORIGIN));
	}

	@Test
	public void rememberedDeviceComesBackForThatOriginOnly()
	{
		hints.remember(ORIGIN, DEVICE);
		assertEquals(DEVICE, hints.hint(ORIGIN));
		assertNull(hints.hint("https://other.example/"));
	}

	@Test
	public void forgetRemovesTheHint()
	{
		hints.remember(ORIGIN, DEVICE);
		hints.forget(ORIGIN);
		assertNull(hints.hint(ORIGIN));
	}

	@Test
	public void storesTheDeviceIdAndNothingElse()
	{
		hints.remember(ORIGIN, DEVICE);
		assertEquals(1, stored.size());
		String key = stored.keySet().iterator().next();
		assertTrue(key.matches("linkedDeviceId\\.[0-9a-f]{16}"));
		assertEquals(DEVICE, stored.get(key));
	}

	@Test
	public void refusesAnythingButACanonicalUuid()
	{
		for (String bad : new String[] {null, "", "device-1", DEVICE.toUpperCase(), DEVICE + " ", "1-1-1-1-1"})
		{
			try
			{
				hints.remember(ORIGIN, bad);
				fail("accepted " + bad);
			}
			catch (IllegalArgumentException expected)
			{
				// refused
			}
		}
		assertTrue(stored.isEmpty());
	}

	@Test
	public void ignoresACorruptStoredValue()
	{
		hints.remember(ORIGIN, DEVICE);
		stored.replaceAll((k, v) -> "not-a-uuid");
		assertNull(hints.hint(ORIGIN));
		assertFalse(stored.isEmpty());
	}
}
