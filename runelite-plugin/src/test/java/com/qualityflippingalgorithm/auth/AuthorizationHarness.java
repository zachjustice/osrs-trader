package com.qualityflippingalgorithm.auth;

import com.sun.net.httpserver.HttpContext;
import com.sun.net.httpserver.HttpHandler;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.SocketTimeoutException;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.Executor;
import java.util.function.Consumer;
import okhttp3.HttpUrl;

/**
 * Every outside dependency of {@link BrowserAuthorization}, scripted: a
 * scheduler and Browser launcher the test fires by hand, a token exchanger
 * that answers when told, a clock that moves when told, and a Linked device
 * hint store backed by a map. Only the loopback listener is real, so the
 * callback is exercised over actual sockets.
 */
final class AuthorizationHarness
{
	static final String ORIGIN = "https://flip.example";
	static final String DEVICE_ID = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";

	/** Keeps real HTTP behavior but runs scripted work during listener shutdown. */
	static final class StopHookServer extends HttpServer
	{
		private final HttpServer delegate;
		private final Runnable afterStop;

		StopHookServer(HttpServer delegate, Runnable afterStop)
		{
			this.delegate = delegate;
			this.afterStop = afterStop;
		}

		@Override
		public void bind(InetSocketAddress address, int backlog) throws IOException
		{
			delegate.bind(address, backlog);
		}

		@Override
		public void start()
		{
			delegate.start();
		}

		@Override
		public void setExecutor(Executor executor)
		{
			delegate.setExecutor(executor);
		}

		@Override
		public Executor getExecutor()
		{
			return delegate.getExecutor();
		}

		@Override
		public void stop(int delay)
		{
			delegate.stop(delay);
			afterStop.run();
		}

		@Override
		public HttpContext createContext(String path, HttpHandler handler)
		{
			return delegate.createContext(path, handler);
		}

		@Override
		public HttpContext createContext(String path)
		{
			return delegate.createContext(path);
		}

		@Override
		public void removeContext(String path)
		{
			delegate.removeContext(path);
		}

		@Override
		public void removeContext(HttpContext context)
		{
			delegate.removeContext(context);
		}

		@Override
		public InetSocketAddress getAddress()
		{
			return delegate.getAddress();
		}
	}

	/** Runs scheduled work only when the test says so. */
	static final class ManualScheduler implements Scheduler
	{
		final List<Duration> delays = new ArrayList<>();
		final List<Runnable> tasks = new ArrayList<>();
		final List<Boolean> cancelled = new ArrayList<>();

		@Override
		public Cancellable schedule(Runnable task, Duration delay)
		{
			int index = tasks.size();
			delays.add(delay);
			tasks.add(task);
			cancelled.add(false);
			return () -> cancelled.set(index, true);
		}

		/** Fires the most recently scheduled task, as its deadline passing would, unless cancelled. */
		void fireLast()
		{
			int index = tasks.size() - 1;
			if (!cancelled.get(index))
			{
				tasks.get(index).run();
			}
		}

		/** Fires a specific task even if it was cancelled, as a race the cancel lost would. */
		void forceFire(int index)
		{
			tasks.get(index).run();
		}
	}

	/** Records the Browser opens; can be told to fail. */
	static final class FakeBrowser implements BrowserLauncher
	{
		final List<String> opened = new CopyOnWriteArrayList<>();
		volatile boolean fail;

		@Override
		public void open(String url)
		{
			if (fail)
			{
				throw new IllegalStateException("no browser");
			}
			opened.add(url);
		}
	}

	/** A launcher executor that holds the work until the test runs it. */
	static final class ManualExecutor implements java.util.concurrent.Executor
	{
		final List<Runnable> queued = new ArrayList<>();

		@Override
		public void execute(Runnable command)
		{
			queued.add(command);
		}

		void runAll()
		{
			List<Runnable> copy = new ArrayList<>(queued);
			queued.clear();
			copy.forEach(Runnable::run);
		}
	}

	/** Answers an exchange only when the test calls {@link #succeed} or {@link #fail}. */
	static final class FakeExchanger implements TokenExchanger
	{
		final List<Grant> grants = new CopyOnWriteArrayList<>();
		final List<HttpUrl> origins = new CopyOnWriteArrayList<>();
		final List<Result> results = new CopyOnWriteArrayList<>();
		final List<Boolean> cancelled = new CopyOnWriteArrayList<>();

