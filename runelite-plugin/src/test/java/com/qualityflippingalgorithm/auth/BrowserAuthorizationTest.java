package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.AuthorizationHarness.DEVICE_ID;
import static com.qualityflippingalgorithm.auth.AuthorizationHarness.ORIGIN;
import static com.qualityflippingalgorithm.auth.AuthorizationHarness.accepting;
import static com.qualityflippingalgorithm.auth.AuthorizationHarness.enc;
import static com.qualityflippingalgorithm.auth.AuthorizationHarness.get;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import com.qualityflippingalgorithm.auth.AuthorizationHarness.ManualExecutor;
import com.qualityflippingalgorithm.auth.AuthorizationStatus.Phase;
import java.io.IOException;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CyclicBarrier;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import org.junit.After;
import org.junit.Test;

/**
 * The Browser authorization attempt against a real loopback listener and
 * scripted everything else: no wall-clock sleeps, no network, and the two-minute
 * deadline fired by hand.
 */
public class BrowserAuthorizationTest
{
	private final AuthorizationHarness h = new AuthorizationHarness();
	private BrowserAuthorization auth;

	@After
	public void tearDown()
	{
		if (auth != null)
		{
			auth.shutdown();
		}
		// Every journey below, including connect, refusal, timeout, cancellation
		// and exchange completion, must emit only payloads that fit their phase.
		assertEquals(List.of(), h.payloadMismatches);
	}

	private BrowserAuthorization connect()
	{
		auth = h.build();
		auth.connect(ORIGIN);
		return auth;
	}

	private String redirectUri()
	{
		return h.authorizationParams().get("redirect_uri");
	}

	private String state()
	{
		return h.authorizationParams().get("state");
	}

	private String callback(String query)
	{
		return "/callback?" + query;
	}

	private int deliverCode(String code) throws IOException
	{
		return get(redirectUri(), callback("code=" + code + "&state=" + enc(state())));
	}

	// --- binding -------------------------------------------------------

	@Test
	public void bindsNumericIPv4LoopbackFirstAndAdvertisesItsExactCallback()
	{
		connect();

		assertEquals(1, h.bound.size());
		assertEquals(InetAddress.getLoopbackAddress().getHostAddress(), "127.0.0.1");
		assertEquals("127.0.0.1", h.bound.get(0).getHostAddress());
		String redirect = redirectUri();
		assertTrue(redirect, redirect.matches("http://127\\.0\\.0\\.1:[1-9][0-9]*/callback"));
		assertTrue(accepting(redirect));
	}

	@Test
	public void neverBindsAWildcardOrAName()
	{
		connect();
		for (InetAddress address : h.bound)
		{
			assertFalse(address.isAnyLocalAddress());
			assertTrue(address.isLoopbackAddress());
		}
	}

	@Test
	public void fallsBackToIPv6WhenIPv4DoesNotBind() throws Exception
	{
		assumeIPv6Loopback();
		CallbackListener.Binder real = h.parts.binder;
		h.parts.binder = address -> {
			if (address.getAddress().length == 4)
			{
				h.bound.add(address);
				throw new IOException("ipv4 denied");
			}
			return real.bind(address);
		};

		connect();

		assertEquals(2, h.bound.size());
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		String redirect = redirectUri();
		assertTrue(redirect, redirect.matches("http://\\[::1\\]:[1-9][0-9]*/callback"));
		assertEquals(200, deliverCode("abc"));
		h.await(Phase.EXCHANGING);
		assertEquals(1, h.exchanger.grants.size());
		assertEquals(redirect, h.exchanger.grants.get(0).redirectUri);
	}

	@Test
	public void usesOneAddressOnly() throws Exception
	{
		connect();
		assertEquals(1, h.bound.size());
		assertEquals(1, h.browser.opened.size());
	}

