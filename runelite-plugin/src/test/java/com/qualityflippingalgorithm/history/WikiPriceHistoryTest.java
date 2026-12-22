package com.qualityflippingalgorithm.history;

import com.google.gson.Gson;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.io.InputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.TimeUnit;
import okhttp3.Cookie;
import okhttp3.CookieJar;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;
import org.junit.After;
import org.junit.Before;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;

public class WikiPriceHistoryTest
{
	private static final long END = 1_700_006_400L;
	private static final long START = END - 24 * 60 * 60;

	private HttpServer server;
	private OkHttpClient client;
	private WikiPriceHistory wiki;
	private final List<Map<String, List<String>>> headers = new CopyOnWriteArrayList<>();
	private final List<String> targets = new CopyOnWriteArrayList<>();
	private volatile int status = 200;
	private volatile String reply;

	@Before
	public void setUp() throws IOException
	{
		reply = fixture("wiki-timeseries-5m.json");
		server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
		server.createContext("/", exchange -> {
			Map<String, List<String>> seen = new TreeMap<>(String.CASE_INSENSITIVE_ORDER);
			seen.putAll(exchange.getRequestHeaders());
			headers.add(seen);
			targets.add(exchange.getRequestURI().toString());
			byte[] body = reply.getBytes(StandardCharsets.UTF_8);
			exchange.sendResponseHeaders(status, body.length);
			exchange.getResponseBody().write(body);
			exchange.close();
		});
		server.start();
		// A client that would send a stored cookie if the request let it.
		client = new OkHttpClient.Builder().cookieJar(new CookieJar()
		{
			@Override
			public void saveFromResponse(HttpUrl url, List<Cookie> cookies)
			{
			}

			@Override
			public List<Cookie> loadForRequest(HttpUrl url)
			{
				return Collections.singletonList(new Cookie.Builder().name("session").value("qfa").domain(url.host()).build());
			}
		}).build();
		HttpUrl base = HttpUrl.parse("http://127.0.0.1:" + server.getAddress().getPort() + "/api/v1/osrs/");
		wiki = new WikiPriceHistory(client, new Gson(), base);
	}

	@After
	public void tearDown()
	{
		server.stop(0);
		client.dispatcher().executorService().shutdownNow();
		client.connectionPool().evictAll();
	}

	private static String fixture(String name) throws IOException
	{
		try (InputStream in = WikiPriceHistoryTest.class.getResourceAsStream("/history/" + name))
		{
			return new String(in.readAllBytes(), StandardCharsets.UTF_8);
		}
	}

	private PriceSnapshot fetch() throws Exception
	{
		CompletableFuture<PriceSnapshot> done = new CompletableFuture<>();
		wiki.fetch(4151, PriceHistoryRange.DAY, START, END, done::complete);
		return done.get(10, TimeUnit.SECONDS);
	}

	@Test
	public void eachWindowRequestsItsWikiAveragesAndTrimsBeforePlotting() throws Exception
	{
		PriceHistoryRange[] ranges = PriceHistoryRange.values();
		long[] durations = {86400, 604800, 2592000, 31536000};
		long[] steps = {300, 3600, 21600, 86400};
		String[] timesteps = {"5m", "1h", "6h", "24h"};
		for (int i = 0; i < ranges.length; i++)
		{
			long start = END - durations[i];
			reply = "{\"data\":["
				+ "{\"timestamp\":" + (start - 1) + ",\"avgHighPrice\":99999999},"
				+ "{\"timestamp\":" + (start + durations[i] / 2) + ",\"avgHighPrice\":200,\"avgLowPrice\":100},"
				+ "{\"timestamp\":" + (END + 1) + ",\"avgLowPrice\":99999999}]}";
			CompletableFuture<PriceSnapshot> done = new CompletableFuture<>();
			wiki.fetch(4151, ranges[i], start, END, done::complete);
			PriceSnapshot snapshot = done.get(10, TimeUnit.SECONDS);
			assertEquals("/api/v1/osrs/timeseries?timestep=" + timesteps[i] + "&id=4151", targets.get(i));
			assertEquals(steps[i], snapshot.stepSec);
			assertEquals(start, snapshot.startSec);
			assertEquals(END, snapshot.endSec);
			PriceHistoryPlot plot = PriceHistoryPlot.of(new java.awt.Rectangle(0, 0, 100, 120), snapshot);
			assertEquals(0.0, plot.x(start), 0.0);
			assertEquals(100.0, plot.x(END), 0.0);
			assertEquals(10.0, plot.y(200), 0.0);
			assertEquals(110.0, plot.y(100), 0.0);
			assertEquals(Integer.valueOf(200), plot.hover(50, 60).high);
		}
	}

	@Test
	public void requestsFiveMinuteAveragesForTheItemWithNoCredentialOrCookie() throws Exception
	{
		fetch();

		assertEquals(Collections.singletonList("/api/v1/osrs/timeseries?timestep=5m&id=4151"), targets);
		Map<String, List<String>> sent = headers.get(0);
		assertEquals(Collections.singletonList("QFA RuneLite price history (https://github.com/zachjustice/quality-flipping-algorithm)"),
			sent.get("User-Agent"));
		assertFalse(sent.containsKey("Authorization"));
		assertFalse(sent.containsKey("Cookie"));
	}

	@Test
	public void keepsTheTrailingDayWithEachSidesGaps() throws Exception
	{
		PriceSnapshot snapshot = fetch();

		assertEquals(PriceSnapshot.Outcome.TRADES, snapshot.outcome);
		assertEquals(START, snapshot.startSec);
		assertEquals(END, snapshot.endSec);
		assertEquals("the interval before the window is dropped", 4, snapshot.points.size());
		PricePoint first = snapshot.points.get(0);
		assertEquals(START, first.timestampSec);
		assertEquals(Integer.valueOf(1510), first.high);
		assertEquals(Integer.valueOf(1490), first.low);
		assertNull(snapshot.points.get(1).high);
		assertEquals(Integer.valueOf(1488), snapshot.points.get(1).low);
		assertEquals(Integer.valueOf(1525), snapshot.points.get(2).high);
		assertNull(snapshot.points.get(2).low);
		assertEquals(END, snapshot.points.get(3).timestampSec);
	}

	@Test
	public void bothSidesEmptyInsideTheWindowIsNoTrades() throws Exception
	{
		reply = fixture("wiki-timeseries-5m-no-trades.json");

		assertEquals(PriceSnapshot.Outcome.NO_TRADES, fetch().outcome);
	}

	@Test
	public void errorsAndMalformedRepliesAreUnavailable() throws Exception
	{
		status = 500;
		assertEquals(PriceSnapshot.Outcome.UNAVAILABLE, fetch().outcome);

		status = 200;
		reply = "<html>rate limited</html>";
		assertEquals(PriceSnapshot.Outcome.UNAVAILABLE, fetch().outcome);

		reply = "{\"error\":\"unknown item\"}";
		assertEquals(PriceSnapshot.Outcome.UNAVAILABLE, fetch().outcome);
	}

	@Test
	public void anUnreachableWikiIsUnavailable() throws Exception
	{
		server.stop(0);

		PriceSnapshot snapshot = fetch();
		assertEquals(PriceSnapshot.Outcome.UNAVAILABLE, snapshot.outcome);
		assertEquals("the failed window keeps its fixed axis", END, snapshot.endSec);
	}
}
