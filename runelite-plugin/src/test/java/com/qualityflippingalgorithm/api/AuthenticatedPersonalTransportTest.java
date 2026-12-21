package com.qualityflippingalgorithm.api;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import com.google.gson.Gson;
import com.google.gson.JsonElement;
import com.google.gson.JsonNull;
import com.google.gson.JsonParser;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Set;
import java.util.concurrent.ConcurrentLinkedQueue;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import okhttp3.OkHttpClient;
import okhttp3.Cookie;
import okhttp3.CookieJar;
import okhttp3.HttpUrl;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

/**
 * The Plugin's authenticated recommendation, Quote and Decision transport,
 * against the shared fixtures in src/test/resources/contract. The shipped
 * Plugin calls only these methods, through a session, so what is pinned here
 * is the wire: the exact bodies and headers sent, the exact shape accepted, a fresh
 * Idempotency-Key per logical poll reused only to retry that same poll, and
 * what each refusal looks like to the caller.
 */
public class AuthenticatedPersonalTransportTest
{
	@Test
	public void personalAndPublicTaxReadsIgnoreAnInjectedCookieJar() throws Exception
	{
		Cookie cookie = new Cookie.Builder().name("session").value("browser-secret")
			.hostOnlyDomain("127.0.0.1").path("/").build();
		OkHttpClient withCookies = httpClient.newBuilder().cookieJar(new CookieJar()
		{
			@Override
			public void saveFromResponse(HttpUrl url, List<Cookie> cookies)
			{
			}

			@Override
			public List<Cookie> loadForRequest(HttpUrl url)
			{
				return Collections.singletonList(cookie);
			}
		}).build();
		FlipApiClient client = new FlipApiClient(withCookies, new Gson());
		client.setDetectedCharacter(CHARACTER);
		reply(200, "{}");
		reply(200, "{}");
		CountDownLatch done = new CountDownLatch(2);
		client.fetchTaxConfig(credential.url("/"), new FlipApiClient.TaxConfigCallback()
		{
			@Override public void onSuccess(TaxConfig value) { done.countDown(); }
			@Override public void onFailure(IOException error) { done.countDown(); }
		});
		client.fetchFlips(credential, new FlipApiClient.FlipStatsCallback()
		{
			@Override public void onSuccess(FlipStats value) { done.countDown(); }
			@Override public void onFailure(IOException error) { done.countDown(); }
		});
		assertTrue(done.await(10, TimeUnit.SECONDS));
		assertEquals(2, seen.size());
		for (Seen request : seen)
		{
			assertNull("personal transport must discard injected cookies", request.cookie);
		}
	}
	private static final DetectedCharacter CHARACTER =
		new DetectedCharacter("3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93", "account:1");
	private static final String SCOPE = "/api/characters/" + CHARACTER.characterId();
	private static final String FIXED_DECISION_ID = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";

	/** One scripted server answer. */
	private static final class Reply
	{
		final int status;
		final String body;
		final String retryAfter;

		Reply(int status, String body, String retryAfter)
		{
			this.status = status;
			this.body = body;
			this.retryAfter = retryAfter;
		}
	}

	/** One request as the server saw it. */
	private static final class Seen
	{
		String method;
		String uri;
		String body;
		String authorization;
		String idempotencyKey;
		String contentType;
		String cookie;
	}

	private final ConcurrentLinkedQueue<Reply> replies = new ConcurrentLinkedQueue<>();
	private final AtomicReference<Reply> lastReply = new AtomicReference<>();
	private final List<Seen> seen = new CopyOnWriteArrayList<>();
	private HttpServer server;
	private OkHttpClient httpClient;
	private FlipApiClient apiClient;
	private PluginCredential credential;

	@Before
	public void setUp() throws IOException
	{
		server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
		server.createContext("/", exchange -> {
			Seen request = new Seen();
			request.method = exchange.getRequestMethod();
			request.uri = exchange.getRequestURI().toString();
			request.body = new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
			request.authorization = exchange.getRequestHeaders().getFirst("Authorization");
			request.idempotencyKey = exchange.getRequestHeaders().getFirst("Idempotency-Key");
			request.contentType = exchange.getRequestHeaders().getFirst("Content-Type");
			request.cookie = exchange.getRequestHeaders().getFirst("Cookie");
			seen.add(request);
			Reply reply = replies.poll();
			if (reply == null)
			{
				reply = lastReply.get();
			}
			lastReply.set(reply);
			byte[] body = reply.body.getBytes(StandardCharsets.UTF_8);
			exchange.getResponseHeaders().set("Content-Type", "application/json");
			if (reply.retryAfter != null)
			{
				exchange.getResponseHeaders().set("Retry-After", reply.retryAfter);
			}
			exchange.sendResponseHeaders(reply.status, body.length);
			exchange.getResponseBody().write(body);
			exchange.close();
		});
		server.start();
		httpClient = new OkHttpClient();
		apiClient = new FlipApiClient(httpClient, new Gson());
		apiClient.setDetectedCharacter(CHARACTER);
		credential = new PluginCredential("http://127.0.0.1:" + server.getAddress().getPort(), "secret-token", "device-1");
	}

