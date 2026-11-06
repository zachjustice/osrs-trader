package com.flipcopilot.api;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.offers.OfferObservation;
import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.Collections;
import java.util.List;
import java.util.Set;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.Consumer;
import okhttp3.OkHttpClient;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

/**
 * Every Portfolio request goes under the detected Character, and only an
 * answer naming that Character is accepted. Each route answers with its own
 * shared contract fixture, so a failure here is about the Character alone.
 */
public class CharacterScopedTransportTest
{
	private static final DetectedCharacter CHARACTER =
		new DetectedCharacter("3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93", "account:1");

	/** One Portfolio call: its path under the Character, its fixture, and how the client sends it. */
	private static final class Route
	{
		final String suffix;
		final String fixture;
		final Call call;

		Route(String suffix, String fixture, Call call)
		{
			this.suffix = suffix;
			this.fixture = fixture;
			this.call = call;
		}
	}

	private interface Call
	{
		void send(FlipApiClient api, PluginCredential credential, Consumer<Object> succeed, Consumer<IOException> fail);
	}

	private static final List<Route> ROUTES = List.of(
		new Route("/recommendations", "recommendation-response.json", (api, c, ok, fail) -> api.fetchRecommendations(c,
			new RecommendationPoll(new RecommendationRequest(1_000_000, 3, Set.of(561), List.of(new ActiveOffer(2, 554, true)), 240)),
			new FlipApiClient.RecommendationSetCallback()
			{
				@Override public void onSuccess(RecommendationSet value) { ok.accept(value); }
				@Override public void onFailure(IOException e) { fail.accept(e); }
			})),
		new Route("/quote/555?horizon=240&gold=1000000&slots=3&active_offers=%5B%5D&membership=member&f2p_world=false", "quote-response.json",
			(api, c, ok, fail) -> api.fetchQuote(c, 555, 240, 1_000_000, 3, Collections.emptyList(),
				new FlipApiClient.PersonalQuoteCallback()
				{
					@Override public void onSuccess(PersonalQuote value) { ok.accept(value); }
					@Override public void onFailure(IOException e) { fail.accept(e); }
				})),
		new Route("/decisions", "decision-response.json", (api, c, ok, fail) -> api.postDecision(c,
			new DecisionSubmission(42, 555, DecisionSubmission.ACCEPT, 4, 7, 12_000, 2.5),
			new FlipApiClient.DecisionAckCallback()
			{
				@Override public void onSuccess(DecisionAck value) { ok.accept(value); }
				@Override public void onFailure(IOException e) { fail.accept(e); }
			})),
		new Route("/slots", "slots-response.json", (api, c, ok, fail) -> api.fetchSlots(c,
			new FlipApiClient.SlotsCallback()
			{
				@Override public void onSuccess(OfferObservation.SlotsResponse value) { ok.accept(value); }
				@Override public void onFailure(IOException e) { fail.accept(e); }
			})),
		new Route("/last-buy/554", "last-buy-response.json", (api, c, ok, fail) -> api.fetchLastBuyPrice(c, 554,
			new FlipApiClient.LastBuyPriceCallback()
			{
				@Override public void onSuccess(LastBuyPrice value) { ok.accept(value); }
				@Override public void onFailure(IOException e) { fail.accept(e); }
			})),
		new Route("/flips", "flips-response.json", (api, c, ok, fail) -> api.fetchFlips(c,
			new FlipApiClient.FlipStatsCallback()
			{
				@Override public void onSuccess(FlipStats value) { ok.accept(value); }
				@Override public void onFailure(IOException e) { fail.accept(e); }
			})),
		new Route("/offers", "offer-upload-response.json", (api, c, ok, fail) -> api.pushOffers(c, List.of(),
			new FlipApiClient.PushOffersCallback()
			{
				@Override public void onSuccess(OfferObservation.OfferUploadResponse value) { ok.accept(value); }
				@Override public void onFailure(IOException e) { fail.accept(e); }
			})),
		new Route("/offer-observations", "observation-batch-response.json", (api, c, ok, fail) -> {
			DetectedCharacter detected = api.detectedCharacter();
			if (detected == null)
			{
				// Evidence names its own Character; with none there is nothing to send it under.
				fail.accept(new IOException("no Character"));
				return;
			}
			api.pushOfferObservations(c, detected.characterId(), observationBatch(), new FlipApiClient.PushOfferObservationsCallback()
			{
				@Override public void onSuccess(OfferObservation.BatchResponse value) { ok.accept(value); }
				@Override public void onFailure(IOException e) { fail.accept(e); }
			});
		}));

	private final AtomicReference<String> responseBody = new AtomicReference<>();
	private final List<String> requested = new CopyOnWriteArrayList<>();
	private HttpServer server;
	private OkHttpClient httpClient;
	private FlipApiClient api;
	private PluginCredential credential;

	@Before
	public void setUp() throws IOException
	{
		server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
		server.createContext("/", exchange -> {
			requested.add(exchange.getRequestURI().toString());
			exchange.getRequestBody().readAllBytes();
			byte[] body = responseBody.get().getBytes(StandardCharsets.UTF_8);
			exchange.getResponseHeaders().set("Content-Type", "application/json");
			exchange.sendResponseHeaders(200, body.length);
			exchange.getResponseBody().write(body);
			exchange.close();
		});
		server.start();
		httpClient = new OkHttpClient();
		api = new FlipApiClient(httpClient, new Gson());
		credential = new PluginCredential("http://127.0.0.1:" + server.getAddress().getPort(), "secret-token", "device-1");
	}

