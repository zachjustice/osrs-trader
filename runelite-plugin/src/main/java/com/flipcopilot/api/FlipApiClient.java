package com.flipcopilot.api;

import com.flipcopilot.FlipCopilotConfig;
import com.flipcopilot.offers.OfferObservation;
import com.google.gson.Gson;
import com.google.gson.annotations.SerializedName;
import java.io.IOException;
import java.util.List;
import java.util.Set;
import java.util.UUID;
import javax.inject.Inject;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.HttpUrl;
import okhttp3.MediaType;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.RequestBody;
import okhttp3.Response;
import okhttp3.ResponseBody;

/**
 * Thin async client for the local `flip web` server. Every call is
 * fire-and-forget over OkHttp's own dispatcher thread pool -- callbacks are
 * NOT run on the Swing EDT, so callers must hop back via
 * SwingUtilities.invokeLater before touching UI state.
 */
public class FlipApiClient
{
	private final OkHttpClient httpClient;
	private final Gson gson;
	private final FlipCopilotConfig config;

	@Inject
	public FlipApiClient(OkHttpClient httpClient, Gson gson, FlipCopilotConfig config)
	{
		this.httpClient = httpClient;
		this.gson = gson;
		this.config = config;
	}

	private String baseUrl()
	{
		return "http://" + config.serverHost() + ":" + config.serverPort();
	}

