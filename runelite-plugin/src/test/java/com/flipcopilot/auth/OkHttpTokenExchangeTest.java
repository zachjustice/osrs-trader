package com.flipcopilot.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import okhttp3.Cookie;
import okhttp3.CookieJar;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

/** The code exchange against a scripted loopback HTTP server, with real form encoding and OkHttp callbacks. */
public class OkHttpTokenExchangeTest
{
	private static final class Seen
	{
		String method;
		String path;
		String query;
		String body;
		Map<String, List<String>> headers;
	}

	private HttpServer server;
	private HttpUrl origin;
	private OkHttpClient client;
	private final List<Seen> seen = new CopyOnWriteArrayList<>();
	private volatile int status = 200;
	private volatile String reply = "{\"access_token\":\"bearer-secret\",\"token_type\":\"Bearer\",\"expires_in\":43200,"
		+ "\"scope\":\"recommendations:read trades:read\"}";
	private volatile String location;

	@Before
	public void setUp() throws IOException
	{
		server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
		server.createContext("/", exchange -> {
			Seen request = new Seen();
			request.method = exchange.getRequestMethod();
			request.path = exchange.getRequestURI().getRawPath();
			request.query = exchange.getRequestURI().getRawQuery();
			request.body = new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
			request.headers = new TreeMap<>(String.CASE_INSENSITIVE_ORDER);
			request.headers.putAll(exchange.getRequestHeaders());
			seen.add(request);
			byte[] body = reply.getBytes(StandardCharsets.UTF_8);
			exchange.getResponseHeaders().set("Content-Type", "application/json");
			if (location != null)
			{
				exchange.getResponseHeaders().set("Location", location);
			}
			exchange.sendResponseHeaders(status, body.length);
			exchange.getResponseBody().write(body);
			exchange.close();
		});
		server.start();
		origin = HttpUrl.parse("http://127.0.0.1:" + server.getAddress().getPort() + "/");
		// A client that would send a stored cookie if the exchange let it.
		client = new OkHttpClient.Builder().cookieJar(new CookieJar()
		{
			@Override
			public void saveFromResponse(HttpUrl url, List<Cookie> cookies)
			{
			}

			@Override
			public List<Cookie> loadForRequest(HttpUrl url)
			{
				return Collections.singletonList(new Cookie.Builder().name("session").value("browser-cookie")
					.domain(url.host()).build());
			}
		}).build();
	}

	@After
	public void tearDown()
	{
		server.stop(0);
		client.dispatcher().executorService().shutdownNow();
		client.connectionPool().evictAll();
	}

	private static final class Outcome implements TokenExchanger.Result
	{
		final CountDownLatch done = new CountDownLatch(1);
		final AtomicReference<AccessToken> token = new AtomicReference<>();
		final AtomicReference<String> failure = new AtomicReference<>();

		@Override
		public void onToken(AccessToken accessToken)
		{
			token.set(accessToken);
			done.countDown();
		}

		@Override
		public void onFailure(String reason)
		{
			failure.set(reason);
			done.countDown();
		}

		Outcome await() throws InterruptedException
		{
			assertTrue("no outcome", done.await(20, TimeUnit.SECONDS));
			return this;
		}
	}

	private Outcome exchange() throws InterruptedException
	{
		Outcome outcome = new Outcome();
		new OkHttpTokenExchange(client).exchange(origin,
			new TokenExchanger.Grant("the-code", "http://127.0.0.1:41234/callback", "the-verifier-value"), outcome);
		return outcome.await();
	}

	@Test
	public void postsExactlyTheFiveGrantFieldsAsAForm() throws Exception
	{
		exchange();

		assertEquals(1, seen.size());
		Seen request = seen.get(0);
		assertEquals("POST", request.method);
		assertEquals("/api/auth/token", request.path);
		assertNull(request.query);
		assertTrue(request.headers.get("Content-Type").get(0).startsWith("application/x-www-form-urlencoded"));
		assertEquals("grant_type=authorization_code&client_id=flip-runelite-persistent&code=the-code"
			+ "&redirect_uri=http%3A%2F%2F127.0.0.1%3A41234%2Fcallback&code_verifier=the-verifier-value", request.body);
	}