	@Test
	public void showsAnErrorAndCreatesNoAttemptWhenNeitherAddressBinds()
	{
		h.parts.binder = address -> {
			h.bound.add(address);
			throw new IOException("denied");
		};

		connect();

		assertEquals(2, h.bound.size());
		assertEquals(1, h.statuses.size());
		assertEquals(Phase.BIND_FAILED, h.lastPhase());
		assertEquals(0, h.last().attempt());
		assertTrue(h.browser.opened.isEmpty());
		assertTrue(h.scheduler.tasks.isEmpty());
		assertTrue(h.exchanger.grants.isEmpty());
	}

	@Test
	public void aBindFailureStillSupersedesTheRunningAttempt() throws Exception
	{
		connect();
		String firstRedirect = redirectUri();
		CallbackListener.Binder real = h.parts.binder;
		h.parts.binder = address -> {
			throw new IOException("denied");
		};

		auth.connect(ORIGIN);

		assertFalse(accepting(firstRedirect));
		assertEquals(Phase.BIND_FAILED, h.lastPhase());
		h.parts.binder = real;
		auth.connect(ORIGIN);
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(2, h.last().attempt());
	}

	// --- the authorization request -----------------------------------------

	@Test
	public void buildsTheCanonicalAuthorizationUrlAndOpensItThroughTheLauncher()
	{
		connect();

		assertEquals(1, h.browser.opened.size());
		String url = h.browser.opened.get(0);
		assertTrue(url, url.startsWith(ORIGIN + "/api/auth/authorize?"));
		Map<String, String> params = h.authorizationParams();
		assertEquals("code", params.get("response_type"));
		assertEquals("flip-runelite", params.get("client_id"));
		assertEquals("S256", params.get("code_challenge_method"));
		assertEquals("Test PC", params.get("device_name"));
		assertEquals(43, params.get("code_challenge").length());
		assertEquals(43, params.get("state").length());
		assertNull(params.get("scope"));
		assertNull(params.get("requested_device_id"));
		assertNull(params.get("code_verifier"));
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(url, h.last().copyableUrl());
	}

	@Test
	public void theChallengeIsTheS256OfTheVerifierSentAtExchange() throws Exception
	{
		connect();
		Map<String, String> params = h.authorizationParams();

		assertEquals(200, deliverCode("the-code"));
		h.await(Phase.EXCHANGING);

		TokenExchanger.Grant grant = h.exchanger.grants.get(0);
		assertEquals(PkceChallenge.s256(grant.verifier), params.get("code_challenge"));
		assertNotEquals(grant.verifier, params.get("state"));
	}

	@Test
	public void everyAttemptUsesFreshVerifierAndState() throws Exception
	{
		connect();
		Map<String, String> first = h.authorizationParams();
		auth.connect(ORIGIN);
		Map<String, String> second = h.authorizationParams();

		assertNotEquals(first.get("state"), second.get("state"));
		assertNotEquals(first.get("code_challenge"), second.get("code_challenge"));
		assertNotEquals(first.get("redirect_uri"), second.get("redirect_uri"));
	}

	@Test
	public void offersAStoredDeviceHintAsRequestedDeviceId()
	{
		h.hints.remember(ORIGIN + "/", DEVICE_ID);
		connect();
		assertEquals(DEVICE_ID, h.authorizationParams().get("requested_device_id"));
	}

	@Test
	public void sendsNoHintForAnotherOrigin()
	{
		h.hints.remember("https://other.example/", DEVICE_ID);
		connect();
		assertNull(h.authorizationParams().get("requested_device_id"));
	}

	@Test
	public void neverWritesTheHintStoreItselfEvenWhenTheServerReturnsAnotherDevice() throws Exception
	{
		h.hints.remember(ORIGIN + "/", DEVICE_ID);
		Map<String, String> before = Map.copyOf(h.storage);
		connect();
		deliverCode("abc");
		h.await(Phase.EXCHANGING);
		h.exchanger.succeed(0, "token", 3600);
		h.await(Phase.AUTHORIZED);

		assertEquals(before, h.storage);
	}