	@After
	public void tearDown()
	{
		server.stop(0);
		httpClient.dispatcher().executorService().shutdownNow();
		httpClient.connectionPool().evictAll();
	}

	@Test
	public void nothingIsSentBeforeDetectionNamesACharacter() throws Exception
	{
		for (Route route : ROUTES)
		{
			responseBody.set(fixture(route.fixture));
			Result result = call(route);
			assertNull(route.suffix, result.success);
			assertNotNull(route.suffix, result.failure);
		}
		api.setDetectedCharacter(CHARACTER);
		api.clearDetectedCharacter();
		responseBody.set(fixture("slots-response.json"));
		assertNotNull("a cleared detection sends nothing either", call(ROUTES.get(3)).failure);
		assertTrue(requested.isEmpty());
	}

	@Test
	public void everyPortfolioRequestGoesUnderTheDetectedCharacter() throws Exception
	{
		api.setDetectedCharacter(CHARACTER);
		for (Route route : ROUTES)
		{
			responseBody.set(fixture(route.fixture));
			Result result = call(route);
			assertNull(route.suffix + ": " + result.failure, result.failure);
			assertEquals("/api/characters/" + CHARACTER.characterId() + route.suffix, requested.get(requested.size() - 1));
		}
		assertEquals(ROUTES.size(), requested.size());
	}

	@Test
	public void aResponseForAnotherCharacterOrNoneIsRejected() throws Exception
	{
		api.setDetectedCharacter(CHARACTER);
		for (Route route : ROUTES)
		{
			JsonObject other = new JsonParser().parse(fixture(route.fixture)).getAsJsonObject();
			other.addProperty("character_id", "8a4e2c6f-0d3b-4f1e-a5c7-2b9d6e8f1a04");
			JsonObject missing = new JsonParser().parse(fixture(route.fixture)).getAsJsonObject();
			missing.remove("character_id");
			for (JsonObject body : List.of(other, missing))
			{
				responseBody.set(body.toString());
				Result result = call(route);
				assertNull(route.suffix + " accepted " + body.get("character_id"), result.success);
				assertTrue(route.suffix, result.failure instanceof TransportException);
				assertEquals(route.suffix, TransportException.Kind.MALFORMED_RESPONSE,
					((TransportException) result.failure).kind());
			}
		}
	}

	@Test
	public void detectionItselfIsNotUnderACharacter() throws Exception
	{
		responseBody.set(fixture("character-detection-response.json"));
		CountDownLatch done = new CountDownLatch(1);
		api.detectCharacter(credential, new CharacterDetectionRequest(1L, "Zezima", CharacterDetectionRequest.MEMBER),
			new FlipApiClient.CharacterDetectionCallback()
			{
				@Override public void onSuccess(CharacterDetection detection) { done.countDown(); }
				@Override public void onFailure(IOException e) { done.countDown(); }
			});
		assertTrue(done.await(5, TimeUnit.SECONDS));
		assertEquals(List.of("/api/character-detections"), requested);
	}

	@Test
	public void theSavedDefaultTierIsReadFromTheAccountsPreferences() throws Exception
	{
		responseBody.set(fixture("preferences-response.json"));
		assertEquals(Integer.valueOf(480), defaultHorizon().success);
		assertEquals("an Account read, under no Character", List.of("/api/preferences"), requested);

		for (String value : new String[] {"0", "null", "\"480\"", "240.5"})
		{
			JsonObject body = new JsonParser().parse(fixture("preferences-response.json")).getAsJsonObject();
			body.add("default_horizon_minutes", new JsonParser().parse(value));
			responseBody.set(body.toString());
			Result result = defaultHorizon();
			assertNull(value, result.success);
			assertEquals(value, TransportException.Kind.MALFORMED_RESPONSE, ((TransportException) result.failure).kind());
		}
	}

	private Result defaultHorizon() throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Result result = new Result();
		api.fetchDefaultHorizon(credential, new FlipApiClient.DefaultHorizonCallback()
		{
			@Override
			public void onSuccess(int minutes)
			{
				result.success = minutes;
				done.countDown();
			}

			@Override
			public void onFailure(IOException e)
			{
				result.failure = e;
				done.countDown();
			}
		});
		assertTrue(done.await(5, TimeUnit.SECONDS));
		return result;
	}

	private static final class Result
	{
		Object success;
		IOException failure;
	}

	private Result call(Route route) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Result result = new Result();
		route.call.send(api, credential, value -> {
			result.success = value;
			done.countDown();
		}, e -> {
			result.failure = e;
			done.countDown();
		});
		assertTrue("timed out waiting for " + route.suffix, done.await(5, TimeUnit.SECONDS));
		return result;
	}

	/** The batch the observation fixture acknowledges: event-1 and event-2 acknowledged, event-3 rejected. */
	private static OfferObservation.Batch observationBatch()
	{
		OfferObservation.Batch batch = new OfferObservation.Batch();
		batch.batchId = "batch-1";
		batch.sentAtMs = 2_000;
		for (String id : new String[] {"event-1", "event-2", "event-3"})
		{
			OfferObservation.Event event = new OfferObservation.Event();
			event.eventId = id;
			event.offerUuid = "offer-1";
			event.state = "BUYING";
			event.kind = "snapshot";
			batch.observations.add(event);
		}
		return batch;
	}

	private static String fixture(String name) throws IOException
	{
		try (java.io.InputStream in = CharacterScopedTransportTest.class.getResourceAsStream("/contract/" + name))
		{
			assertNotNull("missing contract fixture " + name, in);
			return new String(in.readAllBytes(), StandardCharsets.UTF_8);
		}
	}
}
