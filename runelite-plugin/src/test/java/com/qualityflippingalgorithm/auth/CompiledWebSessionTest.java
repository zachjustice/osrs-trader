package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assume.assumeTrue;

import com.qualityflippingalgorithm.auth.SessionView.Outcome;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.StandardCopyOption;
import java.nio.file.attribute.PosixFilePermissions;
import java.security.SecureRandom;
import java.security.cert.X509Certificate;
import java.time.Duration;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicReference;
import javax.net.ssl.SSLContext;
import javax.net.ssl.TrustManager;
import javax.net.ssl.X509TrustManager;
import okhttp3.OkHttpClient;
import okhttp3.FormBody;
import okhttp3.Request;
import okhttp3.Response;
import org.junit.Test;

/**
 * Driven by e2e/cli_web_plugin_transport_test.go against a compiled flip web.
 * The Go side owns the server, Browser approval and clock; this side runs the
 * actual Plugin session, OkHttp transport and private saved-connection store.
 */
public class CompiledWebSessionTest
{
	private Path exchange;
	private String origin;
	private OkHttpClient http;
	private Path hintFile;
	private String characterId;

	@Test
	public void persistentSessionSurvivesRestartLostResponseAndLogout() throws Exception
	{
		assumeTrue("run by the compiled-server e2e test", System.getenv("FLIP_COMPILED_SESSION_DIR") != null);
		exchange = Paths.get(System.getenv("FLIP_COMPILED_SESSION_DIR"));
		origin = required("FLIP_COMPILED_SESSION_ORIGIN");
		characterId = required("FLIP_COMPILED_SESSION_CHARACTER_ID");
		http = loopbackClient();
		hintFile = exchange.resolve("runelite.properties");
		ServerOrigin target = ServerOrigin.parse(origin);
		Path privateDir = exchange.resolve("runelite.connections");
		String device;
		try (SessionHarness connected = new SessionHarness(hintFile, origin, http))
		{
			connected.start();
			connected.connect();
			signal("authorize-1", connected.browser.opened.get(0));
			await("approved-1");
			device = connected.until(Phase.CONNECTED).deviceId();
			assertNotNull(device);
			personalTraffic(connected);
		}
		SavedConnection initial = read(privateDir, target);
		assertNotNull(initial);
		assertEquals(device, initial.deviceId());
		assertNull(initial.pendingRequestId());
		if (PrivateStorage.isPosix(privateDir))
		{
			assertEquals("rwx------", PosixFilePermissions.toString(Files.getPosixFilePermissions(privateDir)));
			assertEquals("rw-------", PosixFilePermissions.toString(Files.getPosixFilePermissions(
				privateDir.resolve(ConnectionStore.key(target) + ".json"))));
		}
		signal("saved", "");
		await("restarted-1");

		// The original access expired at one hour. A new Plugin process must
		// resume through its saved refresh credential and the real token grant.
		AtomicBoolean loseNextRefresh = new AtomicBoolean();
		AtomicReference<AccessToken> committed = new AtomicReference<>();
		http = lostRefreshResponseClient(loseNextRefresh, committed);
		String pendingId;
		try (SessionHarness first = new SessionHarness(hintFile, origin, http))
		{
			first.clock.now = TimeUnit.HOURS.toMillis(1);
			first.start();
			assertEquals(device, first.until(Phase.CONNECTED).deviceId());
			assertEquals(Duration.ofSeconds(3540), first.scheduler.delays.get(first.scheduler.delays.size() - 1));
			assertNotEquals(initial.refreshToken(), first.saved(origin).refreshToken());
			personalTraffic(first);

			// The Plugin writes its own pending ID, sends the refresh, and sees a
			// network failure only after the compiled server committed its 200.
			String predecessor = first.saved(origin).refreshToken();
			loseNextRefresh.set(true);
			first.session.reportUnauthorized(first.session.authorization());
			first.until(Phase.UNREACHABLE);
			SavedConnection pending = first.saved(origin);
			pendingId = pending.pendingRequestId();
			assertNotNull(pendingId);
			assertEquals(predecessor, pending.refreshToken());
			assertEquals(2, first.refreshes.get());
			assertFalse(loseNextRefresh.get());
			assertNotNull("server committed the lost response", committed.get());
			assertNotEquals(predecessor, committed.get().refreshToken());
		}
		signal("lost", pendingId);
		await("restarted-2");

		AtomicReference<String> retriedId = new AtomicReference<>();
		http = loopbackClient().newBuilder().addInterceptor(chain -> {
			Request request = chain.request();
			if (OkHttpTokenExchange.TOKEN_PATH.equals(request.url().encodedPath())
				&& request.body() instanceof FormBody)
			{
				FormBody form = (FormBody) request.body();
				for (int i = 0; i < form.size(); i++)
				{
					if ("refresh_request_id".equals(form.name(i)))
					{
						retriedId.compareAndSet(null, form.value(i));
					}
				}
			}
			return chain.proceed(request);
		}).build();
		try (SessionHarness recovered = new SessionHarness(hintFile, origin, http))
		{
			recovered.clock.now = TimeUnit.HOURS.toMillis(2);
			recovered.start();
			assertEquals(device, recovered.until(Phase.CONNECTED).deviceId());
			assertEquals("restart retries the Plugin's durable operation", pendingId, retriedId.get());
			assertNotEquals("expired recovered access requires a second rotation",
				committed.get().refreshToken(), recovered.saved(origin).refreshToken());
			assertNull(recovered.saved(origin).pendingRequestId());
			personalTraffic(recovered);
			String logoutCredential = recovered.saved(origin).refreshToken();
			recovered.session.logout();
			assertEquals(Outcome.LOGGED_OUT, recovered.until(v -> v.outcome() == Outcome.LOGGED_OUT).outcome());
			long revokeDeadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(20);
			while (recovered.revokeEnds.get() == 0 && System.nanoTime() < revokeDeadline)
			{
				recovered.settle();
				Thread.sleep(25);
			}
			assertEquals("remote logout answered", 1, recovered.revokeEnds.get());
			assertEquals(Outcome.LOGGED_OUT, recovered.last().outcome());
			assertNull(recovered.session.authorization());
			assertNull(recovered.saved(origin));
			signal("logged-out", logoutCredential);
			await("revoked");
		}

		// Reconnect through the Plugin's listener, exchange and verified save.
		http = loopbackClient();
		try (SessionHarness next = new SessionHarness(hintFile, origin, http))
		{
			next.clock.now = TimeUnit.HOURS.toMillis(2);
			next.start();
			assertNull(next.saved(origin));
			next.connect();
			signal("authorize-2", next.browser.opened.get(0));
			await("approved-2");
			assertEquals(device, next.until(Phase.CONNECTED).deviceId());
			assertEquals(device, next.saved(origin).deviceId());
			personalTraffic(next);
		}
		signal("done", "");
	}