		@Override
		public Scheduler.Cancellable exchange(HttpUrl origin, Grant grant, Result result)
		{
			int index = grants.size();
			origins.add(origin);
			grants.add(grant);
			results.add(result);
			cancelled.add(false);
			synchronized (this)
			{
				notifyAll();
			}
			return () -> cancelled.set(index, true);
		}

		void succeed(int index, String token, long expiresIn)
		{
			results.get(index).onToken(new AccessToken(token, expiresIn, "recommendations:read"));
		}

		void fail(int index)
		{
			results.get(index).onFailure("rejected");
		}
	}

	static final class MovableClock extends Clock
	{
		long now = 1_700_000_000_000L;

		@Override
		public ZoneOffset getZone()
		{
			return ZoneOffset.UTC;
		}

		@Override
		public Clock withZone(java.time.ZoneId zone)
		{
			return this;
		}

		@Override
		public Instant instant()
		{
			return Instant.ofEpochMilli(now);
		}
	}

	final ManualScheduler scheduler = new ManualScheduler();
	final FakeBrowser browser = new FakeBrowser();
	final FakeExchanger exchanger = new FakeExchanger();
	final MovableClock clock = new MovableClock();
	final Map<String, String> storage = new HashMap<>();
	final List<AuthorizationStatus> statuses = new CopyOnWriteArrayList<>();
	/** Statuses whose payload does not fit their phase; see {@link #payloadMismatch}. */
	final List<String> payloadMismatches = new CopyOnWriteArrayList<>();
	final List<InetAddress> bound = new CopyOnWriteArrayList<>();
	final BrowserAuthorization.Parts parts = new BrowserAuthorization.Parts();
	final LinkedDeviceHints hints = new LinkedDeviceHints(new LinkedDeviceHints.Storage()
	{
		@Override
		public String get(String key)
		{
			return storage.get(key);
		}

		@Override
		public void set(String key, String value)
		{
			storage.put(key, value);
		}

		@Override
		public void unset(String key)
		{
			storage.remove(key);
		}
	});

	AuthorizationHarness()
	{
		CallbackListener.Binder real = parts.binder;
		parts.binder = address -> {
			bound.add(address);
			return real.bind(address);
		};
		parts.browser = browser;
		parts.io = Runnable::run;
		parts.scheduler = scheduler;
		parts.exchanger = exchanger;
		parts.clock = clock;
		parts.hints = hints;
	}

	BrowserAuthorization build(Consumer<AuthorizationStatus> extra)
	{
		return new BrowserAuthorization(parts, "Test PC", status -> {
			String mismatch = payloadMismatch(status);
			if (mismatch != null)
			{
				payloadMismatches.add(mismatch);
			}
			statuses.add(status);
			synchronized (statuses)
			{
				statuses.notifyAll();
			}
			extra.accept(status);
		});
	}

	BrowserAuthorization build()
	{
		return build(status -> {
		});
	}

	/**
	 * Waits (on a monitor, not a sleep) until a status with {@code phase} has been
	 * delivered. Listener threads finish their work after the HTTP response is
	 * written, so a test that just made a request waits here before asserting.
	 */
	AuthorizationStatus await(AuthorizationStatus.Phase phase) throws InterruptedException
	{
		if (phase == AuthorizationStatus.Phase.EXCHANGING)
		{
			// The status goes out just before the exchange starts; wait for both.
			synchronized (exchanger)
			{
				long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
				while (exchanger.grants.isEmpty() && System.nanoTime() < giveUp)
				{
					exchanger.wait(100);
				}
			}
		}
		long giveUp = System.nanoTime() + Duration.ofSeconds(20).toNanos();
		synchronized (statuses)
		{
			while (true)
			{
				for (AuthorizationStatus status : statuses)
				{
					if (status.phase() == phase)
					{
						return status;
					}
				}
				long left = giveUp - System.nanoTime();
				if (left <= 0)
				{
					throw new AssertionError("no " + phase + " status; saw " + statuses);
				}
				statuses.wait(Math.max(1, left / 1_000_000));
			}
		}
	}

