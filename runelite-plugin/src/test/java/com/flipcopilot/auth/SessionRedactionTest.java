package com.flipcopilot.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import ch.qos.logback.classic.Level;
import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.read.ListAppender;
import com.flipcopilot.auth.SessionView.Phase;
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
 * any value's {@code toString}; the only thing persisted is the verified
 * Linked device ID.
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
		java.util.Properties config = h.storage.load();
		assertEquals("only the Linked device ID is kept", 1, config.size());
		assertTrue(config.containsValue(SessionHarness.DEVICE_A));
	}

	private static void assertClean(String where, String text, List<String> secrets)
	{
		for (String secret : secrets)
		{
			assertFalse(where + " leaked a " + secret.length() + "-char secret", text.contains(secret));
		}
	}
}