	private void personalTraffic(SessionHarness h) throws Exception
	{
		SessionAuthorization authorization = h.session.authorization();
		assertNotNull(authorization);
		Request request = new Request.Builder().url(origin + "/api/characters/" + characterId + "/flips").get().build();
		try (Response response = http.newCall(authorization.sign(request)).execute())
		{
			assertEquals("personal GET /api/characters/{character_id}/flips", 200, response.code());
			assertFalse(response.body().string().isEmpty());
		}
	}

	private SavedConnection read(Path dir, ServerOrigin target) throws Exception
	{
		return SessionHarness.store(dir).locked(target, Duration.ofSeconds(5), ConnectionStore.Locked::read);
	}

	/** The driver reads a signal as soon as it exists, so it appears already written. */
	private void signal(String name, String body) throws Exception
	{
		Path staged = exchange.resolve(name + ".tmp");
		Files.writeString(staged, body, StandardCharsets.UTF_8);
		Files.move(staged, exchange.resolve(name), StandardCopyOption.ATOMIC_MOVE);
	}

	private String await(String name) throws Exception
	{
		Path file = exchange.resolve(name);
		long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(45);
		while (!Files.exists(file) && System.nanoTime() < deadline)
		{
			Thread.sleep(25);
		}
		assertTrue("driver did not reach " + name, Files.exists(file));
		return Files.readString(file, StandardCharsets.UTF_8);
	}

	/** Forward exactly one Plugin refresh and throw away its committed 200. */
	private static OkHttpClient lostRefreshResponseClient(AtomicBoolean armed, AtomicReference<AccessToken> committed)
		throws Exception
	{
		return loopbackClient().newBuilder().addInterceptor(chain -> {
			Request request = chain.request();
			if (!OkHttpTokenExchange.TOKEN_PATH.equals(request.url().encodedPath())
				|| !(request.body() instanceof FormBody) || !armed.get())
			{
				return chain.proceed(request);
			}
			FormBody form = (FormBody) request.body();
			boolean refresh = false;
			for (int i = 0; i < form.size(); i++)
			{
				refresh |= "grant_type".equals(form.name(i)) && "refresh_token".equals(form.value(i));
			}
			if (!refresh || !armed.compareAndSet(true, false))
			{
				return chain.proceed(request);
			}
			Response response = chain.proceed(request);
			if (response.code() != 200)
			{
				return response;
			}
			try (Response ignored = response)
			{
				committed.set(OkHttpTokenExchange.parse(response.peekBody(8192).string(), true));
			}
			throw new IOException("compiled server committed refresh; response lost to Plugin");
		}).build();
	}

	private static String required(String key)
	{
		String value = System.getenv(key);
		assertNotNull(key, value);
		return value;
	}

	/** Only this throwaway loopback certificate is untrusted; no production client is changed. */
	private static OkHttpClient loopbackClient() throws Exception
	{
		X509TrustManager trust = new X509TrustManager()
		{
			@Override public void checkClientTrusted(X509Certificate[] chain, String authType) { }
			@Override public void checkServerTrusted(X509Certificate[] chain, String authType) { }
			@Override public X509Certificate[] getAcceptedIssuers() { return new X509Certificate[0]; }
		};
		SSLContext context = SSLContext.getInstance("TLS");
		context.init(null, new TrustManager[] {trust}, new SecureRandom());
		return new OkHttpClient.Builder().sslSocketFactory(context.getSocketFactory(), trust)
			.hostnameVerifier((host, session) -> host.equals("127.0.0.1")).build();
	}
}
