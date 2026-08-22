package com.flipcopilot.api;

import com.flipcopilot.FlipCopilotConfig;
import com.flipcopilot.offers.OfferHistoryWal;
import com.google.gson.Gson;
import java.io.IOException;
import java.util.Collections;
import java.util.List;
import javax.inject.Inject;
import okhttp3.Call;
import okhttp3.Callback;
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

	public void fetchLiveShortlist(LiveShortlistCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/live-shortlist")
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
					callback.onSuccess(gson.fromJson(body.string(), LiveShortlist.class));
				}
				catch (IOException e)
				{
					callback.onFailure(e);
				}
			}
		});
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

	/** No callback for a 404 (unknown item id) or 503 (server has no config loaded) -- both surface as onFailure. */
	public void fetchQuote(int itemId, ItemQuoteCallback callback)
	{
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/quote/" + itemId)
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
	 * Pushes a batch of finished offer events to the server as they happen
	 * (see {@code com.flipcopilot.offers.OfferPusher}), instead of relying on
	 * `POST /api/import` re-scanning the plugin's JSON dump on a delay. The
	 * batch is Gson-serialized directly -- {@link OfferHistoryWal.Entry}'s
	 * shape already matches the JSON array `/api/offers` expects, so no
	 * separate request DTO is needed. The response body ({@code {"accepted":
	 * N}}) is intentionally not parsed; nothing consumes it yet.
	 */
	public void pushOffers(List<OfferHistoryWal.Entry> batch, PushOffersCallback callback)
	{
		RequestBody body = RequestBody.create(MediaType.get("application/json; charset=utf-8"), gson.toJson(batch));
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/offers")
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

	public interface LiveShortlistCallback
	{
		void onSuccess(LiveShortlist liveShortlist);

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

	/**
	 * Pushes the operator's real, currently-spendable gold (coins in the
	 * inventory) so the server's live shortlist sizes against it instead of
	 * the static `available_gold` config ceiling -- see
	 * {@code FlipCopilotPlugin.reportGoldIfChanged} and the server-side
	 * `POST /api/gold` doc comment (flip/tradelog/web.py) for why this
	 * REPLACES rather than adjusts that ceiling.
	 */
	public void pushGold(int gold, PushGoldCallback callback)
	{
		RequestBody body = RequestBody.create(
			MediaType.get("application/json; charset=utf-8"), gson.toJson(Collections.singletonMap("gold", gold)));
		Request request = new Request.Builder()
			.url(baseUrl() + "/api/gold")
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

	public interface PushOffersCallback
	{
		void onSuccess();

		void onFailure(IOException e);
	}

	public interface PushGoldCallback
	{
		void onSuccess();

		void onFailure(IOException e);
	}
}