	@Test
	public void rejectsOriginsThatAreNotHttpsOrExplicitLoopback()
	{
		auth = h.build();
		for (String bad : new String[] {null, "", "flip.example", "http://flip.example", "ftp://flip.example",
			"https://user:pw@flip.example", "https://flip.example/?q=1", "https://flip.example/#f",
			"https://flip.example/prefix", "http://localhost:8000", "http://0.0.0.0:8000"})
		{
			try
			{
				auth.connect(bad);
				fail("accepted " + bad);
			}
			catch (IllegalArgumentException expected)
			{
				// refused
			}
		}
		assertTrue(h.bound.isEmpty());
		assertTrue(h.statuses.isEmpty());
		auth.connect("http://127.0.0.1:8000");
		auth.connect("https://flip.example:8443");
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
	}

	// --- the Browser ----------------------------------------------------

	@Test
	public void opensTheBrowserOffTheCallingThread()
	{
		ManualExecutor io = new ManualExecutor();
		h.parts.io = io;

		connect();

		assertTrue(h.browser.opened.isEmpty());
		assertEquals(1, io.queued.size());
		io.runAll();
		assertEquals(1, h.browser.opened.size());
	}

	@Test
	public void presentsACopyableUrlWhileTheListenerStaysUpWhenTheBrowserWillNotOpen() throws Exception
	{
		h.browser.fail = true;

		connect();

		AuthorizationStatus status = h.last();
		assertEquals(Phase.AWAITING_BROWSER, status.phase());
		assertNotNull(status.copyableUrl());
		assertTrue(status.copyableUrl().startsWith(ORIGIN + "/api/auth/authorize?"));
		Map<String, String> params = AuthorizationHarness.params(status.copyableUrl());
		assertTrue(accepting(params.get("redirect_uri")));
		assertEquals(200, get(params.get("redirect_uri"), callback("code=abc&state=" + enc(params.get("state")))));
		h.await(Phase.EXCHANGING);
	}

	@Test
	public void aBrowserFailureAfterTheAttemptEndedShowsNothing()
	{
		ManualExecutor io = new ManualExecutor();
		h.parts.io = io;
		h.browser.fail = true;
		connect();
		int before = h.statuses.size();
		auth.cancel();

		io.runAll();

		assertEquals(before + 1, h.statuses.size());
		assertEquals(Phase.CANCELLED, h.lastPhase());
	}

	// --- callback validation ---------------------------------------------

	@Test
	public void acceptsOnlyGetOnTheExactCallbackPath() throws Exception
	{
		connect();
		String redirect = redirectUri();
		String good = "code=abc&state=" + enc(state());

		assertEquals(405, AuthorizationHarness.request("POST", redirect, "/callback?" + good));
		assertEquals(405, AuthorizationHarness.request("HEAD", redirect, "/callback?" + good));
		assertEquals(405, AuthorizationHarness.request("PUT", redirect, "/callback?" + good));
		assertEquals(404, get(redirect, "/?" + good));
		assertEquals(404, get(redirect, "/callback/?" + good));
		assertEquals(404, get(redirect, "/callback/extra?" + good));
		assertEquals(404, get(redirect, "/Callback?" + good));
		assertEquals(404, get(redirect, "/%63allback?" + good));
		assertEquals(404, get(redirect, "/favicon.ico"));

		assertTrue(h.exchanger.grants.isEmpty());
		assertTrue(accepting(redirect));
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(200, get(redirect, "/callback?" + good));
		h.await(Phase.EXCHANGING);
	}

	@Test
	public void rejectsMalformedMissingDuplicateExtraAndWrongStateWithoutEndingTheAttempt() throws Exception
	{
		connect();
		String redirect = redirectUri();
		String state = enc(state());
		String[] bad = {
			"",
			"code=abc",
			"state=" + state,
			"code=abc&state=wrong",
			"code=abc&state=" + state + "x",
			"code=abc&state=",
			"code=&state=" + state,
			"code=abc&state=" + state + "&state=" + state,
			"code=abc&code=def&state=" + state,
			"code=abc&state=" + state + "&extra=1",
			"code=abc&state=" + state + "&error=access_denied",
			"error=access_denied&error=access_denied&state=" + state,
			"error=access_denied",
			"error=bad%20value&state=" + state,
			"code=abc&state",
			"code=abc&&state=" + state,
			"code=a%zzc&state=" + state,
			"code=a%20c&state=" + state,
			"CODE=abc&state=" + state,
			"code=" + "a".repeat(600) + "&state=" + state,
			"code=abc&state=" + state + "&pad=" + "x".repeat(3000),
		};
		for (String query : bad)
		{
			int status = get(redirect, "/callback?" + query);
			assertEquals(query, 400, status);
		}

		assertTrue(h.exchanger.grants.isEmpty());
		assertTrue(accepting(redirect));
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(1, h.statuses.size());
		assertEquals(200, deliverCode("real"));
		h.await(Phase.EXCHANGING);
		assertEquals("real", h.exchanger.grants.get(0).code);
	}