	@After
	public void tearDown()
	{
		server.stop(0);
		httpClient.dispatcher().executorService().shutdownNow();
		httpClient.connectionPool().evictAll();
	}

	private void reply(int status, String body)
	{
		replies.add(new Reply(status, body, null));
	}

	private void reply(int status, String body, String retryAfter)
	{
		replies.add(new Reply(status, body, retryAfter));
	}

	private static String fixture(String name) throws IOException
	{
		try (java.io.InputStream in = AuthenticatedPersonalTransportTest.class.getResourceAsStream("/contract/" + name))
		{
			assertNotNull("missing contract fixture " + name, in);
			return new String(in.readAllBytes(), StandardCharsets.UTF_8);
		}
	}

	private static void assertSameJson(String expected, String actual)
	{
		assertEquals(new JsonParser().parse(expected), new JsonParser().parse(actual));
	}

	private static RecommendationRequest fixtureRequest()
	{
		return new RecommendationRequest(1_000_000, 3, Set.of(561), List.of(new ActiveOffer(2, 554, true)), 240);
	}

	// -- Recommendations ---------------------------------------------------------

	@Test
	public void recommendationsPostTheStrictBodyWithBearerAndIdempotencyKey() throws Exception
	{
		reply(200, fixture("recommendation-response.json"));
		RecommendationPoll poll = new RecommendationPoll(fixtureRequest());

		Outcome<RecommendationSet> outcome = recommend(poll);

		assertNull(outcome.failure);
		Seen request = seen.get(0);
		assertEquals("POST", request.method);
		assertEquals(SCOPE + "/recommendations", request.uri);
		assertEquals("Bearer secret-token", request.authorization);
		assertEquals(poll.idempotencyKey(), request.idempotencyKey);
		assertTrue(request.contentType.startsWith("application/json"));
		assertNull("a bearer request carries no cookie", request.cookie);
		assertSameJson(fixture("recommendation-request.json"), request.body);
	}

	@Test
	public void recommendationsAcceptTheSharedResponseFixture() throws Exception
	{
		reply(200, fixture("recommendation-response.json"));

		RecommendationSet set = recommend(new RecommendationPoll(fixtureRequest())).success;

		assertEquals(42, set.getRecommendationId());
		assertEquals(1_787_273_002_000L, set.getScoreGeneratedAtMs());
		assertEquals(1_787_273_010_123L, set.getRequestedAtMs());
		assertEquals(240, set.getHorizonMinutes());
		assertEquals(904_000, set.getRemainingGold());
		assertEquals(1, set.getRemainingSlots());
		assertEquals(4, set.getOpenOffers());
		assertEquals(2, set.getItems().size());
		ShortlistItem water = set.getItems().get(0);
		assertEquals(555, water.getItemId());
		assertEquals("Water rune", water.getName());
		assertEquals(12_000, water.getQty());
		assertEquals(2.5, water.getNetUnit(), 0);
		assertEquals(Integer.valueOf(20_000), water.getFullQty());
		assertEquals(Long.valueOf(4), water.getLastBuyPrice());
		ShortlistItem earth = set.getItems().get(1);
		assertEquals(3_000_000_000L, earth.getRemainingBuyLimit());
		assertNull(earth.getInstaBuy());
		assertNull(earth.getLastSellPrice());
	}

	@Test
	public void optionalMembersAreOmittedNotSentEmptyOrNull() throws Exception
	{
		reply(200, fixture("recommendation-response.json"));

		recommend(new RecommendationPoll(new RecommendationRequest(5, 0, Collections.emptySet(), Collections.emptyList(), null)));

		assertSameJson("{\"gold\":5,\"slots\":0,\"membership\":\"member\",\"f2p_world\":false,\"active_offers\":[]}", seen.get(0).body);
	}

	@Test
	public void exclusionsAreSentAsSortedDistinctSets() throws Exception
	{
		reply(200, fixture("recommendation-response.json"));
		List<Integer> unordered = new ArrayList<>(List.of(30, 10, 20, 10));

		recommend(new RecommendationPoll(new RecommendationRequest(5, 8, unordered, List.of(new ActiveOffer(7, 7, false), new ActiveOffer(3, 3, true)), 60)));

		assertSameJson("{\"gold\":5,\"slots\":8,\"membership\":\"member\",\"f2p_world\":false,\"skip\":[10,20,30],\"active_offers\":[{\"slot\":3,\"item_id\":3,\"is_buy\":true},{\"slot\":7,\"item_id\":7,\"is_buy\":false}],\"horizon_minutes\":60}",
			seen.get(0).body);
	}

