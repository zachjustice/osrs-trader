package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import ch.qos.logback.classic.Level;
import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.read.ListAppender;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import java.io.ByteArrayOutputStream;
import java.io.PrintStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import java.util.stream.Collectors;
import java.util.stream.Stream;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.slf4j.LoggerFactory;

/**
 * The bearer credential and the authorization code never reach a log line,
 * standard output, RuneLite configuration, any file, a Sidebar snapshot, or
 * any value's {@code toString}; the only thing in configuration is the
 * verified Linked device ID. The refresh credential and refresh request ID
 * reach only the private saved-connection file and the token request.
 */
public class SessionRedactionTest
{
	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private final ListAppender<ILoggingEvent> logs = new ListAppender<>();
	private final ByteArrayOutputStream out = new ByteArrayOutputStream();
	private Logger root;
	private Level previous;
	private PrintStream originalOut;
	private PrintStream originalErr;
	private SessionHarness h;

	@Before
	public void captureEverything() throws Exception
	{
		root = (Logger) LoggerFactory.getLogger(Logger.ROOT_LOGGER_NAME);
		previous = root.getLevel();
		root.setLevel(Level.ALL);
		logs.start();
		root.addAppender(logs);
		originalOut = System.out;
		originalErr = System.err;
		System.setOut(new PrintStream(out, true));
		System.setErr(new PrintStream(out, true));
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
	}

	@After
	public void release()
	{
		h.close();
		System.setOut(originalOut);
		System.setErr(originalErr);
		root.detachAppender(logs);
		root.setLevel(previous);
	}

	@Test
	public void theCredentialAppearsNowhereButTheAuthorizationHeader() throws Exception
	{
		h.start();
		h.connect();
		h.approve("the-code-value");
		h.until(Phase.CONNECTED);
		SessionAuthorization auth = h.session.authorization();
		String bearer = "bearer-1";
		assertEquals("Bearer " + bearer, h.server.requests(OkHttpIdentityCheck.ME_PATH).get(0).authorization);
		h.session.reportUnauthorized(auth);
		h.settle();

		List<String> secrets = List.of(bearer, "the-code-value");
		for (ILoggingEvent event : logs.list)
		{
			assertClean("log", event.getFormattedMessage() + " " + event.getThrowableProxy(), secrets);
		}
		assertFalse("the flow logged something to scan", logs.list.isEmpty());
		assertClean("stdout/stderr", out.toString(StandardCharsets.UTF_8), secrets);
		for (SessionView view : h.views)
		{
			assertClean("view", view.toString(), secrets);
		}
		assertClean("session", h.session.toString(), secrets);
		assertClean("authorization", auth.toString(), secrets);
		assertClean("credential", auth.credential().toString(), secrets);
		assertClean("identity", auth.identity().toString(), secrets);

		try (Stream<Path> files = Files.walk(temp.getRoot().toPath()))
		{
			for (Path file : files.filter(Files::isRegularFile).collect(Collectors.toList()))
			{
				assertClean(file.getFileName().toString(), new String(Files.readAllBytes(file), StandardCharsets.UTF_8),
					secrets);
			}
		}
		java.util.Properties config = h.hintStorage.load();
		assertEquals("only the Linked device ID is kept", 1, config.size());
		assertTrue(config.containsValue(SessionHarness.DEVICE_A));
	}

	@Test
	public void refreshSecretsReachOnlyTheSavedFileAndTheTokenForm() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		h.session.shutdown();
		h.settle();
		h.start();
		h.until(Phase.CONNECTED);

		java.util.List<String> secrets = new java.util.ArrayList<>(h.server.consumedRefresh.keySet());
		for (SessionHarness.Seen sent : h.server.requests(OkHttpTokenExchange.TOKEN_PATH))
		{
			if (sent.form.containsKey("refresh_request_id"))
			{
				secrets.add(sent.form.get("refresh_request_id"));
			}
		}
		String live = h.server.liveRefresh.values().iterator().next();
		assertEquals("one consumed credential and one request ID to look for", 2, secrets.size());
		List<String> everything = new java.util.ArrayList<>(secrets);
		everything.add(live);

		for (ILoggingEvent event : logs.list)
		{
			assertClean("log", event.getFormattedMessage() + " " + event.getThrowableProxy(), everything);
		}
		assertClean("stdout/stderr", out.toString(StandardCharsets.UTF_8), everything);
		for (SessionView view : h.views)
		{
			assertClean("view", view.toString(), everything);
		}
		assertClean("session", h.session.toString(), everything);
		assertClean("authorization", h.session.authorization().toString(), everything);
		assertClean("configuration", h.hintStorage.contents(), everything);

		Path saved = h.connectionsDir.resolve(ConnectionStore.key(ServerOrigin.parse(h.origin())) + ".json");
		try (Stream<Path> files = Files.walk(temp.getRoot().toPath()))
		{
			for (Path file : files.filter(Files::isRegularFile).collect(Collectors.toList()))
			{
				String text = new String(Files.readAllBytes(file), StandardCharsets.UTF_8);
				assertClean(file.getFileName().toString(), text, secrets);
				if (!file.equals(saved))
				{
					assertClean(file.getFileName().toString(), text, List.of(live));
				}
			}
		}
		assertTrue("the saved file holds the live credential", new String(Files.readAllBytes(saved),
			StandardCharsets.UTF_8).contains(live));
	}

	@Test
	public void logoutKeepsNoCredentialAndLogsNone() throws Exception
	{
		h.start();
		h.connectAndApprove(Phase.CONNECTED);
		String credential = h.saved(h.origin()).refreshToken();
		h.server.respond(OkHttpTokenRevocation.REVOKE_PATH, request -> SessionHarness.Reply.dropped());
		h.session.logout();
		h.until(v -> v.outcome() == SessionView.Outcome.LOGOUT_UNCONFIRMED);

		assertEquals("the credential went only to the revocation form", credential,
			h.server.requests(OkHttpTokenRevocation.REVOKE_PATH).get(0).form.get("token"));
		List<String> secrets = List.of(credential, "bearer-1");
		for (ILoggingEvent event : logs.list)
		{
			assertClean("log", event.getFormattedMessage() + " " + event.getThrowableProxy(), secrets);
		}
		assertClean("stdout/stderr", out.toString(StandardCharsets.UTF_8), secrets);
		for (SessionView view : h.views)
		{
			assertClean("view", view.toString(), secrets);
		}
		try (Stream<Path> files = Files.walk(temp.getRoot().toPath()))
		{
			for (Path file : files.filter(Files::isRegularFile).collect(Collectors.toList()))
			{
				// Nothing kept on disk could reconnect or retry the revocation later.
				assertClean(file.getFileName().toString(), new String(Files.readAllBytes(file), StandardCharsets.UTF_8),
					secrets);
			}
		}
	}

	private static void assertClean(String where, String text, List<String> secrets)
	{
		for (String secret : secrets)
		{
			assertFalse(where + " leaked a " + secret.length() + "-char secret", text.contains(secret));
		}
	}
}