	@Test
	public void rejectsARequestWhoseHostHeaderIsNotTheBoundAddress() throws Exception
	{
		connect();
		String redirect = redirectUri();
		java.net.URI uri = java.net.URI.create(redirect);
		String request = "GET /callback?code=abc&state=" + enc(state()) + " HTTP/1.1\r\nHost: attacker.example:"
			+ uri.getPort() + "\r\nConnection: close\r\n\r\n";
		try (java.net.Socket socket = new java.net.Socket("127.0.0.1", uri.getPort()))
		{
			socket.getOutputStream().write(request.getBytes(java.nio.charset.StandardCharsets.US_ASCII));
			socket.getOutputStream().flush();
			String reply = new String(socket.getInputStream().readAllBytes(), java.nio.charset.StandardCharsets.US_ASCII);
			assertTrue(reply, reply.startsWith("HTTP/1.1 400"));
		}
		assertTrue(h.exchanger.grants.isEmpty());
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
	}

	@Test
	public void responsesAreGenericUncachedAndCarryNoParameters() throws Exception
	{
		connect();
		String redirect = redirectUri();
		String wrong = AuthorizationHarness.body(redirect, "/callback?code=secretcode&state=wrongstate");
		assertEquals("Request not accepted.", wrong);

		String ok = AuthorizationHarness.body(redirect, "/callback?code=secretcode&state=" + enc(state()));
		assertEquals("Return to RuneLite. You can close this tab.", ok);
		assertFalse(ok.contains("secretcode"));
	}

	@Test
	public void percentEncodedStateIsDecodedBeforeItIsCompared() throws Exception
	{
		connect();
		String encoded = state().replace("-", "%2D").replace("_", "%5F");
		assertEquals(200, get(redirectUri(), "/callback?code=abc&state=" + encoded));
		h.await(Phase.EXCHANGING);
	}

	// --- terminal outcomes -----------------------------------------------

	@Test
	public void aValidCodeIsExchangedOnceThenTheListenerClosesAndSecretsAreDropped() throws Exception
	{
		connect();
		String redirect = redirectUri();

		assertEquals(200, deliverCode("code-1"));
		h.await(Phase.EXCHANGING);

		assertFalse("listener should be closed", accepting(redirect));
		assertEquals(1, h.exchanger.grants.size());
		TokenExchanger.Grant grant = h.exchanger.grants.get(0);
		assertEquals("code-1", grant.code);
		assertEquals(redirect, grant.redirectUri);
		assertEquals(43, grant.verifier.length());
		assertEquals(ORIGIN + "/", h.exchanger.origins.get(0).toString());
		assertTrue(h.scheduler.cancelled.get(0));
		assertNull(auth.credential());

		h.exchanger.succeed(0, "bearer-secret", 3600);
		AuthorizationStatus done = h.await(Phase.AUTHORIZED);
		assertEquals("bearer-secret", done.token().value());
		assertEquals("bearer-secret", auth.credential().value());
		assertEquals(1, h.exchanger.grants.size());
	}

	@Test
	public void aSecondValidCallbackAfterSuccessIsRefused() throws Exception
	{
		connect();
		String redirect = redirectUri();
		String query = "/callback?code=abc&state=" + enc(state());
		assertEquals(200, get(redirect, query));
		h.await(Phase.EXCHANGING);

		try
		{
			int status = get(redirect, query);
			assertNotEquals(200, status);
		}
		catch (IOException closed)
		{
			// the listener already stopped, which is also a refusal
		}
		assertEquals(1, h.exchanger.grants.size());
	}

