package com.flipcopilot;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;

import com.flipcopilot.api.FlipApiClient;
import java.io.IOException;
import org.junit.Test;

/**
 * Verifies DecisionReporter's request-building and fire-and-forget failure
 * handling against a stub FlipApiClient -- no real network calls, same
 * technique as OfferPusherTest (see that class's own doc comment) since
 * FlipCopilotPlugin itself cannot be instantiated in a test (Guice
 * {@code @Inject}-only fields; see FlipCopilotPluginTest's class comment).
 * This is the part of Change 7 (plans/done/2026_08_22-recommendation-query-layer.md,
 * "Record what the operator does") that plan explicitly calls out for
 * coverage: that a skip and an accept each post the on-screen numbers, and
 * that a failed post does not break the recommendation flow.
 */
public class DecisionReporterTest
{
	private static RecommendationSession.PendingDecision pending(int itemId, int buy, int sell, int qty, double netUnit)
	{
		RecommendationSession session = new RecommendationSession();
		session.applyResponse(java.util.Collections.singletonList(shortlistItem(itemId, buy, sell, qty, netUnit)));
		return session.pendingDecision();
	}

	private static com.flipcopilot.api.ShortlistItem shortlistItem(int itemId, int buy, int sell, int qty, double netUnit)
	{
		com.google.gson.Gson gson = new com.google.gson.Gson();
		return gson.fromJson("{\"item_id\":" + itemId + ",\"name\":\"Item " + itemId + "\",\"buy\":" + buy
				+ ",\"sell\":" + sell + ",\"qty\":" + qty + ",\"net_unit\":" + netUnit + ",\"e_profit\":0,\"score\":0,"
				+ "\"insta_buy\":null,\"insta_sell\":null,\"last_buy_price\":null,\"last_sell_price\":null,"
				+ "\"full_qty\":null,\"remaining_buy_limit\":1000}",
			com.flipcopilot.api.ShortlistItem.class);
	}

	@Test
	public void reportSkipPostsTheOnScreenNumbers()
	{
		StubApiClient client = new StubApiClient(true);
		DecisionReporter reporter = new DecisionReporter(client);
		RecommendationSession.PendingDecision pending = pending(561, 145, 149, 1000, 3.5);

		reporter.report(1_700_000_000L, pending, "skip");

		assertEquals(1, client.callCount);
		assertEquals(1_700_000_000L, client.lastRunId);
		assertEquals(561, client.lastItemId);
		assertEquals("skip", client.lastAction);
		assertEquals(145, client.lastBuy);
		assertEquals(149, client.lastSell);
		assertEquals(1000, client.lastQty);
		assertEquals(3.5, client.lastNetUnit, 0.0001);
	}

	@Test
	public void reportAcceptPostsTheOnScreenNumbers()
	{
		StubApiClient client = new StubApiClient(true);
		DecisionReporter reporter = new DecisionReporter(client);
		RecommendationSession.PendingDecision pending = pending(554, 4, 5, 10000, 0.6);

		reporter.report(2_000_000_000L, pending, "accept");

		assertEquals(1, client.callCount);
		assertEquals(2_000_000_000L, client.lastRunId);
		assertEquals(554, client.lastItemId);
		assertEquals("accept", client.lastAction);
		assertEquals(4, client.lastBuy);
		assertEquals(5, client.lastSell);
		assertEquals(10000, client.lastQty);
		assertEquals(0.6, client.lastNetUnit, 0.0001);
	}

	@Test
	public void reportWithNoPendingDecisionDoesNotCallTheClient()
	{
		StubApiClient client = new StubApiClient(true);
		DecisionReporter reporter = new DecisionReporter(client);

		reporter.report(1_700_000_000L, null, "skip");

		assertEquals(0, client.callCount);
	}

	@Test
	public void aFailedPostIsSwallowedAndDoesNotThrow()
	{
		// This is the "does not break the recommendation flow" half of
		// Change 7's test requirement: DecisionReporter.report must return
		// normally even when the server call fails -- there is nothing here
		// for a caller to catch or recover from, by design (fire-and-forget).
		StubApiClient client = new StubApiClient(false);
		DecisionReporter reporter = new DecisionReporter(client);
		RecommendationSession.PendingDecision pending = pending(561, 145, 149, 1000, 3.5);

		reporter.report(1_700_000_000L, pending, "accept");

		assertEquals(1, client.callCount);
	}

	@Test
	public void aPostStillInFlightDoesNotBlock()
	{
		// A client whose callback never fires (the request is still in
		// flight) must not make report() hang -- it enqueues and returns
		// immediately, matching every other call in FlipApiClient.
		StubApiClient client = new StubApiClient(null);
		DecisionReporter reporter = new DecisionReporter(client);
		RecommendationSession.PendingDecision pending = pending(561, 145, 149, 1000, 3.5);

		reporter.report(1_700_000_000L, pending, "accept");

		assertEquals(1, client.callCount);
		assertFalse(client.calledBack);
		assertNull(client.pendingFailureMessage);
	}

	/**
	 * {@code outcome}: {@code true} invokes {@code onSuccess} synchronously,
	 * {@code false} invokes {@code onFailure} synchronously, {@code null}
	 * invokes neither (simulates a request still in flight) -- same
	 * contract as OfferPusherTest's own StubApiClient.
	 */
	private static class StubApiClient extends FlipApiClient
	{
		private final Boolean outcome;
		int callCount;
		long lastRunId;
		int lastItemId;
		String lastAction;
		int lastBuy;
		int lastSell;
		int lastQty;
		double lastNetUnit;
		boolean calledBack;
		String pendingFailureMessage;

		StubApiClient(Boolean outcome)
		{
			super(null, null, null);
			this.outcome = outcome;
		}

		@Override
		public void postDecision(long runId, int itemId, String action, int buy, int sell, int qty, double netUnit, PostDecisionCallback callback)
		{
			callCount++;
			lastRunId = runId;
			lastItemId = itemId;
			lastAction = action;
			lastBuy = buy;
			lastSell = sell;
			lastQty = qty;
			lastNetUnit = netUnit;
			if (Boolean.TRUE.equals(outcome))
			{
				calledBack = true;
				callback.onSuccess();
			}
			else if (Boolean.FALSE.equals(outcome))
			{
				calledBack = true;
				callback.onFailure(new IOException("simulated failure"));
			}
			// null outcome: never invoke the callback, simulating in-flight.
		}
	}
}
