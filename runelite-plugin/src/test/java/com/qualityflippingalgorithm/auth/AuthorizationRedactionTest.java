package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import ch.qos.logback.classic.Level;
import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.read.ListAppender;
import com.qualityflippingalgorithm.auth.AuthorizationStatus.Phase;
import java.io.ByteArrayOutputStream;
import java.io.PrintStream;
import java.util.ArrayList;
import java.util.List;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.slf4j.LoggerFactory;

/**
 * No secret the flow handles -- state, challenge, code, verifier, bearer --
 * reaches a log line, standard output, a status or any value's toString, and
 * the only thing persisted is the non-secret device hint.
 */
public class AuthorizationRedactionTest
{
	private final AuthorizationHarness h = new AuthorizationHarness();
	private final ListAppender<ILoggingEvent> logs = new ListAppender<>();
	private Logger root;
	private Level previous;
	private PrintStream originalOut;
	private PrintStream originalErr;
	private final ByteArrayOutputStream out = new ByteArrayOutputStream();

	@Before
	public void captureEverything()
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
	}

	@After
	public void release()
	{
		System.setOut(originalOut);
		System.setErr(originalErr);
		root.detachAppender(logs);
		root.setLevel(previous);
	}

	private void assertNoSecret(String where, String text, List<String> secrets)
	{
		for (String secret : secrets)
		{
			assertFalse(where + " leaked " + secret.length() + "-char secret", text.contains(secret));
		}
	}

	private void runFlow(String outcome) throws Exception
	{
		h.hints.remember(AuthorizationHarness.ORIGIN + "/", AuthorizationHarness.DEVICE_ID);
		BrowserAuthorization auth = h.build();
		auth.connect(AuthorizationHarness.ORIGIN);
		String redirect = h.authorizationParams().get("redirect_uri");
		String state = h.authorizationParams().get("state");
		AuthorizationHarness.get(redirect, "/callback?code=wrong-code-value&state=wrong-state-value");
		if (outcome.equals("code"))
		{
			AuthorizationHarness.get(redirect, "/callback?code=the-code-value&state=" + state);
			h.await(Phase.EXCHANGING);
			h.exchanger.succeed(0, "the-bearer-value", 3600);
		}
		else
		{
			AuthorizationHarness.get(redirect, "/callback?error=access_denied&state=" + state);
			h.await(Phase.DENIED);
		}

		List<String> secrets = new ArrayList<>(List.of(state, h.authorizationParams().get("code_challenge"),
			"the-code-value", "the-bearer-value", "wrong-code-value", "wrong-state-value"));
		if (outcome.equals("code"))
		{
			secrets.add(h.exchanger.grants.get(0).verifier);
		}

		for (ILoggingEvent event : logs.list)
		{
			assertNoSecret("log", event.getFormattedMessage() + " " + event.getThrowableProxy(), secrets);
		}
		assertNoSecret("stdout/stderr", out.toString(), secrets);
		for (AuthorizationStatus status : h.statuses)
		{
			assertNoSecret("status", status.toString(), secrets);
		}
		assertNoSecret("storage", h.storage.toString(), secrets);
		assertEquals(1, h.storage.size());
		if (outcome.equals("code"))
		{
			assertNoSecret("token", auth.credential().toString(), secrets);
			assertNoSecret("grant", h.exchanger.grants.get(0).toString(), secrets);
			assertTrue(h.exchanger.grants.get(0).toString().contains("redacted"));
		}
		auth.shutdown();
	}

	@Test
	public void aSuccessfulFlowLeaksNothing() throws Exception
	{
		runFlow("code");
		assertTrue("expected the flow to log something to scan", !logs.list.isEmpty());
	}

	@Test
	public void aDeniedFlowLeaksNothing() throws Exception
	{
		runFlow("denied");
	}
}