	/**
	 * Why {@code status} breaks the payload its phase promises, or null when it
	 * fits: only AWAITING_BROWSER carries a URL and only AUTHORIZED a token, and
	 * every phase but BIND_FAILED belongs to an attempt.
	 */
	static String payloadMismatch(AuthorizationStatus status)
	{
		AuthorizationStatus.Phase phase = status.phase();
		boolean awaiting = phase == AuthorizationStatus.Phase.AWAITING_BROWSER;
		boolean authorized = phase == AuthorizationStatus.Phase.AUTHORIZED;
		if ((phase == AuthorizationStatus.Phase.BIND_FAILED) != (status.attempt() == 0))
		{
			return phase + " with attempt " + status.attempt();
		}
		if (awaiting != (status.copyableUrl() != null && !status.copyableUrl().isEmpty()))
		{
			return phase + (awaiting ? " without" : " with") + " a copyable URL";
		}
		if (authorized != (status.token() != null))
		{
			return phase + (authorized ? " without" : " with") + " a token";
		}
		return null;
	}

	AuthorizationStatus last()
	{
		return statuses.get(statuses.size() - 1);
	}

	AuthorizationStatus.Phase lastPhase()
	{
		return last().phase();
	}

	/** The query parameters of the most recently opened authorization URL. */
	Map<String, String> authorizationParams()
	{
		return params(browser.opened.get(browser.opened.size() - 1));
	}

	static Map<String, String> params(String url)
	{
		HttpUrl parsed = HttpUrl.parse(url);
		Map<String, String> out = new HashMap<>();
		for (String name : parsed.queryParameterNames())
		{
			out.put(name, parsed.queryParameter(name));
		}
		return out;
	}

	/** One real HTTP request to the listener; returns the status code. */
	static int get(String redirectUri, String pathAndQuery) throws IOException
	{
		return request("GET", redirectUri, pathAndQuery);
	}

	static int request(String method, String redirectUri, String pathAndQuery) throws IOException
	{
		return response(method, redirectUri, pathAndQuery).status;
	}

	static String body(String redirectUri, String pathAndQuery) throws IOException
	{
		return new String(response("GET", redirectUri, pathAndQuery).body, StandardCharsets.UTF_8);
	}

	private static final class Response
	{
		final int status;
		final byte[] body;

		Response(int status, byte[] body)
		{
			this.status = status;
			this.body = body;
		}
	}

	private static Response response(String method, String redirectUri, String pathAndQuery) throws IOException
	{
		URI base = URI.create(redirectUri);
		HttpURLConnection connection = (HttpURLConnection) new java.net.URL(
			"http://" + base.getHost() + ":" + base.getPort() + pathAndQuery).openConnection();
		connection.setRequestMethod(method);
		connection.setInstanceFollowRedirects(false);
		connection.setUseCaches(false);
		connection.setConnectTimeout(5_000);
		connection.setReadTimeout(5_000);
		String phase = "connecting";
		try
		{
			connection.connect();
			phase = "waiting for response headers";
			int code = connection.getResponseCode();
			phase = "reading response body";
			try (InputStream body = code >= 400 ? connection.getErrorStream() : connection.getInputStream())
			{
				return new Response(code, body == null ? new byte[0] : body.readAllBytes());
			}
		}
		catch (SocketTimeoutException timeout)
		{
			// A timed-out caller is a test failure, even in tests that permit
			// connection refusal. Never include the callback URL or query.
			throw new AssertionError("Callback timed out while " + phase);
		}
		finally
		{
			connection.disconnect();
		}
	}

	/** True when something still accepts connections at the redirect URI's host and port. */
	static boolean accepting(String redirectUri)
	{
		URI base = URI.create(redirectUri);
		try (java.net.Socket socket = new java.net.Socket())
		{
			socket.connect(new java.net.InetSocketAddress(InetAddress.getByName(base.getHost()), base.getPort()), 2000);
			return true;
		}
		catch (IOException e)
		{
			return false;
		}
	}

	static String enc(String value)
	{
		return java.net.URLEncoder.encode(value, StandardCharsets.UTF_8);
	}
}