	@Test
	public void sendsNoCookieAuthorizationOrAccountIdentity() throws Exception
	{
		exchange();

		Map<String, List<String>> headers = seen.get(0).headers;
		assertNull(headers.get("Cookie"));
		assertNull(headers.get("Authorization"));
		for (String forbidden : new String[] {"client_secret", "device_id", "requested_device_id", "user_id",
			"owner_id", "account_id", "scope"})
		{
			assertTrue(forbidden, !seen.get(0).body.contains(forbidden));
		}
	}

	@Test
	public void returnsTheTokenOnlyInMemory() throws Exception
	{
		Outcome outcome = exchange();

		AccessToken token = outcome.token.get();
		assertNotNull(token);
		assertEquals("bearer-secret", token.value());
		assertEquals(43200, token.expiresInSeconds());
		assertEquals("recommendations:read trades:read", token.scope());
		assertTrue(!token.toString().contains("bearer-secret"));
	}

	@Test
	public void aRefusedGrantIsAFixedWordNeverServerText() throws Exception
	{
		status = 400;
		reply = "{\"error\":\"invalid_grant\",\"error_description\":\"echo the-code\"}";

		Outcome outcome = exchange();

		assertNull(outcome.token.get());
		assertEquals("rejected", outcome.failure.get());
	}

	@Test
	public void serverErrorsAreDistinctFromRefusals() throws Exception
	{
		status = 503;
		assertEquals("server", exchange().failure.get());
	}

	@Test
	public void doesNotFollowARedirect() throws Exception
	{
		status = 302;
		location = "http://127.0.0.1:1/steal";
		reply = "";

		Outcome outcome = exchange();

		assertEquals("rejected", outcome.failure.get());
		assertEquals(1, seen.size());
	}

	@Test
	public void aMalformedSuccessBodyIsRejected() throws Exception
	{
		for (String body : new String[] {"", "[]", "not json", "{}",
			"{\"access_token\":\"\",\"token_type\":\"Bearer\",\"expires_in\":1,\"scope\":\"s\"}",
			"{\"access_token\":\"t\",\"token_type\":\"MAC\",\"expires_in\":1,\"scope\":\"s\"}",
			"{\"access_token\":\"t\",\"token_type\":\"Bearer\",\"expires_in\":\"1\",\"scope\":\"s\"}",
			"{\"access_token\":\"t\",\"token_type\":\"Bearer\",\"expires_in\":0,\"scope\":\"s\"}",
			"{\"access_token\":\"t\",\"token_type\":\"Bearer\",\"expires_in\":1.5,\"scope\":\"s\"}",
			"{\"access_token\":\"t\",\"token_type\":\"Bearer\",\"expires_in\":1}",
			"{\"access_token\":7,\"token_type\":\"Bearer\",\"expires_in\":1,\"scope\":\"s\"}"})
		{
			reply = body;
			Outcome outcome = exchange();
			assertNull(body, outcome.token.get());
			assertEquals(body, "malformed", outcome.failure.get());
		}
	}

	@Test
	public void aConnectionFailureIsANetworkFailure() throws Exception
	{
		server.stop(0);
		assertEquals("network", exchange().failure.get());
	}

	@Test
	public void cancellingCallsTheExchangeOff() throws Exception
	{
		CountDownLatch arrived = new CountDownLatch(1);
		CountDownLatch release = new CountDownLatch(1);
		server.removeContext("/");
		server.createContext("/", exchange -> {
			arrived.countDown();
			try
			{
				release.await(20, TimeUnit.SECONDS);
			}
			catch (InterruptedException ignored)
			{
				Thread.currentThread().interrupt();
			}
			exchange.close();
		});
		Outcome outcome = new Outcome();
		Scheduler.Cancellable call = new OkHttpTokenExchange(client).exchange(origin,
			new TokenExchanger.Grant("c", "http://127.0.0.1:41234/callback", "v"), outcome);
		assertTrue(arrived.await(20, TimeUnit.SECONDS));

		call.cancel();
		outcome.await();
		release.countDown();

		assertNull(outcome.token.get());
		assertEquals("network", outcome.failure.get());
	}
}
