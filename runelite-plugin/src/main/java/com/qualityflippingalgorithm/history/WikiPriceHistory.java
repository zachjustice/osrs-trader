package com.qualityflippingalgorithm.history;

import com.google.gson.Gson;
import com.google.gson.JsonParseException;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.function.Consumer;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.CookieJar;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;
import okhttp3.ResponseBody;

/**
 * Public range-specific averages straight from the OSRS Wiki (ADR 0022), so the
 * graph works without a QFA connection, plan or free suggestions. The
 * request carries only the item id: no QFA credential, no cookie and no
 * Character data. Any failure becomes History unavailable; there is no
 * retry, because a snapshot is loaded once per range per offer view.
 */
@Singleton
public class WikiPriceHistory implements PriceHistorySource
{
	static final HttpUrl WIKI_PRICES = HttpUrl.parse("https://prices.runescape.wiki/api/v1/osrs/");
	// The timeseries reply holds 365 intervals, a little over a day at 5m.
	private static final long MAX_BODY_BYTES = 1 << 20;

	private final OkHttpClient client;
	private final Gson gson;
	private final HttpUrl base;

	@Inject
	public WikiPriceHistory(OkHttpClient httpClient, Gson gson)
	{
		this(httpClient, gson, WIKI_PRICES);
	}

	WikiPriceHistory(OkHttpClient httpClient, Gson gson, HttpUrl base)
	{
		this.client = httpClient.newBuilder()
			.cookieJar(CookieJar.NO_COOKIES)
			.followRedirects(false)
			.followSslRedirects(false)
			.build();
		this.gson = gson;
		this.base = base;
	}

	@Override
	public void fetch(int itemId, PriceHistoryRange range, long startSec, long endSec, Consumer<PriceSnapshot> done)
	{
		HttpUrl url = base.newBuilder()
			.addPathSegment("timeseries")
			.addQueryParameter("timestep", range.timestep)
			.addQueryParameter("id", Integer.toString(itemId))
			.build();
		Request request = new Request.Builder().url(url)
			.header("Accept", "application/json")
			.header("User-Agent", "QFA RuneLite price history (https://github.com/zachjustice/quality-flipping-algorithm)")
			.build();
		client.newCall(request).enqueue(new Callback()
		{
			@Override
			public void onFailure(Call call, IOException e)
			{
				done.accept(PriceSnapshot.unavailable(startSec, endSec, range.stepSec));
			}

			@Override
			public void onResponse(Call call, Response response)
			{
				PriceSnapshot snapshot = null;
				try (Response r = response; ResponseBody body = r.body())
				{
					if (r.code() == 200 && body != null)
					{
						snapshot = parse(r.peekBody(MAX_BODY_BYTES).string(), range, startSec, endSec);
					}
				}
				catch (IOException e)
				{
					snapshot = null;
				}
				done.accept(snapshot != null ? snapshot : PriceSnapshot.unavailable(startSec, endSec, range.stepSec));
			}
		});
	}

	/** Null when the reply is not a timeseries. */
	@Nullable
	PriceSnapshot parse(String json, PriceHistoryRange range, long startSec, long endSec)
	{
		Timeseries reply;
		try
		{
			reply = gson.fromJson(json, Timeseries.class);
		}
		catch (JsonParseException e)
		{
			return null;
		}
		if (reply == null || reply.data == null)
		{
			return null;
		}
		List<PricePoint> points = new ArrayList<>();
		for (Interval interval : reply.data)
		{
			if (interval != null && interval.timestamp != null)
			{
				points.add(new PricePoint(interval.timestamp, price(interval.avgHighPrice), price(interval.avgLowPrice)));
			}
		}
		return PriceSnapshot.of(startSec, endSec, range.stepSec, points);
	}

	@Nullable
	private static Integer price(@Nullable Integer value)
	{
		return value != null && value > 0 ? value : null;
	}

	private static final class Timeseries
	{
		List<Interval> data;
	}

	private static final class Interval
	{
		Long timestamp;
		Integer avgHighPrice;
		Integer avgLowPrice;
	}
}
