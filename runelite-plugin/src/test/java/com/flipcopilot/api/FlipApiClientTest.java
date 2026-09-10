package com.flipcopilot.api;

import static org.junit.Assert.assertEquals;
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
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import okhttp3.OkHttpClient;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

/** Exercises the observation acknowledgement wire contract rather than a pusher stub. */
public class FlipApiClientTest
{
	private final AtomicReference<String> responseBody = new AtomicReference<>();
	private final AtomicReference<String> requestBody = new AtomicReference<>();
	private HttpServer server;
	private OkHttpClient httpClient;
	private FlipApiClient apiClient;

	@Before
	public void setUp() throws IOException
	{
		server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
		server.createContext("/api/offer-observations", exchange -> {
			requestBody.set(new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
			byte[] body = responseBody.get().getBytes(StandardCharsets.UTF_8);
			exchange.getResponseHeaders().set("Content-Type", "application/json");
			exchange.sendResponseHeaders(200, body.length);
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