	public void fetchTaxConfig(TaxConfigCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/tax-config")
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), TaxConfig.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	public void fetchLastBuyPrice(int itemId, LastBuyPriceCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/last-buy/" + itemId)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), LastBuyPrice.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/**
	 * Fetches GET /api/recommendations -- the operator's whole re-sized
	 * portfolio, re-run fresh against the plugin's OWN session state on
	 * every call: its live coin count, its skip set, and the items it is
	 * already holding (a standing buy offer). The server sizes against the
	 * CALLER's numbers on every request rather than caching a figure of its
	 * own, and drops skipped/held items itself instead of the plugin hiding
	 * them after the fact.
	 *
	 * skip/holding are only added to the URL when non-empty -- an absent
	 * query parameter and an empty one mean the same thing server-side
	 * (parseIDSet), so there is no need to send "skip=" on every request.
	 *
	 * `horizon` is the round trip the shortlist is priced under, in minutes
	 * ({@link com.flipcopilot.ui.TradeHorizonTier}). It is optional on this
	 * endpoint -- absent means the server's own default tier -- but the plugin
	 * always sends it, so what the operator picked in the Sidebar and what the
	 * card shows can never disagree. A tier the server does not have
	 * configured comes back 422; the plugin does not guess a nearer one.
	 */
	public void fetchRecommendations(long gold, int horizonMinutes, Set<Integer> skip, Set<Integer> holding,
		RecommendationsCallback callback)
	{
		HttpUrl.Builder urlBuilder = HttpUrl.parse(baseUrl() + "/api/recommendations").newBuilder()
			.addQueryParameter("gold", Long.toString(gold))
			.addQueryParameter("horizon", Integer.toString(horizonMinutes));
		if (!skip.isEmpty())
		{
			urlBuilder.addQueryParameter("skip", joinIds(skip));
		}
		if (!holding.isEmpty())
		{
			urlBuilder.addQueryParameter("holding", joinIds(holding));
		}
		Request request = new Request.Builder().url(urlBuilder.build()).build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), LiveShortlist.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/** Comma-joins a set of item ids for the `skip`/`holding` query parameters -- order does not matter, the server only reads them as a set (parseIDSet). */
	private static String joinIds(Set<Integer> ids)
	{
		StringBuilder sb = new StringBuilder();
		for (Integer id : ids)
		{
			if (sb.length() > 0)
			{
				sb.append(',');
			}
			sb.append(id);
		}
		return sb.toString();
	}

	/**
	 * Fetches every FIFO-matched flip the server knows about, unfiltered.
	 * The Stats card slices these lots into its own time windows locally, so
	 * one call serves all six ranges and changing the range costs no request
	 * at all -- see {@link com.flipcopilot.ui.StatsLedger}.
	 */
	public void fetchFlips(FlipStatsCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/flips")
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), FlipStats.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/**
	 * No callback for a 404 (unknown item id) or 503 (server has no config
	 * loaded) -- both surface as onFailure.
	 *
	 * `horizon` is REQUIRED here, unlike on /api/recommendations: a quote with
	 * no stated round trip would be priced under whichever window the server
	 * happened to default to, and the caller would never know. Omit it and the
	 * server answers 422, which also surfaces as onFailure.
	 */
	public void fetchQuote(int itemId, int horizonMinutes, ItemQuoteCallback callback)
	{
		HttpUrl url = HttpUrl.parse(baseUrl() + "/api/quote/" + itemId).newBuilder()
			.addQueryParameter("horizon", Integer.toString(horizonMinutes))
			.build();
		Request request = new Request.Builder()
			.url(url)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody body = r.body())
				{
					if (!r.isSuccessful() || body == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess(gson.fromJson(body.string(), ItemQuote.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	/**
	 * Sends one durable, cross-offer observation batch. The response is the
	 * outbox commit acknowledgement, so a missing body, malformed JSON,
	 * mismatched batch ID, or missing response list is a transport failure:
	 * callers must retain every event and retry it later.
	 */
	public void pushOfferObservations(OfferObservation.Batch batch, PushOfferObservationsCallback callback)
	{
		RequestBody body = RequestBody.create(MediaType.get("application/json; charset=utf-8"), gson.toJson(batch));
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/offer-observations")
			.post(body)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody responseBody = r.body())
				{
					if (!r.isSuccessful() || responseBody == null)
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					OfferObservation.BatchResponse parsed = gson.fromJson(responseBody.string(), OfferObservation.BatchResponse.class);
					if (parsed == null || !batch.batchId.equals(parsed.batchId)
						|| parsed.acknowledgedEventIds == null || parsed.rejectedEvents == null)
					{
						callback.onFailure(new IOException("Invalid observation acknowledgement"));
						return;
					}
					for (String eventId : parsed.acknowledgedEventIds)
					{
						if (eventId == null || eventId.isBlank())
						{
							callback.onFailure(new IOException("Invalid observation acknowledgement event ID"));
							return;
						}
					}
					for (OfferObservation.RejectedEvent rejected : parsed.rejectedEvents)
					{
						if (rejected == null || rejected.eventId == null || rejected.eventId.isBlank()
							|| rejected.reason == null || rejected.reason.isBlank())
						{
							callback.onFailure(new IOException("Invalid rejected observation acknowledgement"));
							return;
						}
					}
					callback.onSuccess(parsed);
				}
				catch (RuntimeException e)
				{
					callback.onFailure(new IOException("Unreadable observation acknowledgement", e));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
	}

	public interface TaxConfigCallback
	{
		void onSuccess(TaxConfig taxConfig);

		void onFailure(IOException e);
	}

	public interface LastBuyPriceCallback
	{
		void onSuccess(LastBuyPrice lastBuyPrice);

		void onFailure(IOException e);
	}

	public interface RecommendationsCallback
	{
		void onSuccess(LiveShortlist recommendations);

		void onFailure(IOException e);
	}

	public interface FlipStatsCallback
	{
		void onSuccess(FlipStats flipStats);

		void onFailure(IOException e);
	}

	public interface ItemQuoteCallback
	{
		void onSuccess(ItemQuote itemQuote);

		void onFailure(IOException e);
	}

	public interface PushOfferObservationsCallback
	{
		void onSuccess(OfferObservation.BatchResponse response);

		void onFailure(IOException e);
	}

	/**
	 * Posts one operator decision (accept/skip) to POST /api/decisions --
	 * Change 7 of plans/done/2026_08_22-recommendation-query-layer.md, "Record what the
	 * operator does". buy/sell/qty/netUnit must be the numbers that were
	 * actually on screen at the moment of the choice (see
	 * RecommendationSession.PendingDecision, which resolves them), not
	 * numbers re-fetched afterward -- the whole point of this endpoint is to
	 * record what the operator actually saw. Fire-and-forget like every
	 * other call in this class: the caller (DecisionReporter) only ever logs
	 * a failure, it never blocks or retries, so a server hiccup here can
	 * never stall the recommendations panel.
	 */
	public void postDecision(long runId, int itemId, String action, int buy, int sell, int qty, double netUnit, PostDecisionCallback callback)
	{
		RequestBody body = RequestBody.create(
			MediaType.get("application/json; charset=utf-8"), gson.toJson(new DecisionRequest(runId, itemId, action, buy, sell, qty, netUnit, UUID.randomUUID().toString())));
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/decisions")
			.post(body)
			.build();

		httpClient.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				callback.onFailure(e);
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				try (Response r = response; ResponseBody ignored = r.body())
				{
					if (!r.isSuccessful())
					{
						callback.onFailure(new IOException("Unexpected response: " + r.code()));
						return;
					}
					callback.onSuccess();
				}
			}
		});
	}

	public interface PostDecisionCallback
	{
		void onSuccess();

		void onFailure(IOException e);
	}

	/** The Gson-serialized body shape POST /api/decisions expects (internal/tradelog/web/decisions.go's handleDecisions). */
	private static final class DecisionRequest
	{
		@SerializedName("run_id")
		final long runId;
		@SerializedName("item_id")
		final int itemId;
		final String action;
		final int buy;
		final int sell;
		final int qty;
		@SerializedName("net_unit")
		final double netUnit;
		@SerializedName("decision_id")
		final String decisionId;

		DecisionRequest(long runId, int itemId, String action, int buy, int sell, int qty, double netUnit, String decisionId)
		{
			this.runId = runId;
			this.itemId = itemId;
			this.action = action;
			this.buy = buy;
			this.sell = sell;
			this.qty = qty;
			this.netUnit = netUnit;
			this.decisionId = decisionId;
		}
	}
}
