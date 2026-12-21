package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;

import org.junit.Test;

/** What counts as a usable {@code /api/me} identity, against the server's real {@code meResponse} shape. */
public class PluginIdentityTest
{
	static final String DEVICE = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";

	static String me(String userFields, String authKind, String deviceId)
	{
		return "{\"user\":{" + userFields + "},\"auth_kind\":" + authKind + ",\"device_id\":" + deviceId + "}";
	}

	static String user(String userId, String status)
	{
		return "\"user_id\":" + userId + ",\"email\":\"op@example.com\",\"display_name\":\"Op\","
			+ "\"email_verified\":true,\"status\":" + status + ",\"role\":\"user\"";
	}

	@Test
	public void readsThePluginIdentity()
	{
		PluginIdentity identity = PluginIdentity.parse(me(user("\"u-1\"", "\"active\""), "\"plugin\"", "\"" + DEVICE + "\""));
		assertNotNull(identity);
		assertEquals("u-1", identity.userId());
		assertEquals("Op", identity.displayName());
		assertEquals(PluginIdentity.AccountStatus.ACTIVE, identity.status());
		assertEquals(DEVICE, identity.deviceId());
	}

	@Test
	public void readsEveryAccountStatus()
	{
		for (PluginIdentity.AccountStatus status : PluginIdentity.AccountStatus.values())
		{
			String wire = "\"" + status.name().toLowerCase() + "\"";
			assertEquals(status, PluginIdentity.parse(me(user("\"u-1\"", wire), "\"plugin\"", "\"" + DEVICE + "\"")).status());
		}
	}

	@Test
	public void rejectsMalformedIncompleteAndNonPluginIdentity()
	{
		String good = "\"" + DEVICE + "\"";
		for (String body : new String[] {
			null, "", "not json", "[]", "null", "{}",
			me(user("\"u-1\"", "\"active\""), "\"browser\"", good),
			me(user("\"u-1\"", "\"active\""), "null", good),
			me(user("\"u-1\"", "\"active\""), "\"PLUGIN\"", good),
			"{\"user\":{" + user("\"u-1\"", "\"active\"") + "},\"device_id\":" + good + "}",
			me(user("\"u-1\"", "\"active\""), "\"plugin\"", "null"),
			"{\"user\":{" + user("\"u-1\"", "\"active\"") + "},\"auth_kind\":\"plugin\"}",
			me(user("\"u-1\"", "\"active\""), "\"plugin\"", "\"not-a-uuid\""),
			me(user("\"u-1\"", "\"active\""), "\"plugin\"", "\"" + DEVICE.toUpperCase() + "\""),
			me(user("\"u-1\"", "\"active\""), "\"plugin\"", "42"),
			me(user("\"\"", "\"active\""), "\"plugin\"", good),
			me(user("\" u-1\"", "\"active\""), "\"plugin\"", good),
			me(user("null", "\"active\""), "\"plugin\"", good),
			me(user("7", "\"active\""), "\"plugin\"", good),
			me(user("\"u-1\"", "\"suspended\""), "\"plugin\"", good),
			me(user("\"u-1\"", "null"), "\"plugin\"", good),
			me("\"display_name\":\"Op\",\"status\":\"active\"", "\"plugin\"", good),
			me("\"user_id\":\"u-1\",\"display_name\":\"Op\"", "\"plugin\"", good),
			"{\"user\":\"u-1\",\"auth_kind\":\"plugin\",\"device_id\":" + good + "}",
			"{\"user\":{" + user("\"u-1\"", "\"active\"") + "},\"auth_kind\":\"plugin\",\"device_id\":" + good + "} trailing",
		})
		{
			assertNull(String.valueOf(body), PluginIdentity.parse(body));
		}
	}

	@Test
	public void aDisplayNameIsPlainBoundedTextAndMayBeMissing()
	{
		String noName = me("\"user_id\":\"u-1\",\"status\":\"active\"", "\"plugin\"", "\"" + DEVICE + "\"");
		assertEquals("", PluginIdentity.parse(noName).displayName());
		String odd = me("\"user_id\":\"u-1\",\"status\":\"active\",\"display_name\":\"a\\u0000b" + "x".repeat(100) + "\"",
			"\"plugin\"", "\"" + DEVICE + "\"");
		String name = PluginIdentity.parse(odd).displayName();
		assertEquals(64, name.length());
		assertEquals("a b", name.substring(0, 3));
	}

	@Test
	public void refusesAnOversizedBody()
	{
		String padded = me(user("\"u-1\"", "\"active\"") + ",\"pad\":\"" + "x".repeat(20_000) + "\"", "\"plugin\"",
			"\"" + DEVICE + "\"");
		assertNull(PluginIdentity.parse(padded));
	}
}
