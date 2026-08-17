package com.flipcopilot.api;

import com.flipcopilot.FlipCopilotConfig;
import com.google.gson.Gson;
import java.io.IOException;
import javax.inject.Inject;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.OkHttpClient;
import okhttp3.Request;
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
}