	@Test
	public void simultaneousValidCallbacksHaveExactlyOneWinner() throws Exception
	{
		connect();
		String redirect = redirectUri();
		String query = "/callback?code=abc&state=" + enc(state());
		int callers = 6;
		List<Thread> workers = new ArrayList<>();
		ExecutorService pool = Executors.newFixedThreadPool(callers, task -> {
			Thread worker = new Thread(task, "callback-caller-" + workers.size());
			worker.setDaemon(true);
			workers.add(worker);
			return worker;
		});
		CyclicBarrier barrier = new CyclicBarrier(callers);
		try
		{
			List<Future<Integer>> results = new ArrayList<>();
			for (int i = 0; i < callers; i++)
			{
				results.add(pool.submit(() -> {
					barrier.await(5, TimeUnit.SECONDS);
					try
					{
						return get(redirect, query);
					}
					catch (IOException refusedOrReset)
					{
						return -1;
					}
				}));
			}
			int wins = 0;
			for (Future<Integer> result : results)
			{
				if (result.get(30, TimeUnit.SECONDS) == 200)
				{
					wins++;
				}
			}
			assertEquals(1, wins);
		}
		catch (TimeoutException timeout)
		{
			throw new AssertionError(callbackWorkerDetails("Callback workers did not finish", workers));
		}
		finally
		{
			pool.shutdownNow();
			if (!pool.awaitTermination(10, TimeUnit.SECONDS))
			{
				throw new AssertionError(callbackWorkerDetails("Callback workers did not terminate", workers));
			}
		}
		h.await(Phase.EXCHANGING);
		assertEquals(1, h.exchanger.grants.size());
	}

	private static String callbackWorkerDetails(String message, List<Thread> workers)
	{
		StringBuilder details = new StringBuilder(message);
		for (Thread worker : workers)
		{
			details.append("\n").append(worker.getName()).append(" ").append(worker.getState());
			for (StackTraceElement frame : worker.getStackTrace())
			{
				details.append("\n  ").append(frame);
			}
		}
		return details.toString();
	}

	@Test
	public void denialEndsTheAttemptDistinctly() throws Exception
	{
		connect();
		String redirect = redirectUri();

		assertEquals(200, get(redirect, "/callback?error=access_denied&state=" + enc(state())));
		AuthorizationStatus status = h.await(Phase.DENIED);

		assertEquals(1, status.attempt());
		assertTrue(h.exchanger.grants.isEmpty());
		assertFalse(accepting(redirect));
		assertTrue(h.scheduler.cancelled.get(0));
		assertNull(auth.credential());
	}

	@Test
	public void anyOtherOAuthErrorIsRefusedNotDenied() throws Exception
	{
		connect();
		assertEquals(200, get(redirectUri(), "/callback?error=server_error&state=" + enc(state())));
		h.await(Phase.REFUSED);
		assertTrue(h.exchanger.grants.isEmpty());
	}

	@Test
	public void theDeadlineIsTwoMinutesAndEndsTheAttemptPromptly() throws Exception
	{
		connect();
		String redirect = redirectUri();
		assertEquals(List.of(Duration.ofMinutes(2)), h.scheduler.delays);

		h.scheduler.fireLast();

		assertEquals(Phase.TIMED_OUT, h.lastPhase());
		assertFalse(accepting(redirect));
		assertTrue(h.exchanger.grants.isEmpty());
	}

	@Test
	public void aDeadlineThatFiresAfterTheCallbackWasAcceptedChangesNothing() throws Exception
	{
		connect();
		assertEquals(200, deliverCode("abc"));
		h.await(Phase.EXCHANGING);

		h.scheduler.forceFire(0);

		assertEquals(Phase.EXCHANGING, h.lastPhase());
		h.exchanger.succeed(0, "t", 60);
		h.await(Phase.AUTHORIZED);
	}

