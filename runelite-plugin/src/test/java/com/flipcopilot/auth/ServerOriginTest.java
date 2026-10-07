package com.flipcopilot.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import okhttp3.HttpUrl;
import org.junit.Test;

/** The server-origin setting: what it accepts, what it refuses, and which spellings are one origin. */
public class ServerOriginTest
{
	@Test
	public void acceptsHttpsAndExplicitHttpNumericLoopback()
	{
		assertEquals("https://flip.example", ServerOrigin.parse("https://flip.example").toString());
		assertEquals("https://flip.example:8443", ServerOrigin.parse("https://flip.example:8443").toString());
		assertEquals("http://127.0.0.1:8000", ServerOrigin.parse("http://127.0.0.1:8000").toString());
		assertEquals("http://[::1]:8000", ServerOrigin.parse("http://[::1]:8000").toString());
		assertEquals("https://127.0.0.1", ServerOrigin.parse("https://127.0.0.1").toString());
	}

	@Test
	public void refusesEverythingElse()
	{
		for (String bad : new String[] {null, "", "  ", "flip.example", "127.0.0.1:8000", "//flip.example",
			"http://flip.example", "http://localhost:8000", "http://0.0.0.0:8000", "http://127.0.0.2:8000",
			"http://192.168.1.10", "ftp://flip.example", "ws://127.0.0.1:8000", "file:///etc/passwd",
			"javascript:alert(1)", "https://user@flip.example", "https://user:pw@flip.example",
			"https://:pw@flip.example", "https://flip.example/?", "https://flip.example?q=1",
			"https://flip.example/#", "https://flip.example#frag", "https://flip.example/prefix",
			"https://flip.example//", "https://flip.example/./", "https://flip.example/%2F",
			"https://flip.example\\prefix", "https://flip.example.",
			"https://flip example", "https://"})
		{
			try
			{
				ServerOrigin.parse(bad);
				fail("accepted " + bad);
			}
			catch (IllegalArgumentException expected)
			{
				assertFalse("the refusal is concise", expected.getMessage().contains("\n"));
			}
		}
	}

	@Test
	public void equivalentSpellingsAreOneOrigin()
	{
		ServerOrigin canonical = ServerOrigin.parse("https://flip.example");
		for (String same : new String[] {"https://flip.example/", "HTTPS://FLIP.EXAMPLE", "https://Flip.Example:443",
			"https://flip.example:443/", "  https://flip.example  "})
		{
			ServerOrigin parsed = ServerOrigin.parse(same);
			assertEquals(same, canonical, parsed);
			assertEquals(same, canonical.hashCode(), parsed.hashCode());
			assertEquals(same, canonical.toString(), parsed.toString());
		}

		assertEquals(ServerOrigin.parse("http://127.0.0.1"), ServerOrigin.parse("http://127.0.0.1:80/"));
		assertEquals(ServerOrigin.parse("http://[::1]:8000"), ServerOrigin.parse("http://[0:0:0:0:0:0:0:1]:8000"));
	}

	@Test
	public void schemeHostAndEffectivePortEachSelectADistinctOrigin()
	{
		ServerOrigin base = ServerOrigin.parse("https://flip.example");
		assertNotEquals(base, ServerOrigin.parse("https://flip.example:8443"));
		assertNotEquals(base, ServerOrigin.parse("https://other.example"));
		assertNotEquals(ServerOrigin.parse("http://127.0.0.1:8000"), ServerOrigin.parse("https://127.0.0.1:8000"));
		assertNotEquals(ServerOrigin.parse("http://127.0.0.1:8000"), ServerOrigin.parse("http://127.0.0.1:8001"));
		assertNotEquals(ServerOrigin.parse("http://127.0.0.1:8000"), ServerOrigin.parse("http://[::1]:8000"));
	}

	@Test
	public void anEmptySettingIsLocalMode()
	{
		assertTrue(ServerOrigin.isLocalMode(null));
		assertTrue(ServerOrigin.isLocalMode(""));
		assertTrue(ServerOrigin.isLocalMode("   "));
		assertFalse(ServerOrigin.isLocalMode("https://flip.example"));
		assertFalse(ServerOrigin.isLocalMode("not a url"));
	}

	@Test
	public void sameOriginComparesSchemeHostAndEffectivePortOnly()
	{
		ServerOrigin origin = ServerOrigin.parse("https://flip.example");
		assertTrue(origin.sameOrigin(HttpUrl.parse("https://flip.example/api/me")));
		assertTrue(origin.sameOrigin(HttpUrl.parse("https://FLIP.example:443/api/quote/1?horizon=30")));
		assertFalse(origin.sameOrigin(HttpUrl.parse("http://flip.example/api/me")));
		assertFalse(origin.sameOrigin(HttpUrl.parse("https://flip.example:8443/api/me")));
		assertFalse(origin.sameOrigin(HttpUrl.parse("https://evil.example/api/me")));
		assertFalse(origin.sameOrigin(HttpUrl.parse("https://flip.example.evil.example/api/me")));
		assertFalse(origin.sameOrigin(null));
	}

	@Test
	public void theUrlIsTheBareOriginForBuildingRequests()
	{
		assertEquals("https://flip.example/", ServerOrigin.parse("https://flip.example:443").url().toString());
		assertEquals("https://flip.example/api/me",
			ServerOrigin.parse("https://flip.example").url().newBuilder().encodedPath("/api/me").build().toString());
	}
}