	@Test
	public void requestBoundsAreEnforcedBeforeAnythingIsSent()
	{
		for (Runnable invalid : new Runnable[] {
			() -> new RecommendationRequest(-1, 1, null, null, null),
			() -> new RecommendationRequest(RecommendationRequest.MAX_GOLD + 1, 1, null, null, null),
			() -> new RecommendationRequest(1, -1, null, null, null),
			() -> new RecommendationRequest(1, 9, null, null, null),
			() -> new RecommendationRequest(1, 1, List.of(0), null, null),
			() -> new RecommendationRequest(1, 1, null, null, 0),
			() -> new RecommendationPoll("not-a-uuid", fixtureRequest()),
		})
		{
			try
			{
				invalid.run();
				fail("accepted an input the server answers 422");
			}
			catch (IllegalArgumentException expected)
			{
				// refused locally
			}
		}
		assertTrue(seen.isEmpty());
	}

	@Test
	public void everyLogicalPollGetsAFreshKeyAndOnlyATransportRetryReusesIt() throws Exception
	{
		RecommendationPoll first = new RecommendationPoll(fixtureRequest());
		RecommendationPoll second = new RecommendationPoll(fixtureRequest());
		assertNotEquals("the same inputs polled again is a new logical poll", first.idempotencyKey(), second.idempotencyKey());

		// The first attempt of `first` is answered 503 and then 500 (nothing
		// saved) and the third succeeds: every retry is the SAME poll.
		reply(503, fixture("error-response.json"));
		reply(500, fixture("error-response.json"));
		reply(200, fixture("recommendation-response.json"));
		assertNotNull(recommend(first).failure);
		assertNotNull(recommend(first).failure);
		assertNull(recommend(first).failure);
		// A later poll is new.
		assertNull(recommend(second).failure);

		assertEquals(4, seen.size());
		for (int i = 0; i < 3; i++)
		{
			assertEquals(first.idempotencyKey(), seen.get(i).idempotencyKey);
			assertSameJson(seen.get(0).body, seen.get(i).body);
		}
		assertEquals(second.idempotencyKey(), seen.get(3).idempotencyKey);
	}

	@Test
	public void aStoredKeyResumesThePollItNamed() throws Exception
	{
		reply(200, fixture("recommendation-response.json"));
		String stored = "0b7d1b1e-3a4c-4d6a-8f21-9e2b5c6d7e8f";

		recommend(new RecommendationPoll(stored, fixtureRequest()));

		assertEquals(stored, seen.get(0).idempotencyKey);
	}

	@Test
	public void recommendationRefusalsAreClassifiedWithTheirCodeAndNeverSucceed() throws Exception
	{
		Object[][] cases = {
			{401, TransportException.Kind.AUTHENTICATION},
			{403, TransportException.Kind.SCOPE},
			{409, TransportException.Kind.CONFLICT},
			{413, TransportException.Kind.REQUEST_REFUSED},
			{422, TransportException.Kind.REQUEST_REFUSED},
			{429, TransportException.Kind.RATE_LIMITED},
			{500, TransportException.Kind.SERVER},
			{503, TransportException.Kind.UNAVAILABLE},
		};
		for (Object[] c : cases)
		{
			int code = (Integer) c[0];
			// Even a body that is a valid Recommendation must not count on a refusal.
			reply(code, fixture("recommendation-response.json"), code == 429 ? "7" : null);

			Outcome<RecommendationSet> outcome = recommend(new RecommendationPoll(fixtureRequest()));

			assertNull("status " + code, outcome.success);
			TransportException failure = (TransportException) outcome.failure;
			assertEquals("status " + code, c[1], failure.kind());
			assertEquals(code, failure.status());
			assertEquals(code == 429 ? 7 : -1, failure.retryAfterSeconds());
		}
	}