	@Test
	public void aDeadlineThatFiresDuringListenerDrainDoesNotEndTheAcceptedCallback() throws Exception
	{
		CallbackListener.Binder real = h.parts.binder;
		h.parts.binder = address -> new AuthorizationHarness.StopHookServer(real.bind(address),
			() -> h.scheduler.forceFire(0));
		connect();

		assertEquals(200, deliverCode("abc"));
		h.await(Phase.EXCHANGING);

		assertEquals(1, h.exchanger.grants.size());
		assertTrue(h.scheduler.cancelled.get(0));
		assertFalse(h.statuses.stream().anyMatch(status -> status.phase() == Phase.TIMED_OUT));
	}

	@Test
	public void aDeadlineFromASupersededAttemptDoesNotEndTheNewOne() throws Exception
	{
		connect();
		auth.connect(ORIGIN);

		h.scheduler.forceFire(0);

		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(2, h.last().attempt());
		assertTrue(accepting(redirectUri()));
	}

	@Test
	public void cancelStopsPromptlyAndLaterCallbacksGoNowhere() throws Exception
	{
		connect();
		String redirect = redirectUri();
		String query = "/callback?code=abc&state=" + enc(state());

		auth.cancel();

		assertEquals(Phase.CANCELLED, h.lastPhase());
		assertFalse(accepting(redirect));
		assertTrue(h.scheduler.cancelled.get(0));
		try
		{
			get(redirect, query);
			fail("listener should be closed");
		}
		catch (IOException expected)
		{
			// connection refused
		}
		assertTrue(h.exchanger.grants.isEmpty());
	}

	@Test
	public void cancelWithNoAttemptDoesNothing()
	{
		auth = h.build();
		auth.cancel();
		assertTrue(h.statuses.isEmpty());
	}

	@Test
	public void cancelDuringExchangeCallsItOffAndIgnoresALateSuccess() throws Exception
	{
		connect();
		deliverCode("abc");
		h.await(Phase.EXCHANGING);

		auth.cancel();
		assertEquals(Phase.CANCELLED, h.lastPhase());
		assertTrue(h.exchanger.cancelled.get(0));

		h.exchanger.succeed(0, "late-token", 3600);

		assertEquals(Phase.CANCELLED, h.lastPhase());
		assertNull(auth.credential());
		assertEquals(0, h.statuses.stream().filter(s -> s.phase() == Phase.AUTHORIZED).count());
	}

	@Test
	public void exchangeFailureLeavesNoCredentialAndNeedsAnotherAuthorization() throws Exception
	{
		connect();
		deliverCode("abc");
		h.await(Phase.EXCHANGING);

		h.exchanger.fail(0);

		assertEquals(Phase.EXCHANGE_FAILED, h.lastPhase());
		assertNull(auth.credential());
		assertEquals(1, h.exchanger.grants.size());
		auth.connect(ORIGIN);
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(2, h.last().attempt());
	}

	@Test
	public void aLateExchangeResponseAfterTheAttemptWasSupersededIsIgnored() throws Exception
	{
		connect();
		deliverCode("abc");
		h.await(Phase.EXCHANGING);

		auth.connect(ORIGIN);
		h.exchanger.succeed(0, "stale-token", 3600);
		h.exchanger.fail(0);

		assertNull(auth.credential());
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(2, h.last().attempt());
		assertTrue(h.exchanger.cancelled.get(0));
	}

	@Test
	public void aSecondConnectSupersedesAndClosesTheFirstListener() throws Exception
	{
		connect();
		String firstRedirect = redirectUri();
		String firstQuery = "/callback?code=abc&state=" + enc(state());

		auth.connect(ORIGIN);

		assertFalse(accepting(firstRedirect));
		assertTrue(accepting(redirectUri()));
		assertTrue(h.scheduler.cancelled.get(0));
		assertEquals(2, h.last().attempt());
		assertEquals(0, h.statuses.stream().filter(s -> s.phase() == Phase.CANCELLED).count());
		try
		{
			get(firstRedirect, firstQuery);
			fail("old listener should be closed");
		}
		catch (IOException expected)
		{
			// refused
		}
		// the old state is worthless to the new listener
		assertEquals(400, get(redirectUri(), firstQuery));
		assertTrue(h.exchanger.grants.isEmpty());
	}

