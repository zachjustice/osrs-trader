package com.flipcopilot.api;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.FlipCopilotConfig;
import com.flipcopilot.offers.OfferObservation;
import com.google.gson.Gson;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;
import okhttp3.OkHttpClient;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

/**
 * Exercises the wire contracts rather than a pusher stub: the loopback
 * observation acknowledgement the running plugin uses today, and the
 * authenticated Offer upload, Observation batch and slot-read transport in
 * isolation.
 */
public class FlipApiClientTest
{
	private final AtomicReference<String> responseBody = new AtomicReference<>();
	private final AtomicReference<String> requestBody = new AtomicReference<>();
	private final AtomicReference<String> requestMethod = new AtomicReference<>();
	private final AtomicReference<String> requestUri = new AtomicReference<>();
	private final AtomicReference<String> requestAuthorization = new AtomicReference<>();
	private final AtomicReference<String> retryAfter = new AtomicReference<>();
	private final AtomicInteger status = new AtomicInteger(200);
	private final AtomicInteger requestCount = new AtomicInteger();
	private HttpServer server;
	private OkHttpClient httpClient;
	private FlipApiClient apiClient;

	@Before
	public void setUp() throws IOException
	{
		server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
		server.createContext("/", exchange -> {
			requestCount.incrementAndGet();
			requestBody.set(new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
			requestMethod.set(exchange.getRequestMethod());
			requestUri.set(exchange.getRequestURI().toString());
			requestAuthorization.set(exchange.getRequestHeaders().getFirst("Authorization"));
			byte[] body = responseBody.get().getBytes(StandardCharsets.UTF_8);
			exchange.getResponseHeaders().set("Content-Type", "application/json");
			if (retryAfter.get() != null)
			{
				exchange.getResponseHeaders().set("Retry-After", retryAfter.get());
			}
			exchange.sendResponseHeaders(status.get(), body.length);
			exchange.getResponseBody().write(body);
			exchange.close();
		});
		server.start();
		httpClient = new OkHttpClient();
		int port = server.getAddress().getPort();
		apiClient = new FlipApiClient(httpClient, new Gson(), new FlipCopilotConfig()
		{
			@Override
			public String serverHost()
			{
				return "127.0.0.1";
			}

			@Override
			public int serverPort()
			{
				return port;
			}
		});
	}

	@After
	public void tearDown()
	{
		if (server != null)
		{
			server.stop(0);
		}
		if (httpClient != null)
		{
			httpClient.dispatcher().executorService().shutdownNow();
			httpClient.connectionPool().evictAll();
		}
	}

	private String recommendationsQuery(Integer freeSlots) throws Exception
	{
		responseBody.set("{\"items\":[],\"remaining_slots\":0}");
		CountDownLatch done = new CountDownLatch(1);
		apiClient.fetchRecommendations(1000, 60, Collections.emptySet(), Collections.emptySet(),
			freeSlots, new FlipApiClient.RecommendationsCallback()
			{
				@Override
				public void onSuccess(LiveShortlist recommendations)
				{
					done.countDown();
				}

				@Override
				public void onFailure(IOException e)
				{
					done.countDown();
				}
			});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return requestUri.get();
	}

	@Test
	public void recommendationsRequestCarriesTheClientsFreeSlotCount() throws Exception
	{
		for (int free : new int[] {0, 3, 8})
		{
			assertTrue(recommendationsQuery(free).contains("&slots=" + free));
		}
	}

	@Test
	public void recommendationsRequestOmitsSlotsWhenUnknown() throws Exception
	{
		assertFalse(recommendationsQuery(null).contains("slots="));
	}

	@Test
	public void validAcknowledgementUsesTheObservationEndpointAndPreservesResponse() throws Exception
	{
		responseBody.set("{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"event-1\"],\"rejected_events\":[]}");

		Result result = call(batch());

		assertNull(result.failure);
		assertNotNull(result.success);
		assertEquals("batch-1", result.success.batchId);
		assertEquals("event-1", result.success.acknowledgedEventIds.get(0));
		assertTrue(requestBody.get().contains("\"batch_id\":\"batch-1\""));
		assertTrue(requestBody.get().contains("\"observations\""));
		assertEquals("/api/offer-observations", requestUri.get());
		assertNull("the loopback transport never sends a credential", requestAuthorization.get());
	}

	@Test
	public void invalidAcknowledgementsAreReportedAsFailures() throws Exception
	{
		for (String invalid : new String[]{
			"{\"batch_id\":\"different\",\"acknowledged_event_ids\":[],\"rejected_events\":[]}",
			"{not json",
			"{\"batch_id\":\"batch-1\"}",
			"{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[],\"rejected_events\":[{\"event_id\":\"event-1\"}]}"
		})
		{
			responseBody.set(invalid);
			Result result = call(batch());
			assertNull("invalid response must not be accepted: " + invalid, result.success);
			assertNotNull("invalid response must fail: " + invalid, result.failure);
		}
	}


	// -- authenticated transport ------------------------------------------------

	private PluginCredential credential()
	{
		return new PluginCredential("http://127.0.0.1:" + server.getAddress().getPort(), "secret-token", "device-1");
	}

	@Test
	public void authenticatedBatchSendsBearerAndParentOriginAndReadsUnresolvedEvents() throws Exception
	{
		responseBody.set("{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"event-1\",\"event-2\"],"
			+ "\"unresolved_events\":[{\"event_id\":\"event-2\",\"reason\":\"identity_mismatch\"}],"
			+ "\"rejected_events\":[{\"event_id\":\"event-3\",\"reason\":\"observations[2] is invalid\"}]}");
		OfferObservation.Batch batch = batch();
		batch.offers.add(parent("offer-1"));
		batch.observations.add(event("event-2"));
		batch.observations.add(event("event-3"));

		Result result = callAuthenticated(batch);

		assertNull(result.failure);
		assertEquals(List.of("event-1", "event-2"), result.success.acknowledgedEventIds);
		assertEquals("event-2", result.success.unresolvedEvents.get(0).eventId);
		assertEquals("identity_mismatch", result.success.unresolvedEvents.get(0).reason);
		assertEquals("event-3", result.success.rejectedEvents.get(0).eventId);
		assertEquals("POST", requestMethod.get());
		assertEquals("/api/offer-observations", requestUri.get());
		assertEquals("Bearer secret-token", requestAuthorization.get());
		com.google.gson.JsonObject sent = new Gson().fromJson(requestBody.get(), com.google.gson.JsonObject.class);
		assertEquals(java.util.Set.of("batch_id", "sent_at_ms", "offers", "observations"), sent.keySet());
		assertEquals("posted", sent.getAsJsonArray("offers").get(0).getAsJsonObject().get("origin").getAsString());
	}

	@Test
	public void departedObservationMayOmitQtyFilled() throws Exception
	{
		responseBody.set("{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"event-1\"],"
			+ "\"unresolved_events\":[],\"rejected_events\":[]}");
		OfferObservation.Batch batch = batch();
		batch.observations.get(0).kind = OfferObservation.KIND_DEPARTED;
		batch.observations.get(0).qtyFilled = null;
		batch.observations.get(0).state = "BOUGHT";

		Result result = callAuthenticated(batch);

		assertNull(result.failure);
		com.google.gson.JsonObject event = new Gson().fromJson(requestBody.get(), com.google.gson.JsonObject.class)
			.getAsJsonArray("observations").get(0).getAsJsonObject();
		assertEquals("departed", event.get("kind").getAsString());
		assertFalse("a departed observation carries no qty_filled", event.has("qty_filled"));
	}

	@Test
	public void authenticatedFailuresAreClassifiedAndNeverAcknowledge() throws Exception
	{
		Object[][] cases = {
			{401, TransportException.Kind.AUTHENTICATION},
			{403, TransportException.Kind.SCOPE},
			{429, TransportException.Kind.RATE_LIMITED},
			{413, TransportException.Kind.REQUEST_REFUSED},
			{422, TransportException.Kind.REQUEST_REFUSED},
			{500, TransportException.Kind.SERVER},
			{503, TransportException.Kind.UNAVAILABLE},
			{302, TransportException.Kind.MALFORMED_RESPONSE},
			{204, TransportException.Kind.MALFORMED_RESPONSE},
		};
		for (Object[] c : cases)
		{
			status.set((Integer) c[0]);
			retryAfter.set(c[0].equals(429) ? "17" : null);
			// Even a body that looks like an acknowledgement must not count on a non-200.
			responseBody.set("{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"event-1\"],"
				+ "\"unresolved_events\":[],\"rejected_events\":[]}");

			Result result = callAuthenticated(batch());

			assertNull("status " + c[0] + " must not acknowledge", result.success);
			assertTrue(result.failure instanceof TransportException);
			TransportException failure = (TransportException) result.failure;
			assertEquals("status " + c[0], c[1], failure.kind());
			assertEquals((int) (Integer) c[0], failure.status());
			assertEquals(c[0].equals(429) ? 17 : -1, failure.retryAfterSeconds());
		}
		retryAfter.set(null);
	}

	@Test
	public void authenticatedRedirectIsNotFollowedWithTheBearerToken() throws Exception
	{
		status.set(307);
		responseBody.set("");

		Result result = callAuthenticated(batch());

		assertNotNull(result.failure);
		assertEquals(1, requestCount.get());
	}

	@Test
	public void authenticatedBatchRejectsMalformedOrUncorrelatedResponses() throws Exception
	{
		for (String invalid : new String[]{
			"{\"batch_id\":\"different\",\"acknowledged_event_ids\":[],\"unresolved_events\":[],\"rejected_events\":[]}",
			"{not json",
			"{\"batch_id\":\"batch-1\"}",
			// the loopback shape has no unresolved_events: not the exact authenticated shape
			"{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"event-1\"],\"rejected_events\":[]}",
			// an event that was never sent
			"{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"other\"],\"unresolved_events\":[],\"rejected_events\":[]}",
			// unresolved must be a subset of acknowledged
			"{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[],\"unresolved_events\":[{\"event_id\":\"event-1\",\"reason\":\"identity_mismatch\"}],\"rejected_events\":[]}",
			// one event cannot be both acknowledged and rejected
			"{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"event-1\"],\"unresolved_events\":[],\"rejected_events\":[{\"event_id\":\"event-1\",\"reason\":\"x\"}]}",
			// a rejection must say why
			"{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[],\"unresolved_events\":[],\"rejected_events\":[{\"event_id\":\"event-1\"}]}",
			"{\"batch_id\":\"batch-1\",\"acknowledged_event_ids\":[\"event-1\",\"event-1\"],\"unresolved_events\":[],\"rejected_events\":[]}",
		})
		{
			responseBody.set(invalid);
			Result result = callAuthenticated(batch());
			assertNull("invalid response must not be accepted: " + invalid, result.success);
			assertTrue(result.failure instanceof TransportException);
			assertEquals(invalid, TransportException.Kind.MALFORMED_RESPONSE, ((TransportException) result.failure).kind());
		}
	}

	@Test
	public void offerUploadPostsExactlyTheOffersEnvelope() throws Exception
	{
		responseBody.set("{\"accepted\":1,\"unresolved\":0}");

		OfferResult result = callOffers(List.of(parent("offer-1")));

		assertNull(result.failure);
		assertEquals(Integer.valueOf(1), result.success.accepted);
		assertEquals(Integer.valueOf(0), result.success.unresolved);
		assertEquals("POST", requestMethod.get());
		assertEquals("/api/offers", requestUri.get());
		assertEquals("Bearer secret-token", requestAuthorization.get());
		com.google.gson.JsonObject sent = new Gson().fromJson(requestBody.get(), com.google.gson.JsonObject.class);
		assertEquals(java.util.Set.of("offers"), sent.keySet());
		com.google.gson.JsonObject parent = sent.getAsJsonArray("offers").get(0).getAsJsonObject();
		assertEquals("posted", parent.get("origin").getAsString());
		assertEquals("offer-1", parent.get("uuid").getAsString());
		// The server's Parent grammar requires every member but spent, the
		// nullable ones as an explicit null -- an open Offer must not drop them.
		assertEquals(java.util.Set.of("uuid", "origin", "item_id", "item_name", "is_buy", "price",
			"qty_filled", "qty_total", "slot", "state", "completed_at_ms", "posted_at_ms"), parent.keySet());
		assertTrue(parent.get("completed_at_ms").isJsonNull());
		assertTrue(parent.get("posted_at_ms").isJsonNull());
	}

	@Test
	public void loopbackParentOmitsOriginButKeepsExplicitNulls()
	{
		OfferObservation.ParentOffer queued = parent("offer-1");
		queued.slot = null;
		com.google.gson.JsonObject sent = new Gson().toJsonTree(queued.withoutOrigin()).getAsJsonObject();
		assertFalse(sent.has("origin"));
		assertFalse(sent.has("spent"));
		assertTrue(sent.get("slot").isJsonNull());
		assertEquals("posted", queued.origin);
	}

	@Test
	public void offerUploadRejectsAnInexactResponseAndClassifiesFailures() throws Exception
	{
		for (String invalid : new String[]{"{\"accepted\":1}", "{\"accepted\":-1,\"unresolved\":0}",
			"{\"accepted\":1.5,\"unresolved\":0}", "[]", ""})
		{
			responseBody.set(invalid);
			OfferResult result = callOffers(List.of(parent("offer-1")));
			assertNull("invalid response must not be accepted: " + invalid, result.success);
			assertNotNull(invalid, result.failure);
		}
		status.set(403);
		OfferResult result = callOffers(List.of(parent("offer-1")));
		assertEquals(TransportException.Kind.SCOPE, ((TransportException) result.failure).kind());
	}

	@Test
	public void slotReadIsABareAuthenticatedGetAndRequiresEightOrderedSlots() throws Exception
	{
		StringBuilder slots = new StringBuilder("{\"slots\":[");
		for (int i = 0; i < 8; i++)
		{
			slots.append(i == 0 ? "" : ",").append("{\"slot\":").append(i).append(",\"offers\":");
			slots.append(i == 3
				? "[{\"uuid\":\"offer-1\",\"origin\":\"adopted\",\"item_id\":554,\"item_name\":\"Fire rune\","
					+ "\"is_buy\":true,\"price\":5,\"qty_filled\":1,\"qty_total\":10,\"slot\":3,\"state\":\"BUYING\","
					+ "\"completed_at_ms\":null,\"posted_at_ms\":null}]"
				: "[]");
			slots.append("}");
		}
		responseBody.set(slots.append("]}").toString());

		SlotsResult result = callSlots();

		assertNull(result.failure);
		assertEquals("GET", requestMethod.get());
		assertEquals("/api/slots", requestUri.get());
		assertEquals("", requestBody.get());
		assertEquals("Bearer secret-token", requestAuthorization.get());
		assertEquals(8, result.success.slots.size());
		OfferObservation.ParentOffer occupant = result.success.slots.get(3).offers.get(0);
		assertEquals("adopted", occupant.origin);
		assertEquals("offer-1", occupant.uuid);
		assertNull(occupant.spent);

		for (String invalid : new String[]{"{\"slots\":[]}", "{}",
			"{\"slots\":[" + "{\"slot\":0,\"offers\":[]},".repeat(8).replaceAll(",$", "") + "]}"})
		{
			responseBody.set(invalid);
			assertNotNull("invalid slots must fail: " + invalid, callSlots().failure);
		}

		String valid = slots.toString();
		for (String[] edit : new String[][]{
			{"\"item_id\":554,", ""}, {"\"is_buy\":true,", ""},
			{"\"price\":5,", ""}, {"\"qty_total\":10,", ""},
			{"\"item_id\":554", "\"item_id\":0"},
			{"\"price\":5", "\"price\":-1"},
			{"\"qty_filled\":1", "\"qty_filled\":11"},
			{"\"is_buy\":true", "\"is_buy\":false"},
			{"\"state\":\"BUYING\"", "\"state\":\"UNKNOWN\""}})
		{
			String invalid = valid.replace(edit[0], edit[1]);
			responseBody.set(invalid);
			assertNotNull("invalid Parent must fail: " + invalid, callSlots().failure);
		}
	}

	@Test
	public void bearerTokenIsNeverOfferedOverPlainHttpOffLoopback()
	{
		try
		{
			new PluginCredential("http://flip.example.com", "t", "d");
			org.junit.Assert.fail("expected refusal");
		}
		catch (IllegalArgumentException expected)
		{
			assertTrue(expected.getMessage().contains("https"));
		}
		assertFalse(new PluginCredential("https://flip.example.com", "t", "d").toString().contains("t,"));
		assertFalse(credential().toString().contains("secret-token"));
	}

	// -- Wire contract: src/test/resources/contract is shared with the Go
	// server's plugin_contract_test.go, so neither side can drift alone.

	@Test
	public void contractOfferUploadSendsAndAcceptsTheSharedFixtures() throws Exception
	{
		responseBody.set(contractFixture("offer-upload-response.json"));

		OfferResult result = callOffers(List.of(contractParent()));

		assertNull(result.failure);
		assertEquals(Integer.valueOf(1), result.success.accepted);
		assertSameJson(contractFixture("offer-upload-request.json"), requestBody.get());
	}

	@Test
	public void contractObservationBatchSendsAndAcceptsTheSharedFixtures() throws Exception
	{
		responseBody.set(contractFixture("observation-batch-response.json"));
		OfferObservation.Batch batch = new OfferObservation.Batch();
		batch.batchId = "batch-1";
		batch.sentAtMs = 2_000;
		batch.offers.add(contractParent());
		batch.observations.add(contractEvent("event-1", 0, 1_000, 3, 15L, "fill_change"));
		batch.observations.add(contractEvent("event-2", 1, 1_500, null, null, OfferObservation.KIND_DEPARTED));
		batch.observations.add(contractEvent("event-3", 2, 1_600, 3, null, "snapshot"));

		Result result = callAuthenticated(batch);

		assertNull(result.failure);
		assertEquals(List.of("event-1", "event-2"), result.success.acknowledgedEventIds);
		assertEquals("event-2", result.success.unresolvedEvents.get(0).eventId);
		assertEquals("event-3", result.success.rejectedEvents.get(0).eventId);
		assertSameJson(contractFixture("observation-batch-request.json"), requestBody.get());
	}

	@Test
	public void contractSlotsAcceptsTheSharedFixture() throws Exception
	{
		responseBody.set(contractFixture("slots-response.json"));

		SlotsResult result = callSlots();

		assertNull(result.failure);
		assertEquals(8, result.success.slots.size());
		OfferObservation.ParentOffer occupant = result.success.slots.get(2).offers.get(0);
		assertEquals("offer-1", occupant.uuid);
		assertEquals("adopted", occupant.origin);
		assertNull(occupant.postedAtMs);
		assertEquals(Long.valueOf(15), occupant.spent);
	}

	private static String contractFixture(String name) throws IOException
	{
		try (java.io.InputStream in = FlipApiClientTest.class.getResourceAsStream("/contract/" + name))
		{
			assertNotNull("missing contract fixture " + name, in);
			return new String(in.readAllBytes(), StandardCharsets.UTF_8);
		}
	}

	private static void assertSameJson(String expected, String actual)
	{
		assertEquals(new com.google.gson.JsonParser().parse(expected), new com.google.gson.JsonParser().parse(actual));
	}

	private static OfferObservation.ParentOffer contractParent()
	{
		OfferObservation.ParentOffer parent = new OfferObservation.ParentOffer();
		parent.uuid = "offer-1";
		parent.origin = OfferObservation.ORIGIN_ADOPTED;
		parent.itemId = 554;
		parent.itemName = "Fire rune";
		parent.buy = true;
		parent.price = 5;
		parent.qtyFilled = 3;
		parent.qtyTotal = 10;
		parent.slot = 2;
		parent.state = "BUYING";
		return parent;
	}

	private static OfferObservation.Event contractEvent(String eventId, long seq, long observedAtMs,
		Integer qtyFilled, Long spent, String kind)
	{
		OfferObservation.Event event = new OfferObservation.Event();
		event.eventId = eventId;
		event.offerUuid = "offer-1";
		event.offerSeq = seq;
		event.observedAtMs = observedAtMs;
		event.qtyFilled = qtyFilled;
		event.spent = spent;
		event.state = "BUYING";
		event.kind = kind;
		return event;
	}

	private OfferObservation.ParentOffer parent(String uuid)
	{
		OfferObservation.ParentOffer parent = new OfferObservation.ParentOffer();
		parent.uuid = uuid;
		parent.origin = "posted";
		parent.itemId = 554;
		parent.itemName = "Fire rune";
		parent.buy = true;
		parent.price = 5;
		parent.qtyTotal = 10;
		parent.slot = 0;
		parent.state = "BUYING";
		return parent;
	}

	private OfferObservation.Event event(String eventId)
	{
		OfferObservation.Event event = batch().observations.get(0);
		event.eventId = eventId;
		return event;
	}

	private Result callAuthenticated(OfferObservation.Batch batch) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Result result = new Result();
		apiClient.pushOfferObservations(credential(), batch, new FlipApiClient.PushOfferObservationsCallback()
		{
			@Override
			public void onSuccess(OfferObservation.BatchResponse response)
			{
				result.success = response;
				done.countDown();
			}

			@Override
			public void onFailure(IOException error)
			{
				result.failure = error;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return result;
	}

	private OfferResult callOffers(List<OfferObservation.ParentOffer> parents) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		OfferResult result = new OfferResult();
		apiClient.pushOffers(credential(), parents, new FlipApiClient.PushOffersCallback()
		{
			@Override
			public void onSuccess(OfferObservation.OfferUploadResponse response)
			{
				result.success = response;
				done.countDown();
			}

			@Override
			public void onFailure(IOException error)
			{
				result.failure = error;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return result;
	}

	private SlotsResult callSlots() throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		SlotsResult result = new SlotsResult();
		apiClient.fetchSlots(credential(), new FlipApiClient.SlotsCallback()
		{
			@Override
			public void onSuccess(OfferObservation.SlotsResponse response)
			{
				result.success = response;
				done.countDown();
			}

			@Override
			public void onFailure(IOException error)
			{
				result.failure = error;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return result;
	}

	private static class OfferResult
	{
		OfferObservation.OfferUploadResponse success;
		IOException failure;
	}

	private static class SlotsResult
	{
		OfferObservation.SlotsResponse success;
		IOException failure;
	}

	private OfferObservation.Batch batch()
	{
		OfferObservation.Batch batch = new OfferObservation.Batch();
		batch.batchId = "batch-1";
		batch.sentAtMs = 1_000;
		OfferObservation.Event event = new OfferObservation.Event();
		event.eventId = "event-1";
		event.offerUuid = "offer-1";
		event.offerSeq = 0;
		event.observedAtMs = 1_000;
		event.qtyFilled = 0;
		event.state = "BUYING";
		event.kind = "posted";
		batch.observations.add(event);
		return batch;
	}

	private Result call(OfferObservation.Batch batch) throws InterruptedException
	{
		CountDownLatch done = new CountDownLatch(1);
		Result result = new Result();
		apiClient.pushOfferObservations(batch, new FlipApiClient.PushOfferObservationsCallback()
		{
			@Override
			public void onSuccess(OfferObservation.BatchResponse response)
			{
				result.success = response;
				done.countDown();
			}

			@Override
			public void onFailure(IOException error)
			{
				result.failure = error;
				done.countDown();
			}
		});
		assertTrue("timed out waiting for HTTP callback", done.await(5, TimeUnit.SECONDS));
		return result;
	}

	private static class Result
	{
		OfferObservation.BatchResponse success;
		IOException failure;
	}
}
