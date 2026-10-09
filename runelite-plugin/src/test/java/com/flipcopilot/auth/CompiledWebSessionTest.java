package com.flipcopilot.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assume.assumeTrue;

import com.flipcopilot.auth.SessionView.Outcome;
import com.flipcopilot.auth.SessionView.Phase;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.attribute.PosixFilePermissions;
import java.security.SecureRandom;
import java.security.cert.X509Certificate;
import java.time.Duration;
import java.util.Base64;
import java.util.concurrent.TimeUnit;
import javax.net.ssl.SSLContext;
import javax.net.ssl.TrustManager;
import javax.net.ssl.X509TrustManager;
import okhttp3.OkHttpClient;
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

	@Test
	public void persistentSessionSurvivesRestartLostResponseAndLogout() throws Exception
	{
		assumeTrue("run by the compiled-server e2e test", System.getenv("FLIP_COMPILED_SESSION_DIR") != null);
		exchange = Paths.get(System.getenv("FLIP_COMPILED_SESSION_DIR"));
		origin = required("FLIP_COMPILED_SESSION_ORIGIN");
		http = loopbackClient();
		hintFile = exchange.resolve("runelite.properties");
		ServerOrigin target = ServerOrigin.parse(origin);
		Path privateDir = exchange.resolve("runelite.connections");
		SavedConnections connections = new SavedConnections(new ConnectionStore(privateDir), new OkHttpTokenRefresh(http),
			new SecureRandom());
		assertEquals(SavedConnections.Result.DONE,
			connections.save(target, null, required("FLIP_COMPILED_SESSION_DEVICE"),
				required("FLIP_COMPILED_SESSION_REFRESH"), () -> true).result);
		SavedConnection initial = read(privateDir, target);
		assertNotNull(initial);
		assertNull(initial.pendingRequestId());
		if (PrivateStorage.isPosix(privateDir))
		{
			assertEquals("rwx------", PosixFilePermissions.toString(Files.getPosixFilePermissions(privateDir)));
			assertEquals("rw-------", PosixFilePermissions.toString(Files.getPosixFilePermissions(
				privateDir.resolve(ConnectionStore.key(target) + ".json"))));
		}
		signal("saved", "");
		await("restarted");

		// The original access expired at one hour. A new Plugin process must
		// resume through its saved refresh credential and the real token grant.
		try (SessionHarness first = new SessionHarness(hintFile, origin, http))
		{
			first.clock.now = TimeUnit.HOURS.toMillis(1);
			first.start();
			assertEquals(required("FLIP_COMPILED_SESSION_DEVICE"), first.until(Phase.CONNECTED).deviceId());
			assertEquals(Duration.ofSeconds(3540), first.scheduler.delays.get(first.scheduler.delays.size() - 1));
			assertNotEquals(initial.refreshToken(), first.saved(origin).refreshToken());
			personalTraffic(first);
			first.session.shutdown();
			first.settle();
		}

		// Model a response lost after the server committed: the Plugin has
		// durably recorded the pending ID, while the Go side sends that exact
		// operation and discards the server's answer before the next restart.
		String requestId = randomSecret();
		SavedConnection pending = new ConnectionStore(privateDir).locked(target, Duration.ofSeconds(5), file -> {
			SavedConnection saved = file.read();
			file.write(saved.pending(requestId));
			return saved;
		});
		signal("pending", pending.refreshToken() + "\n" + requestId + "\n");
		String committedSuccessor = await("committed").trim();

		http = loopbackClient();
		try (SessionHarness recovered = new SessionHarness(hintFile, origin, http))
		{
			recovered.clock.now = TimeUnit.HOURS.toMillis(2);
			recovered.start();
			assertEquals(Phase.CONNECTED, recovered.until(Phase.CONNECTED).phase());
			assertNotEquals("expired recovered access requires a second rotation",
				committedSuccessor, recovered.saved(origin).refreshToken());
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

		// A later approval can make personal traffic work again; the logout
		// tombstone cannot silently resurrect the old connection.
		String[] replacement = await("reconnected").trim().split("\\n");
		assertEquals(2, replacement.length);
		SavedConnections fresh = new SavedConnections(new ConnectionStore(privateDir), new OkHttpTokenRefresh(http),
			new SecureRandom());
		assertEquals(SavedConnections.Result.DONE,
			fresh.save(target, fresh.revision(target), replacement[0], replacement[1], () -> true).result);
		http = loopbackClient();
		try (SessionHarness next = new SessionHarness(hintFile, origin, http))
		{
			next.clock.now = TimeUnit.HOURS.toMillis(2);
			next.start();
			assertEquals(Phase.CONNECTED, next.until(Phase.CONNECTED).phase());
			personalTraffic(next);
		}
		signal("done", "");
	}

	private void personalTraffic(SessionHarness h) throws Exception
	{
		SessionAuthorization authorization = h.session.authorization();
		assertNotNull(authorization);
		Request request = new Request.Builder().url(origin + "/api/flips").get().build();
		try (Response response = http.newCall(authorization.sign(request)).execute())
		{
			assertEquals("personal GET /api/flips", 200, response.code());
			assertFalse(response.body().string().isEmpty());
		}
	}

	private SavedConnection read(Path dir, ServerOrigin target) throws Exception
	{
		return new ConnectionStore(dir).locked(target, Duration.ofSeconds(5), ConnectionStore.Locked::read);
	}

	private void signal(String name, String body) throws Exception
	{
		Files.writeString(exchange.resolve(name), body, StandardCharsets.UTF_8);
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

	private static String randomSecret()
	{
		byte[] bytes = new byte[32];
		new SecureRandom().nextBytes(bytes);
		return Base64.getUrlEncoder().withoutPadding().encodeToString(bytes);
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