	@Test
	public void theServersErrorCodeIsKeptButNeverItsMessage() throws Exception
	{
		reply(409, fixture("error-response.json"));
		TransportException conflict = (TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure;
		assertEquals("idempotency_key_reused", conflict.code());
		assertFalse(conflict.getMessage().contains("Idempotency-Key"));

		reply(403, "{\"detail\":\"scope\",\"code\":\"insufficient_scope\"}");
		TransportException scope = (TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure;
		assertEquals(TransportException.Kind.SCOPE, scope.kind());
		assertEquals("insufficient_scope", scope.code());

		reply(503, "<html>bad gateway</html>");
		assertNull(((TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure).code());
		reply(503, "{\"detail\":\"x\",\"code\":\"Not A Token!\"}");
		assertNull(((TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure).code());
	}

	@Test
	public void anInactiveRefusalCarriesTheCharactersAccessAndOnlyAWholeOneCounts() throws Exception
	{
		reply(403, fixture("character-inactive-response.json"));
		TransportException inactive = (TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure;
		assertEquals(TransportException.Kind.CHARACTER_INACTIVE, inactive.kind());
		CharacterAccess access = inactive.character().currentAccess();
		assertEquals("5c7e1a9d-3f2b-4d8e-b6a0-9e4c2f7d1b35", access.characterId());
		assertTrue(access.inactive());
		assertEquals(CharacterAccess.NO_CAPACITY, access.reason());
		assertEquals(CharacterAccess.PAYMENT_PENDING, access.notice());
		assertEquals(3, access.slotCapacity());

		reply(403, fixture("character-inactive-response.json"));
		assertEquals("a Quote refusal reads the same", TransportException.Kind.CHARACTER_INACTIVE,
			((TransportException) quote(555, 240, 1_000_000, 3).failure).kind());

		// Without a whole inactive Character the refusal says nothing about access.
		reply(403, "{\"detail\":\"x\",\"code\":\"character_inactive\"}");
		assertEquals(TransportException.Kind.SCOPE,
			((TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure).kind());
		reply(403, fixture("character-inactive-response.json").replace("\"state\": \"inactive\"", "\"state\": \"paid\""));
		assertEquals(TransportException.Kind.SCOPE,
			((TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure).kind());
	}

	@Test
	public void aBillingContextIsAnEmptyPostForTheCharacterAndOnlyABillingPathIsAccepted() throws Exception
	{
		String character = "5c7e1a9d-3f2b-4d8e-b6a0-9e4c2f7d1b35";
		reply(200, fixture("billing-context-response.json"));
		Outcome<String> opened = billingContext(character);
		assertEquals("/billing?purchase_context=6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44", opened.success);
		Seen sent = seen.get(seen.size() - 1);
		assertEquals("POST", sent.method);
		assertEquals("/api/characters/" + character + "/billing-contexts", sent.uri);
		assertEquals("", sent.body);
		assertTrue(sent.authorization.startsWith("Bearer "));

		for (String path : new String[] {"https://elsewhere.example/billing?x=1", "//elsewhere.example/billing", "/account"})
		{
			reply(200, "{\"character_id\":\"" + character + "\",\"website_path\":\"" + path + "\"}");
			assertEquals(path, TransportException.Kind.MALFORMED_RESPONSE,
				((TransportException) billingContext(character).failure).kind());
		}
		reply(200, fixture("billing-context-response.json"));
		assertEquals("an answer for another Character is malformed", TransportException.Kind.MALFORMED_RESPONSE,
			((TransportException) billingContext(CHARACTER.characterId()).failure).kind());
	}

	@Test
	public void recommendationResponsesOffTheContractAreMalformedNotZero() throws Exception
	{
		JsonElement good = new JsonParser().parse(fixture("recommendation-response.json"));
		List<String> invalid = new ArrayList<>();
		for (String member : new String[] {"user_id", "recommendation_id", "score_generated_at_ms", "requested_at_ms",
			"horizon_minutes", "items", "remaining_gold", "remaining_slots", "open_offers"})
		{
			com.google.gson.JsonObject copy = good.getAsJsonObject().deepCopy();
			copy.remove(member);
			invalid.add(copy.toString());
		}
		com.google.gson.JsonObject otherHorizon = good.getAsJsonObject().deepCopy();
		otherHorizon.addProperty("horizon_minutes", 480);
		invalid.add(otherHorizon.toString());
		com.google.gson.JsonObject tooManySlots = good.getAsJsonObject().deepCopy();
		tooManySlots.addProperty("remaining_slots", 9);
		invalid.add(tooManySlots.toString());
		com.google.gson.JsonObject nonStringUserID = good.getAsJsonObject().deepCopy();
		nonStringUserID.addProperty("user_id", 42);
		invalid.add(nonStringUserID.toString());
		com.google.gson.JsonObject nonArrayItems = good.getAsJsonObject().deepCopy();
		nonArrayItems.addProperty("items", "not an array");
		invalid.add(nonArrayItems.toString());
		for (String member : new String[] {"recommendation_id", "score_generated_at_ms", "requested_at_ms",
			"horizon_minutes", "remaining_gold", "remaining_slots", "open_offers"})
		{
			com.google.gson.JsonObject copy = good.getAsJsonObject().deepCopy();
			copy.addProperty(member, "not a number");
			invalid.add(copy.toString());
		}
		// The retired GET contract's shape: run_id and seconds-based generated_at.
		invalid.add("{\"run_id\":1,\"generated_at\":1787273002.5,\"items\":[],\"remaining_gold\":1,"
			+ "\"remaining_slots\":1,\"open_offers\":0}");
		invalid.add("{not json");
		invalid.add("null");

		for (String body : invalid)
		{
			reply(200, body);
			Outcome<RecommendationSet> outcome = recommend(new RecommendationPoll(fixtureRequest()));
			assertNull("accepted " + body, outcome.success);
			assertEquals(body, TransportException.Kind.MALFORMED_RESPONSE, ((TransportException) outcome.failure).kind());
		}
	}

	@Test
	public void recommendationItemsRequireEveryTypedMember() throws Exception
	{
		com.google.gson.JsonObject missingBuy = new JsonParser().parse(fixture("recommendation-response.json"))
			.getAsJsonObject().deepCopy();
		missingBuy.getAsJsonArray("items").get(0).getAsJsonObject().remove("buy");
		reply(200, missingBuy.toString());
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE,
			((TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure).kind());

		com.google.gson.JsonObject stringQuantity = new JsonParser().parse(fixture("recommendation-response.json"))
			.getAsJsonObject().deepCopy();
		stringQuantity.getAsJsonArray("items").get(0).getAsJsonObject().addProperty("qty", "12000");
		reply(200, stringQuantity.toString());
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE,
			((TransportException) recommend(new RecommendationPoll(fixtureRequest())).failure).kind());
	}

	@Test
	public void recommendationItemRejectsNullFullQuantity() throws Exception
	{
		com.google.gson.JsonObject response = new JsonParser().parse(fixture("recommendation-response.json"))
			.getAsJsonObject().deepCopy();
		response.getAsJsonArray("items").get(0).getAsJsonObject().add("full_qty", JsonNull.INSTANCE);
		reply(200, response.toString());

		Outcome<RecommendationSet> outcome = recommend(new RecommendationPoll(fixtureRequest()));
		assertNull(outcome.success);
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE, ((TransportException) outcome.failure).kind());
	}

	// -- Quote -------------------------------------------------------------------

	@Test
	public void quoteIsABareGetWithHorizonGoldAndSlotsAndAcceptsTheFixtures() throws Exception
	{
		reply(200, fixture("quote-response.json"));

		PersonalQuote quote = quote(555, 240, 1_000_000, 3).success;

		Seen request = seen.get(0);
		assertEquals("GET", request.method);
		assertEquals(SCOPE + "/quote/555?horizon=240&gold=1000000&slots=3&active_offers=%5B%5D&membership=member&f2p_world=false", request.uri);
		assertEquals("Bearer secret-token", request.authorization);
		assertNull(request.idempotencyKey);
		assertEquals("", request.body);
		assertTrue(quote.hasQuote());
		assertTrue(quote.isLiveCapped());
		assertEquals(Integer.valueOf(20_000), quote.getFullQty());
		assertNull(quote.getRejected());
		assertEquals(1_000_000, quote.getRemainingGold());
		assertEquals(12_000, quote.getRemainingBuyLimit());

		reply(200, fixture("quote-response-no-plan.json"));
		PersonalQuote none = quote(11212, 240, 1_000_000, 3).success;
		assertFalse(none.hasQuote());
		assertNull(none.getFullQty());
		assertFalse(none.isLiveCapped());
		assertEquals("history too sparse", none.getRejected());
		assertFalse(none.isExhausted());
		assertNull(none.sellGuidance());

		reply(200, fixture("quote-response-exhausted.json"));
		PersonalQuote exhausted = quote(555, 240, 1_000_000, 3).success;
		assertTrue(exhausted.isExhausted());
		assertFalse("an exhausted Quote is no buy plan", exhausted.hasQuote());
		assertEquals(Integer.valueOf(7), exhausted.getSell());
		assertEquals(12_000, exhausted.sellGuidance().units());

		reply(200, fixture("quote-response-capped-zero.json"));
		PersonalQuote cappedToZero = quote(555, 240, 1_000_000, 3).success;
		assertTrue("a zero-quantity proposal is still a plan", cappedToZero.hasQuote());
		assertTrue(cappedToZero.isLiveCapped());
		assertEquals(Integer.valueOf(0), cappedToZero.getQty());
		assertEquals(Integer.valueOf(20_000), cappedToZero.getFullQty());

		reply(200, fixture("quote-response-full.json"));
		PersonalQuote full = quote(557, 240, 1_000_000, 3).success;
		assertTrue(full.hasQuote());
		assertFalse(full.isLiveCapped());
		assertEquals(full.getFullQty(), full.getQty());
	}

	@Test
	public void exhaustedRecommendationsCarrySellGuidanceAndNoSuggestions() throws Exception
	{
		reply(200, fixture("recommendation-response-exhausted.json"));

		RecommendationSet set = recommend(new RecommendationPoll(fixtureRequest())).success;

		assertTrue(set.isExhausted());
		assertTrue(set.getItems().isEmpty());
		assertEquals(2, set.sellGuidance().size());
		SellGuidance water = set.sellGuidance().get(0);
		assertEquals(555, water.itemId());
		assertEquals(12_000, water.units());
		assertEquals(Integer.valueOf(7), water.sell());
		SellGuidance nature = set.sellGuidance().get(1);
		assertEquals(1, nature.activeBuyOffers());
		assertNull(nature.sell());
		assertEquals(Long.valueOf(1_787_359_402_000L), set.allowance().windowEndMs());
	}

	@Test
	public void quoteRequiresEveryQueryMemberBeforeItSendsAnything() throws Exception
	{
		for (int[] bad : new int[][] {{0, 240, 1, 1}, {555, 0, 1, 1}, {555, 240, -1, 1}, {555, 240, 1, -1}, {555, 240, 1, 9}})
		{
			try
			{
				apiClient.fetchQuote(credential, bad[0], bad[1], bad[2], bad[3], Collections.emptyList(), new FlipApiClient.PersonalQuoteCallback()
				{
					@Override
					public void onSuccess(PersonalQuote quote)
					{
					}

					@Override
					public void onFailure(IOException e)
					{
					}
				});
				fail("sent a quote the server answers 422");
			}
			catch (IllegalArgumentException expected)
			{
				// refused locally
			}
		}
		assertTrue(seen.isEmpty());
	}

	@Test
	public void quoteRefusalsAreClassified() throws Exception
	{
		Object[][] cases = {
			{403, TransportException.Kind.SCOPE},
			{404, TransportException.Kind.NOT_FOUND},
			{422, TransportException.Kind.REQUEST_REFUSED},
			{429, TransportException.Kind.RATE_LIMITED},
			{503, TransportException.Kind.UNAVAILABLE},
		};
		for (Object[] c : cases)
		{
			reply((Integer) c[0], fixture("quote-response.json"), c[0].equals(429) ? "3" : null);
			Outcome<PersonalQuote> outcome = quote(555, 240, 1_000_000, 3);
			assertNull(outcome.success);
			assertEquals(c[1], ((TransportException) outcome.failure).kind());
		}
	}

	@Test
	public void quoteForAnotherItemOrAnIncompleteBodyIsMalformed() throws Exception
	{
		reply(200, fixture("quote-response.json"));
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE,
			((TransportException) quote(556, 240, 1, 1).failure).kind());

		com.google.gson.JsonObject withoutLiveCapped = new JsonParser().parse(fixture("quote-response.json")).getAsJsonObject();
		withoutLiveCapped.remove("live_capped");
		reply(200, withoutLiveCapped.toString());
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE,
			((TransportException) quote(555, 240, 1, 1).failure).kind());

		for (String fixture : new String[] {"quote-response.json", "quote-response-no-plan.json"})
		{
			com.google.gson.JsonObject withoutBuy = new JsonParser().parse(fixture(fixture)).getAsJsonObject().deepCopy();
			withoutBuy.remove("buy");
			reply(200, withoutBuy.toString());
			assertEquals("accepted a Quote with omitted buy from " + fixture, TransportException.Kind.MALFORMED_RESPONSE,
				((TransportException) quote(fixture.equals("quote-response.json") ? 555 : 11212, 240, 1, 1).failure).kind());
		}

		com.google.gson.JsonObject stringLiveCapped = new JsonParser().parse(fixture("quote-response.json"))
			.getAsJsonObject().deepCopy();
		stringLiveCapped.addProperty("live_capped", "true");
		reply(200, stringLiveCapped.toString());
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE,
			((TransportException) quote(555, 240, 1, 1).failure).kind());

		// A quote without the authenticated members is not accepted.
		reply(200, "{\"character_id\":\"" + CHARACTER.characterId() + "\",\"item_id\":555,\"name\":\"Water rune\",\"buy\":4,\"remaining_buy_limit\":1}");
		assertEquals(TransportException.Kind.MALFORMED_RESPONSE,
			((TransportException) quote(555, 240, 1, 1).failure).kind());
	}

	@Test
	public void quoteRejectsMixedPlanFields() throws Exception
	{
		for (String member : new String[] {"buy", "sell", "qty", "net_unit", "e_profit", "score", "full_qty"})
		{
			assertMalformed("a plan with null " + member, 555, "quote-response.json", q -> q.add(member, JsonNull.INSTANCE));
		}
		String guidance = "{\"item_id\":555,\"name\":\"Water rune\",\"units\":12000,\"active_buy_offers\":0,\"sell\":7}";
		assertMalformed("buy without a proposal", 11212, "quote-response-no-plan.json", q -> q.addProperty("buy", 4));
		assertMalformed("full_qty without a proposal", 11212, "quote-response-no-plan.json", q -> q.addProperty("full_qty", 20_000));
		assertMalformed("live_capped without a proposal", 11212, "quote-response-no-plan.json", q -> q.addProperty("live_capped", true));
		assertMalformed("sell guidance without a proposal", 11212, "quote-response-no-plan.json",
			q -> q.add("sell_guidance", new JsonParser().parse(guidance)));
		assertMalformed("a capped proposal not live_capped", 555, "quote-response.json", q -> q.addProperty("live_capped", false));
		assertMalformed("a proposal with sell guidance", 555, "quote-response.json",
			q -> q.add("sell_guidance", new JsonParser().parse(guidance)));
		assertMalformed("a full proposal live_capped", 557, "quote-response-full.json", q -> q.addProperty("live_capped", true));
		assertMalformed("qty above full_qty", 557, "quote-response-full.json", q -> q.addProperty("qty", 9_000));
		assertMalformed("a negative qty", 555, "quote-response-capped-zero.json", q -> q.addProperty("qty", -1));
		assertMalformed("zero qty with a profit", 555, "quote-response-capped-zero.json", q -> q.addProperty("e_profit", 1.5));
		assertMalformed("zero qty with a score", 555, "quote-response-capped-zero.json", q -> q.addProperty("score", 2.5));
		assertMalformed("sell-only with a buy price", 555, "quote-response-exhausted.json", q -> q.addProperty("buy", 4));
		assertMalformed("sell-only with a quantity", 555, "quote-response-exhausted.json", q -> q.addProperty("qty", 0));
		assertMalformed("sell-only live_capped", 555, "quote-response-exhausted.json", q -> q.addProperty("live_capped", true));
		assertMalformed("sell-only with a rejection", 555, "quote-response-exhausted.json", q -> q.addProperty("rejected", "history too sparse"));
		assertMalformed("sell-only with insta_buy", 555, "quote-response-exhausted.json", q -> q.addProperty("insta_buy", 6));
		assertMalformed("sell-only with a capacity reason", 555, "quote-response-exhausted.json",
			q -> q.add("capacity_reasons", new JsonParser().parse("[\"slots\"]")));
		assertMalformed("sell-only with a buy limit", 555, "quote-response-exhausted.json", q -> q.addProperty("remaining_buy_limit", 12_000));
		assertMalformed("sell-only priced without guidance", 555, "quote-response-exhausted.json", q -> q.add("sell_guidance", JsonNull.INSTANCE));
		assertMalformed("sell-only guidance at another price", 555, "quote-response-exhausted.json", q -> q.addProperty("sell", 8));
	}

	@Test
	public void quoteKeepsPricedButRejectedProposalsAndUnpricedSellOnlyQuotes() throws Exception
	{
		com.google.gson.JsonObject rejected = new JsonParser().parse(fixture("quote-response-full.json")).getAsJsonObject();
		rejected.addProperty("rejected", "spread too thin");
		reply(200, rejected.toString());
		PersonalQuote priced = quote(557, 240, 1_000_000, 3).success;
		assertTrue(priced.hasQuote());
		assertEquals("spread too thin", priced.getRejected());

		com.google.gson.JsonObject nothingToSell = new JsonParser().parse(fixture("quote-response-exhausted.json")).getAsJsonObject();
		nothingToSell.add("sell", JsonNull.INSTANCE);
		nothingToSell.add("insta_sell", JsonNull.INSTANCE);
		nothingToSell.add("sell_guidance", JsonNull.INSTANCE);
		reply(200, nothingToSell.toString());
		PersonalQuote unpriced = quote(555, 240, 1_000_000, 3).success;
		assertTrue(unpriced.isExhausted());
		assertNull(unpriced.getSell());
		assertNull(unpriced.sellGuidance());
	}

	private void assertMalformed(String what, int itemId, String fixture,
		java.util.function.Consumer<com.google.gson.JsonObject> edit) throws Exception
	{
		com.google.gson.JsonObject mixed = new JsonParser().parse(fixture(fixture)).getAsJsonObject();
		edit.accept(mixed);
		reply(200, mixed.toString());
		Outcome<PersonalQuote> outcome = quote(itemId, 240, 1_000_000, 3);
		assertNull("accepted " + what, outcome.success);
		assertEquals(what, TransportException.Kind.MALFORMED_RESPONSE, ((TransportException) outcome.failure).kind());
	}

	// -- Decisions ---------------------------------------------------------------

	@Test
	public void decisionPostsTheStrictBodyWithItsRequiredIdentifiers() throws Exception
	{
		reply(200, fixture("decision-response.json"));

		Outcome<DecisionAck> outcome = decide(fixtureDecision());

		assertNull(outcome.failure);
		assertTrue(outcome.success.isRecorded());
		Seen request = seen.get(0);
		assertEquals("POST", request.method);
		assertEquals(SCOPE + "/decisions", request.uri);
		assertEquals("Bearer secret-token", request.authorization);
		assertNull("only recommendations are keyed by header", request.idempotencyKey);
		assertSameJson(fixture("decision-request.json"), request.body);
	}

	@Test
	public void aDecisionRetryRepeatsItsIdAndANewChoiceGetsANewOne() throws Exception
	{
		DecisionSubmission first = new DecisionSubmission(42, 555, DecisionSubmission.ACCEPT, 4, 7, 12_000, 2.5);
		DecisionSubmission second = new DecisionSubmission(42, 555, DecisionSubmission.ACCEPT, 4, 7, 12_000, 2.5);
		assertNotEquals(first.decisionId(), second.decisionId());

		reply(429, fixture("error-response.json"), "1");
		reply(200, "{\"character_id\":\"" + CHARACTER.characterId() + "\",\"recorded\":true}");
		reply(200, "{\"character_id\":\"" + CHARACTER.characterId() + "\",\"recorded\":false}");
		assertNotNull(decide(first).failure);
		assertTrue(decide(first).success.isRecorded());
		assertFalse("an identical retry is acknowledged as already recorded", decide(first).success.isRecorded());

		for (Seen request : seen)
		{
			assertEquals(first.decisionId(), new JsonParser().parse(request.body).getAsJsonObject().get("decision_id").getAsString());
		}
	}

	@Test
	public void decisionBodyNamesNeitherAnOwnerNorALegacyRunId() throws Exception
	{
		reply(200, fixture("decision-response.json"));
		decide(fixtureDecision());

		Set<String> members = new JsonParser().parse(seen.get(0).body).getAsJsonObject().keySet();
		assertEquals(Set.of("decision_id", "recommendation_id", "item_id", "action", "buy", "sell", "qty", "net_unit"), members);
	}

	@Test
	public void decisionRefusalsAreClassified() throws Exception
	{
		Object[][] cases = {
			{403, TransportException.Kind.SCOPE},
			{404, TransportException.Kind.NOT_FOUND},
			{409, TransportException.Kind.CONFLICT},
			{422, TransportException.Kind.REQUEST_REFUSED},
			{429, TransportException.Kind.RATE_LIMITED},
			{500, TransportException.Kind.SERVER},
		};
		for (Object[] c : cases)
		{
			reply((Integer) c[0], fixture("decision-response.json"), c[0].equals(429) ? "2" : null);
			Outcome<DecisionAck> outcome = decide(fixtureDecision());
			assertNull("a refusal is never a recorded Decision", outcome.success);
			assertEquals(c[1], ((TransportException) outcome.failure).kind());
		}
	}

	@Test
	public void decisionAcknowledgementMustCarryRecorded() throws Exception
	{
		for (String recorded : new String[] {"", ",\"recorded\":\"true\"", ",\"recorded\":1", ",\"recorded\":null"})
		{
			String body = "{\"character_id\":\"" + CHARACTER.characterId() + "\"" + recorded + "}";
			reply(200, body);
			assertEquals("accepted " + body, TransportException.Kind.MALFORMED_RESPONSE,
				((TransportException) decide(fixtureDecision()).failure).kind());
		}
	}

	@Test
	public void decisionInputsAreValidatedLocally()
	{
		for (Runnable invalid : new Runnable[] {
			() -> new DecisionSubmission("", 42, 555, "accept", 4, 7, 1, 1),
			() -> new DecisionSubmission(0, 555, "accept", 4, 7, 1, 1),
			() -> new DecisionSubmission(42, 0, "accept", 4, 7, 1, 1),
			() -> new DecisionSubmission(42, 555, "buy", 4, 7, 1, 1),
			() -> new DecisionSubmission(42, 555, "accept", 4, 7, -1, 1),
			() -> new DecisionSubmission(42, 555, "accept", 4, 7, 1, Double.NaN),
		})
		{
			try
			{
				invalid.run();
				fail("accepted a Decision the server answers 422");
			}
			catch (IllegalArgumentException expected)
			{
				// refused locally
			}
		}
	}

	private static DecisionSubmission fixtureDecision()
	{
		return new DecisionSubmission(FIXED_DECISION_ID, 42, 555, DecisionSubmission.ACCEPT, 4, 7, 12_000, 2.5);
	}

	// -- plumbing ----------------------------------------------------------------

	private static final class Outcome<T>
	{
		T success;
		IOException failure;
	}

	private Outcome<RecommendationSet> recommend(RecommendationPoll poll) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Outcome<RecommendationSet> outcome = new Outcome<>();
		apiClient.fetchRecommendations(credential, poll, new FlipApiClient.RecommendationSetCallback()
		{
			@Override
			public void onSuccess(RecommendationSet recommendations)
			{
				outcome.success = recommendations;
				done.countDown();
			}

			@Override
			public void onFailure(IOException e)
			{
				outcome.failure = e;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return outcome;
	}

	private Outcome<String> billingContext(String characterId) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Outcome<String> outcome = new Outcome<>();
		apiClient.openBillingContext(credential, characterId, new FlipApiClient.BillingContextCallback()
		{
			@Override
			public void onSuccess(String websitePath)
			{
				outcome.success = websitePath;
				done.countDown();
			}

			@Override
			public void onFailure(IOException e)
			{
				outcome.failure = e;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return outcome;
	}

	private Outcome<PersonalQuote> quote(int itemId, int horizon, long gold, int slots) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Outcome<PersonalQuote> outcome = new Outcome<>();
		apiClient.fetchQuote(credential, itemId, horizon, gold, slots, Collections.emptyList(), new FlipApiClient.PersonalQuoteCallback()
		{
			@Override
			public void onSuccess(PersonalQuote quote)
			{
				outcome.success = quote;
				done.countDown();
			}

			@Override
			public void onFailure(IOException e)
			{
				outcome.failure = e;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return outcome;
	}

	private Outcome<DecisionAck> decide(DecisionSubmission decision) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Outcome<DecisionAck> outcome = new Outcome<>();
		apiClient.postDecision(credential, decision, new FlipApiClient.DecisionAckCallback()
		{
			@Override
			public void onSuccess(DecisionAck ack)
			{
				outcome.success = ack;
				done.countDown();
			}

			@Override
			public void onFailure(IOException e)
			{
				outcome.failure = e;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return outcome;
	}
}