	@Test
	public void logoutDropsTheCredentialAndEndsTheAttempt() throws Exception
	{
		connect();
		deliverCode("abc");
		h.await(Phase.EXCHANGING);
		h.exchanger.succeed(0, "token", 3600);
		assertNotNull(auth.credential());

		auth.logout();

		assertNull(auth.credential());
		auth.connect(ORIGIN);
		String redirect = redirectUri();
		auth.logout();
		assertEquals(Phase.CANCELLED, h.lastPhase());
		assertFalse(accepting(redirect));
	}

	@Test
	public void shutdownClosesTheListenerAndRefusesFurtherConnects()
	{
		connect();
		String redirect = redirectUri();

		auth.shutdown();

		assertFalse(accepting(redirect));
		assertEquals(Phase.CANCELLED, h.lastPhase());
		try
		{
			auth.connect(ORIGIN);
			fail("connect after shutdown");
		}
		catch (IllegalStateException expected)
		{
			// refused
		}
	}

	// --- the in-memory credential -----------------------------------------

	@Test
	public void theCredentialExpiresWhenTheServerSaidAndNeedsTheBrowserAgain() throws Exception
	{
		connect();
		deliverCode("abc");
		h.await(Phase.EXCHANGING);
		h.exchanger.succeed(0, "token", 3600);

		h.clock.now += 3_600_000L - 1;
		assertNotNull(auth.credential());
		h.clock.now += 1;
		assertNull(auth.credential());
	}

	@Test
	public void anInvalidBearerDropsTheCredential() throws Exception
	{
		connect();
		deliverCode("abc");
		h.await(Phase.EXCHANGING);
		h.exchanger.succeed(0, "token", 3600);

		auth.invalidate();

		assertNull(auth.credential());
	}

	@Test
	public void aRestartStartsWithNoCredentialAndNothingPersistedButTheDeviceHint() throws Exception
	{
		h.hints.remember(ORIGIN + "/", DEVICE_ID);
		connect();
		deliverCode("the-code");
		h.await(Phase.EXCHANGING);
		h.exchanger.succeed(0, "bearer-secret", 3600);
		assertNotNull(auth.credential());

		BrowserAuthorization restarted = h.build();

		assertNull(restarted.credential());
		assertEquals(1, h.storage.size());
		assertEquals(DEVICE_ID, h.storage.values().iterator().next());
		for (String value : h.storage.values())
		{
			assertFalse(value.contains("bearer-secret"));
			assertFalse(value.contains("the-code"));
		}
		restarted.connect(ORIGIN);
		assertEquals(Phase.AWAITING_BROWSER, h.lastPhase());
		assertEquals(DEVICE_ID, h.authorizationParams().get("requested_device_id"));
		restarted.shutdown();
	}

	@Test
	public void aStatusListenerThatThrowsDoesNotWedgeTheAttempt() throws Exception
	{
		auth = h.build(status -> {
			throw new IllegalStateException("listener bug");
		});
		auth.connect(ORIGIN);
		auth.cancel();
		assertEquals(Phase.CANCELLED, h.lastPhase());
		auth.connect(ORIGIN);
		assertEquals(2, h.last().attempt());
	}

	private static void assumeIPv6Loopback()
	{
		try (ServerSocket socket = new ServerSocket())
		{
			socket.bind(new InetSocketAddress(InetAddress.getByAddress(new byte[16] /* :: */), 0));
		}
		catch (IOException e)
		{
			org.junit.Assume.assumeNoException("no IPv6 on this host", e);
		}
		try (ServerSocket socket = new ServerSocket())
		{
			byte[] loopback = new byte[16];
			loopback[15] = 1;
			socket.bind(new InetSocketAddress(InetAddress.getByAddress(loopback), 0));
		}
		catch (IOException e)
		{
			org.junit.Assume.assumeNoException("no IPv6 loopback on this host", e);
		}
	}
}
