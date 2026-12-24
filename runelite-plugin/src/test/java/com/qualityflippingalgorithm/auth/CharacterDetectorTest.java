package com.qualityflippingalgorithm.auth;

import static com.qualityflippingalgorithm.auth.SessionHarness.DEVICE_B;
import static com.qualityflippingalgorithm.auth.SessionHarness.me;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.CharacterDetector;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.auth.SessionHarness.Reply;
import com.qualityflippingalgorithm.auth.SessionHarness.Seen;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.function.BooleanSupplier;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Character detection over the Plugin session, end to end through
 * {@link SessionHarness}: the real session, real OkHttp calls to a scripted
 * loopback server, and the scheduler under the test's hand. The plugin calls
 * {@link CharacterDetector#sessionChanged} on every Sidebar view; {@link #views}
 * does the same here.
 */
public class CharacterDetectorTest
{
	private static final String DETECT = "/api/character-detections";
	private static final long HASH = 7364519283746501928L;
	/** The pending connection character-detection-response-confirmation.json names. */
	private static final String CONNECTION_HANDLE = "BwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyAhIiMkJSY";

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private SessionHarness h;
	private FlipApiClient api;
	private CharacterDetector detector;
	/** What the card was told, in order; a null entry clears it. */
	private final List<CharacterDetection> shown = new CopyOnWriteArrayList<>();
	private int fed;
	private int unavailable;

	@Before
	public void setUp() throws Exception
	{
		h = new SessionHarness(temp.getRoot().toPath().resolve("runelite.properties"));
		h.start();
		api = new FlipApiClient(h.http, new Gson());
		detector = new CharacterDetector(api, h.session, h.ui, h.scheduler, () -> 0,
			(detection, checkedBinding, revision) -> shown.add(detection == null ? NONE : detection));
		h.server.byDefault(DETECT, new Reply(200, fixture("character-detection-response.json")));
	}

	@After
	public void tearDown()
	{
		h.close();
	}

	private static final CharacterDetection NONE = new CharacterDetection();

	@Test
	public void detectionCarriesTheBearerAndTheStrictBodyAndTheCardGetsTheCharacter() throws Exception
	{
		connect();
		detector.observe(new CharacterDetectionRequest(HASH, " Zezima ", CharacterDetectionRequest.MEMBER));
		h.untilRequested(DETECT, 1);
		awaitShown(c -> c != NONE);

		Seen seen = h.server.requests(DETECT).get(0);
		assertEquals("POST", seen.method);
		assertTrue(seen.authorization.startsWith("Bearer "));
		assertNull(seen.cookie);
		assertNull(seen.query);
		assertEquals(new JsonParser().parse(fixture("character-detection-request.json")),
			new JsonParser().parse(seen.body));
		CharacterDetection answer = last();
		assertEquals(CharacterDetection.ASSIGNED, answer.outcome());
		assertEquals("Zezima", answer.character().displayLabel());
		assertNull(answer.websitePath());
	}

	@Test
	public void theAnsweredCharacterScopesPortfolioRequestsUntilTheLoginEnds() throws Exception
	{
		connect();
		assertNull("nothing is scoped before an answer", api.detectedCharacter());
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		awaitShown(c -> c != NONE);
		assertEquals(new DetectedCharacter("3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93", "account:" + HASH),
			api.detectedCharacter());

		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		detector.observe(new CharacterDetectionRequest(2002, "Alt", CharacterDetectionRequest.UNKNOWN));
		assertNull("another login drops the previous Character at once", api.detectedCharacter());
		h.untilRequested(DETECT, 2);
		awaitShown(c -> c != NONE && CharacterDetection.CONFIRMATION_NEEDED.equals(c.outcome()));
		assertNull("an answer without a Character scopes nothing", api.detectedCharacter());

		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		h.untilRequested(DETECT, 3);
		awaitShown(c -> c != NONE && CharacterDetection.ASSIGNED.equals(c.outcome()) && api.detectedCharacter() != null);
		detector.logout();
		assertNull("a game logout drops it", api.detectedCharacter());
	}

	@Test
	public void aMissingNameIsSentAsNullAndMembershipAsObserved() throws Exception
	{
		connect();
		detector.observe(new CharacterDetectionRequest(1001, null, CharacterDetectionRequest.UNKNOWN));
		h.untilRequested(DETECT, 1);
		JsonObject body = new JsonParser().parse(h.server.requests(DETECT).get(0).body).getAsJsonObject();
		assertTrue(body.get("display_name").isJsonNull());
		assertEquals("1001", body.get("account_hash").getAsString());
		assertEquals("unknown", body.get("membership").getAsString());
		assertEquals("standard", body.get("profile_type").getAsString());
	}

	@Test
	public void anObservationBeforeConnectGoesOutOnceConnectedAndARenewalSendsNothingMore() throws Exception
	{
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		h.settle();
		assertEquals("nothing goes out without a session", 0, h.server.requests(DETECT).size());

		connect();
		h.untilRequested(DETECT, 1);
		awaitShown(c -> c != NONE);

		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		views();
		h.settle();
		assertEquals("the same binding already has its answer", 1, h.server.requests(DETECT).size());
	}

	@Test
	public void confirmationNeededReachesTheCardWithoutACharacter() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		connect();
		detector.observe(new CharacterDetectionRequest(2002, "Alt", CharacterDetectionRequest.UNKNOWN));
		awaitShown(c -> c != NONE);
		assertEquals(CharacterDetection.CONFIRMATION_NEEDED, last().outcome());
		assertNull(last().character());
		assertEquals(CONNECTION_HANDLE, last().connectionHandle());
		assertEquals("/characters/confirm?connection=" + CONNECTION_HANDLE, last().websitePath());
	}

	@Test
	public void a401RenewsTheSessionAndAsksAgainUnderTheSuccessor() throws Exception
	{
		h.server.script(DETECT, new Reply(401, "{\"detail\":\"no\",\"code\":\"authentication_required\"}"));
		connect();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		h.untilRequested(DETECT, 1);
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		views();
		h.untilRequested(DETECT, 2);
		awaitShown(c -> c != NONE);

		List<Seen> sent = h.server.requests(DETECT);
		assertNotEquals("the retry carries the renewed bearer", sent.get(0).authorization, sent.get(1).authorization);
		assertEquals(sent.get(0).body, sent.get(1).body);
		assertEquals(CharacterDetection.ASSIGNED, last().outcome());
	}

	@Test
	public void anUnavailableServerIsAskedAgainAfterItsRetryAfter() throws Exception
	{
		h.server.script(DETECT, new Reply(429, "{\"detail\":\"slow\",\"code\":\"rate_limited\"}")
			.header("Retry-After", "7"));
		connect();
		int scheduled = h.scheduler.tasks.size();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		h.untilRequested(DETECT, 1);
		await(() -> h.scheduler.tasks.size() > scheduled, "no retry was scheduled");
		assertEquals(Duration.ofSeconds(7), h.scheduler.delays.get(scheduled));
		assertEquals("nothing goes out before the deadline", 1, h.server.requests(DETECT).size());

		h.scheduler.tasks.get(scheduled).run();
		h.untilRequested(DETECT, 2);
		awaitShown(c -> c != NONE);
	}

	@Test
	public void aManualCheckWaitsOutTheFinalRateLimit() throws Exception
	{
		for (int i = 0; i < 3; i++)
		{
			h.server.script(DETECT, new Reply(429, "{\"detail\":\"slow\",\"code\":\"rate_limited\"}")
				.header("Retry-After", "7"));
		}
		connect();
		int first = h.scheduler.tasks.size();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		for (int i = 0; i < 3; i++)
		{
			int timer = first + i;
			await(() -> h.scheduler.tasks.size() > timer, "missing rate limit for attempt " + (i + 1));
			if (i < 2)
			{
				h.scheduler.forceFire(timer);
			}
		}

		AtomicBoolean refreshed = new AtomicBoolean();
		detector.refresh(() -> refreshed.set(true));
		assertFalse("the manual request waits for the third deadline", h.scheduler.cancelled.get(first + 2));
		h.scheduler.forceFire(first + 2);
		await(refreshed::get, "the queued check never completed");
		assertEquals("only one check after the deadline", 4, h.server.requests(DETECT).size());
	}

	@Test
	public void aRenewalDuringBackoffWaitsForTheDeadlineAndTheOldTimerSettlesNothing() throws Exception
	{
		h.server.script(DETECT, new Reply(429, "{\"detail\":\"slow\",\"code\":\"rate_limited\"}")
			.header("Retry-After", "7"));
		CountDownLatch release = new CountDownLatch(1);
		Reply held = new Reply(200, fixture("character-detection-response.json"));
		held.hold = release;
		h.server.script(DETECT, held);
		connect();
		int retry = h.scheduler.tasks.size();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		h.untilRequested(DETECT, 1);
		await(() -> h.scheduler.tasks.size() > retry, "no retry was scheduled");
		assertEquals(Duration.ofSeconds(7), h.scheduler.delays.get(retry));

		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		views();
		settleFor(Duration.ofMillis(300));
		assertEquals("a renewal of the same binding waits for the deadline", 1, h.server.requests(DETECT).size());

		h.scheduler.forceFire(retry);
		h.untilRequested(DETECT, 2);
		h.scheduler.forceFire(retry);
		views();
		settleFor(Duration.ofMillis(300));
		assertEquals("the spent timer sends nothing beside the flight out", 2, h.server.requests(DETECT).size());

		release.countDown();
		awaitShown(c -> c != NONE);
		assertEquals(CharacterDetection.ASSIGNED, last().outcome());
		settleFor(Duration.ofMillis(300));
		assertEquals(2, h.server.requests(DETECT).size());
	}

	@Test
	public void aRefusedOrMalformedAnswerIsNotSentAgain() throws Exception
	{
		h.server.script(DETECT, new Reply(422, "{\"detail\":\"no\",\"code\":\"unsupported_profile_type\"}"));
		connect();
		int scheduled = h.scheduler.tasks.size();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		h.untilRequested(DETECT, 1);
		views();
		settleFor(Duration.ofMillis(300));
		assertEquals(1, h.server.requests(DETECT).size());
		assertEquals("no retry is scheduled", scheduled, h.scheduler.tasks.size());

		// A website action must stay on the connected origin.
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")
			.replace("\"/characters/", "\"https://elsewhere.example/characters/")));
		detector.observe(new CharacterDetectionRequest(2002, "Alt", CharacterDetectionRequest.UNKNOWN));
		h.untilRequested(DETECT, 2);
		settleFor(Duration.ofMillis(300));
		assertTrue("an off-origin website action names nothing: " + shown, shown.stream().allMatch(c -> c == NONE));

		// A confirmation names the pending connection it asks about.
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")
			.replace("\"" + CONNECTION_HANDLE + "\",", "null,")));
		detector.observe(new CharacterDetectionRequest(2003, "Other", CharacterDetectionRequest.UNKNOWN));
		h.untilRequested(DETECT, 3);
		settleFor(Duration.ofMillis(300));
		assertTrue("a confirmation without its connection names nothing: " + shown, shown.stream().allMatch(c -> c == NONE));
	}

	@Test
	public void aQueuedFailureCannotMarkTheNextLoginOffline() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		h.server.script(DETECT, new Reply(503, ""));
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the failed check was not queued after the initial clear");

		detector.logout();
		detector.observe(new CharacterDetectionRequest(2002, "Alt", CharacterDetectionRequest.UNKNOWN));
		detectionUi.runAll();
		assertEquals("the previous login cannot signal an outage", 0, unavailable);
	}

	@Test
	public void aQueuedAnswerIsRetiredWhenTheGameLoginEnds() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the reply was not checked and queued");

		detector.logout();
		detectionUi.runAll();
		assertEquals("the current game login keeps the card clear", NONE, last());
		assertTrue("a retired answer cannot restore Character or access: " + shown,
			shown.stream().allMatch(c -> c == NONE));
		assertNull(api.detectedCharacter());
	}

	@Test
	public void aQueuedAnswerCannotReplaceTheNextGameCharactersDisplay() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the first reply was not checked");

		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		detector.observe(new CharacterDetectionRequest(2002, "Alt", CharacterDetectionRequest.UNKNOWN));
		await(() -> detectionUi.queue.size() == 4, "the next Character's answer was not queued");
		detectionUi.runAll();
		assertEquals(CharacterDetection.CONFIRMATION_NEEDED, last().outcome());
		assertTrue("the previous Character and access never return: " + shown,
			shown.stream().allMatch(c -> c == NONE || CharacterDetection.CONFIRMATION_NEEDED.equals(c.outcome())));
		assertNull(api.detectedCharacter());
	}

	@Test
	public void anObsoleteRateLimitRetainsTheDelayWithoutReportingAnOutage() throws Exception
	{
		SessionHarness.QueueExecutor ui = separateDetectionUi();
		int retry = answerAfterRenewal(ui, new Reply(429, "{\"detail\":\"slow\",\"code\":\"rate_limited\"}")
			.header("Retry-After", "7"));
		await(() -> h.scheduler.tasks.size() > retry, "the renewed check lost Retry-After");
		ui.runAll();
		assertEquals("the superseded request cannot mark the successor offline", 0, unavailable);
		assertEquals(Duration.ofSeconds(7), h.scheduler.delays.get(retry));
		assertEquals("wait for the requested deadline", 2, h.server.requests(DETECT).size());
		h.scheduler.forceFire(retry);
		h.untilRequested(DETECT, 3);
		assertNotEquals("the next check uses the renewed session",
			h.server.requests(DETECT).get(1).authorization, h.server.requests(DETECT).get(2).authorization);
	}

	@Test
	public void anObsoleteRefusalCannotSettleTheRenewedCheck() throws Exception
	{
		SessionHarness.QueueExecutor ui = separateDetectionUi();
		answerAfterRenewal(ui, new Reply(422, "{\"detail\":\"no\",\"code\":\"unsupported_profile_type\"}"));
		await(() -> !ui.queue.isEmpty(), "the current check never answered");
		ui.runAll();
		assertEquals("no outage from the superseded refusal", 0, unavailable);
		assertEquals("a current answer replaced the old one", 2, shown.stream().filter(c -> c != NONE).count());
	}

	private int answerAfterRenewal(SessionHarness.QueueExecutor ui, Reply late) throws Exception
	{
		connect();
		ui.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> ui.queue.size() == 2, "the original Character was not resolved");
		ui.runAll();

		CountDownLatch release = new CountDownLatch(1);
		late.hold = release;
		h.server.script(DETECT, late);
		detector.refresh();
		h.untilRequested(DETECT, 2);
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		views();
		int scheduled = h.scheduler.tasks.size();
		release.countDown();
		return scheduled;
	}

	@Test
	public void aQueuedAnswerSurvivesRenewalOfItsBinding() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the reply was not checked and queued");

		h.storage.held = true;
		h.session.reportUnauthorized(h.session.authorization());
		h.until(SessionView.Phase.RESUMING);
		views();
		assertNull("no personal request can run during renewal", h.session.authorization());
		detectionUi.runAll();
		assertEquals(CharacterDetection.ASSIGNED, last().outcome());
		assertEquals("Zezima", last().character().displayLabel());

		h.storage.held = false;
		h.until(view -> view.phase() == Phase.CONNECTED && h.refreshes.get() == 1);
		views();
		detectionUi.runAll();
		assertEquals("the verified answer still stands after reconnection", CharacterDetection.ASSIGNED, last().outcome());
		assertEquals("renewal does not repeat the answered observation", 1, h.server.requests(DETECT).size());
	}

	@Test
	public void aQueuedAnswerCannotFollowRenewalOntoAnotherLinkedDevice() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the original device's reply was not queued");

		// Another RuneLite has installed a connection naming a replacement Linked device.
		SavedConnection original = h.saved(h.origin());
		String replacementRefresh = h.server.newSecret();
		h.server.liveRefresh.put("family-replacement", replacementRefresh);
		SavedConnection replacement = new SavedConnection(original.origin(), DEVICE_B, replacementRefresh,
			original.revision() + 1, null);
		SessionHarness.store(h.connectionsDir).locked(ServerOrigin.parse(h.origin()), Duration.ofSeconds(5), file -> {
			file.write(replacement);
			return null;
		});
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_B)));
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		h.session.reportUnauthorized(h.session.authorization());
		h.until(view -> view.phase() == Phase.CONNECTED && DEVICE_B.equals(view.deviceId()));

		detectionUi.runAll();
		assertTrue("the original device's answer does not name a Character on the replacement device",
			shown.stream().allMatch(c -> c == NONE));
		views();
		await(() -> detectionUi.queue.size() == 2, "the replacement device's reply was not queued");
		detectionUi.runAll();
		assertEquals(CharacterDetection.CONFIRMATION_NEEDED, last().outcome());
	}

	@Test
	public void aQueuedAnswerCannotReachAnotherAccountsCard() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "Account A's reply was not checked and queued");

		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		h.connect();
		h.approve("code-" + h.browser.opened.size());
		SessionView view = h.until(v -> v.phase() == Phase.CONNECTED || v.phase() == Phase.DEVICE_CHANGED);
		if (view.phase() == Phase.DEVICE_CHANGED)
		{
			h.session.acceptDeviceChange();
			h.until(v -> v.phase() == Phase.CONNECTED && "Op Beta".equals(v.accountName()));
		}
		// Drain before forwarding the next session view: only the current binding check can reject A.
		detectionUi.runAll();
		assertTrue("the retired Account's Character and access never reach the card",
			shown.stream().allMatch(c -> c == NONE));

		views();
		await(() -> detectionUi.queue.size() == 2, "Account B's reply was not queued");
		detectionUi.runAll();
		assertEquals(CharacterDetection.CONFIRMATION_NEEDED, last().outcome());
		assertNull(last().character());
	}

	@Test
	public void aQueuedAnswerCannotSurviveLogoutAndReconnectToTheSameAccount() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the old reply was not checked and queued");

		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		h.connectAndApprove(Phase.CONNECTED);
		// The Account and device match, but the old binding ended at logout.
		detectionUi.runAll();
		assertTrue("logout retired the earlier answer even after reconnecting to the same Account",
			shown.stream().allMatch(c -> c == NONE));

		views();
		await(() -> detectionUi.queue.size() == 2, "the replacement connection's reply was not queued");
		detectionUi.runAll();
		assertEquals(CharacterDetection.CONFIRMATION_NEEDED, last().outcome());
		assertEquals("the replacement connection needs its own Character detection", 2, h.server.requests(DETECT).size());
	}

	@Test
	public void anOvertakenRefreshCannotMovePortfolioRequestsAheadOfTheSidebar() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the initial reply was not queued");
		detectionUi.runAll();
		DetectedCharacter linked = api.detectedCharacter();
		String replacement = fixture("character-detection-response.json")
			.replace(linked.characterId(), "00000000-0000-0000-0000-000000000002");
		h.server.script(DETECT, new Reply(200, replacement));
		h.server.script(DETECT, new Reply(422, "{}"));
		detector.refresh();
		await(() -> !detectionUi.queue.isEmpty(), "the replacement was not queued");
		Runnable superseded = detectionUi.queue.remove();

		detector.refresh();
		superseded.run();
		assertEquals("the old refresh must not retarget requests under the visible Character",
			last().character().characterId(), api.detectedCharacter().characterId());
		assertEquals(linked, api.detectedCharacter());
	}

	@Test
	public void aQueuedRefreshDoesNotSettleWebsiteVisitAfterTheGameLoginEnds() throws Exception
	{
		SessionHarness.QueueExecutor detectionUi = separateDetectionUi();
		connect();
		detectionUi.runAll();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		await(() -> detectionUi.queue.size() == 2, "the initial reply was not queued");
		detectionUi.runAll();

		AtomicBoolean refreshed = new AtomicBoolean();
		detector.refresh(() -> refreshed.set(true));
		await(() -> !detectionUi.queue.isEmpty(), "the current refresh reply was not queued");
		detectionUi.runAll();
		assertTrue("a current refresh settles its visit", refreshed.get());

		refreshed.set(false);
		detector.refresh(() -> refreshed.set(true));
		await(() -> !detectionUi.queue.isEmpty(), "the later refresh reply was not queued");
		detector.logout();
		detectionUi.runAll();
		assertFalse("the retired refresh must not settle a visit in a later login", refreshed.get());
		assertEquals(NONE, last());
	}

	@Test
	public void aGameLogoutClearsTheCardAndALateAnswerIsDropped() throws Exception
	{
		CountDownLatch release = new CountDownLatch(1);
		Reply held = new Reply(200, fixture("character-detection-response.json"));
		held.hold = release;
		h.server.script(DETECT, held);
		connect();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		h.untilRequested(DETECT, 1);

		detector.logout();
		release.countDown();
		settleFor(Duration.ofMillis(300));
		assertTrue("the answer for a Character no longer in the game names nothing: " + shown,
			shown.stream().allMatch(c -> c == NONE));
	}

	@Test
	public void anotherAccountClearsTheCharacterAndIsAskedForItsOwn() throws Exception
	{
		connect();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		awaitShown(c -> c != NONE);

		h.session.logout();
		h.until(Phase.RECONNECT_REQUIRED);
		h.server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-2", "Op Beta", "active", DEVICE_B)));
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		h.connect();
		h.approve("code-" + h.browser.opened.size());
		SessionView view = h.until(v -> v.phase() == Phase.CONNECTED || v.phase() == Phase.DEVICE_CHANGED);
		if (view.phase() == Phase.DEVICE_CHANGED)
		{
			h.session.acceptDeviceChange();
			h.until(v -> v.phase() == Phase.CONNECTED && "Op Beta".equals(v.accountName()));
		}
		int before = shown.size();
		views();
		h.untilRequested(DETECT, 2);
		awaitShown(c -> c != NONE && CharacterDetection.CONFIRMATION_NEEDED.equals(c.outcome()));
		assertEquals("the first Account's Character is cleared before the second is asked", NONE, shown.get(before));
	}

	@Test
	public void aRefreshShowsAWebsiteConfirmationWithoutAnotherLoginOrClearingTheCard() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		connect();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		awaitShown(c -> c != NONE && CharacterDetection.CONFIRMATION_NEEDED.equals(c.outcome()));
		assertNull(api.detectedCharacter());
		views();
		h.settle();
		assertEquals("an answered observation is not asked again on its own", 1, h.server.requests(DETECT).size());

		// The operator confirms the Character on the website, then returns.
		int before = shown.size();
		detector.refresh();
		h.untilRequested(DETECT, 2);
		awaitShown(c -> c != NONE && CharacterDetection.ASSIGNED.equals(c.outcome()));
		assertEquals(h.server.requests(DETECT).get(0).body, h.server.requests(DETECT).get(1).body);
		assertEquals(new DetectedCharacter("3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93", "account:" + HASH),
			api.detectedCharacter());
		assertTrue("a refresh keeps the last answer on the card until the new one: " + shown,
			shown.subList(before, shown.size()).stream().noneMatch(c -> c == NONE));
	}

	@Test
	public void aRefreshShowsAWebsiteAssignmentAndAFailedRefreshKeepsTheLastAnswer() throws Exception
	{
		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-inactive.json")));
		connect();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		awaitShown(c -> c != NONE && CharacterDetection.INACTIVE.equals(c.outcome()));
		DetectedCharacter linked = api.detectedCharacter();
		assertTrue("an inactive Character still scopes its Portfolio", linked != null);

		h.server.script(DETECT, new Reply(422, "{\"detail\":\"no\",\"code\":\"unsupported_profile_type\"}"));
		int before = shown.size();
		detector.refresh();
		h.untilRequested(DETECT, 2);
		settleFor(Duration.ofMillis(300));
		assertEquals("a refused refresh leaves the card alone", before, shown.size());
		assertEquals("and keeps the Character scoped", linked, api.detectedCharacter());

		detector.refresh();
		h.untilRequested(DETECT, 3);
		awaitShown(c -> c != NONE && CharacterDetection.ASSIGNED.equals(c.outcome()));
		assertEquals("3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93", api.detectedCharacter().characterId());
	}

	@Test
	public void aRefreshWithoutAnObservationSendsNothing() throws Exception
	{
		connect();
		detector.refresh();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		awaitShown(c -> c != NONE);
		detector.logout();
		detector.refresh();
		settleFor(Duration.ofMillis(300));
		assertEquals(1, h.server.requests(DETECT).size());
		assertEquals(NONE, last());
	}

	@Test
	public void aLateRefreshAnswerForThePreviousCharacterIsDroppedAfterASwitch() throws Exception
	{
		connect();
		detector.observe(new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER));
		awaitShown(c -> c != NONE);

		CountDownLatch release = new CountDownLatch(1);
		Reply held = new Reply(200, fixture("character-detection-response.json"));
		held.hold = release;
		h.server.script(DETECT, held);
		detector.refresh();
		h.untilRequested(DETECT, 2);

		h.server.script(DETECT, new Reply(200, fixture("character-detection-response-confirmation.json")));
		detector.observe(new CharacterDetectionRequest(2002, "Alt", CharacterDetectionRequest.UNKNOWN));
		h.untilRequested(DETECT, 3);
		awaitShown(c -> c != NONE && CharacterDetection.CONFIRMATION_NEEDED.equals(c.outcome()));
		release.countDown();
		settleFor(Duration.ofMillis(300));
		assertEquals("the previous Character's answer never returns: " + shown,
			CharacterDetection.CONFIRMATION_NEEDED, last().outcome());
		assertNull("nor scopes Portfolio requests", api.detectedCharacter());
	}

	@Test
	public void theRequestNeverPrintsTheAccountHash()
	{
		CharacterDetectionRequest request = new CharacterDetectionRequest(HASH, "Zezima", CharacterDetectionRequest.MEMBER);
		assertFalse(request.toString().contains(String.valueOf(HASH)));
	}

	// --- helpers --------------------------------------------------------------

	/** Hold only the detector's callbacks while SessionHarness continues to drain session views. */
	private SessionHarness.QueueExecutor separateDetectionUi()
	{
		SessionHarness.QueueExecutor detectionUi = new SessionHarness.QueueExecutor();
		detector = new CharacterDetector(api, h.session, detectionUi, h.scheduler, () -> 0,
			new CharacterDetector.Listener()
			{
				@Override
				public void onUnavailable()
				{
					unavailable++;
				}

				@Override
				public void onDetection(CharacterDetection detection, String checkedBinding, long revision)
				{
					shown.add(detection == null ? NONE : detection);
				}
			});
		return detectionUi;
	}

	private void connect() throws Exception
	{
		h.connectAndApprove(Phase.CONNECTED);
		views();
	}

	/** Hands every Sidebar view since the last call to the detector, as the plugin's onSessionView does. */
	private void views()
	{
		while (fed < h.views.size())
		{
			fed++;
			detector.sessionChanged();
		}
	}

	private CharacterDetection last()
	{
		return shown.get(shown.size() - 1);
	}

	private void awaitShown(java.util.function.Predicate<CharacterDetection> done) throws InterruptedException
	{
		await(() -> !shown.isEmpty() && done.test(last()), "the card never got " + shown);
	}

	private void await(BooleanSupplier done, String failure) throws InterruptedException
	{
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		h.settle();
		while (!done.getAsBoolean())
		{
			if (System.nanoTime() > giveUp)
			{
				throw new AssertionError(failure);
			}
			h.work.runNext(Duration.ofMillis(10));
			h.ui.runNext(Duration.ofMillis(10));
			h.settle();
		}
	}

	/** Lets late replies land: runs hops for {@code duration}. */
	private void settleFor(Duration duration) throws InterruptedException
	{
		long until = System.nanoTime() + duration.toNanos();
		while (System.nanoTime() < until)
		{
			h.work.runNext(Duration.ofMillis(10));
			h.ui.runNext(Duration.ofMillis(10));
			h.settle();
		}
	}

	private static String fixture(String name) throws IOException
	{
		try (InputStream in = CharacterDetectorTest.class.getResourceAsStream("/contract/" + name))
		{
			return new String(in.readAllBytes(), StandardCharsets.UTF_8);
		}
	}
}
