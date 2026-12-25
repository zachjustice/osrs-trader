package com.qualityflippingalgorithm.auth;

import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.google.gson.Gson;
import com.google.gson.JsonElement;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.io.UncheckedIOException;
import java.net.InetSocketAddress;
import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.time.Duration;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Properties;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.ConcurrentLinkedQueue;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.function.Function;
import java.util.function.Predicate;
import net.runelite.client.util.Filepath;
import okhttp3.OkHttpClient;

/**
 * The integration harness for {@link PluginSession}: a scripted loopback HTTP
 * server speaking {@code POST /api/auth/token} (real form decoding, and by
 * default both grants with the server's rotation and reuse rules) and
 * {@code GET /api/me} (real JSON), the real loopback listener, the real OkHttp
 * exchange, refresh and identity read, the Linked device hint in a durable file
 * and the saved connections in a real private directory beside it, and
 * everything that would otherwise need a wall clock -- the work, storage and
 * Sidebar executors, the scheduler, the clock and the Browser -- under the
 * test's hand. Nothing sleeps: waits are on queues and monitors.
 */
final class SessionHarness implements AutoCloseable
{
	static final String DEVICE_A = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";
	static final String DEVICE_B = "0b9e5d1c-3f2a-4c7d-8e61-5a4b3c2d1e0f";
	static final long LIFETIME_SECONDS = 3_600;
	/**
	 * The Character detection resolved for the game login every Portfolio test
	 * runs under; the Offer Tracker tests record its evidence as "Character A".
	 */
	static final DetectedCharacter CHARACTER =
		new DetectedCharacter("3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93", "Character A");
	private static final String CHARACTER_PREFIX = "/api/characters/";
	private static final Duration WAIT = Duration.ofSeconds(20);

	/**
	 * Counts every task an executor accepts and every request the server reads.
	 * A wait takes a {@link #mark} before it looks, then blocks until the count
	 * has moved past it, so work that lands between the look and the block is
	 * never missed and nothing polls. One count serves all harnesses in the JVM;
	 * an unrelated ping only runs a wait's loop once more.
	 */
	private static final class Activity
	{
		private long count;

		synchronized void ping()
		{
			count++;
			notifyAll();
		}

		synchronized long mark()
		{
			return count;
		}

		/** False when {@code giveUp} passed with nothing new since {@code mark}. */
		synchronized boolean awaitAfter(long mark, long giveUp) throws InterruptedException
		{
			while (count == mark)
			{
				long left = giveUp - System.nanoTime();
				if (left <= 0)
				{
					return false;
				}
				TimeUnit.NANOSECONDS.timedWait(this, left);
			}
			return true;
		}
	}

	private static final Activity ACTIVITY = new Activity();

	/** One request as the scripted server saw it. */
	static final class Seen
	{
		String method;
		String path;
		String query;
		String body;
		String authorization;
		String cookie;
		String csrfToken;
		String idempotencyKey;
		Map<String, String> form = new HashMap<>();
	}

	/** One scripted answer; {@code hold}, when set, keeps the response back until counted down. */
	static final class Reply
	{
		final int status;
		final String body;
		final Map<String, String> headers = new HashMap<>();
		CountDownLatch hold;
		/** Close the connection without answering, as a network failure or a lost response would. */
		boolean drop;

		Reply(int status, String body)
		{
			this.status = status;
			this.body = body;
		}

		static Reply dropped()
		{
			Reply reply = new Reply(0, "");
			reply.drop = true;
			return reply;
		}

		Reply header(String name, String value)
		{
			headers.put(name, value);
			return this;
		}
	}

	/** A scripted HTTP server on 127.0.0.1 with a reply queue per path and a default for each. */
	static final class ScriptedServer implements AutoCloseable
	{
		final HttpServer server;
		final ExecutorService threads = Executors.newCachedThreadPool();
		final List<Seen> seen = new CopyOnWriteArrayList<>();
		final Map<String, ConcurrentLinkedQueue<Reply>> scripts = new HashMap<>();
		final Map<String, Reply> defaults = new HashMap<>();
		final Map<String, Function<Seen, Reply>> responders = new HashMap<>();
		final AtomicInteger tokens = new AtomicInteger();
		/** The live refresh credential of each family the default token responder issued, by family. */
		final Map<String, String> liveRefresh = new java.util.concurrent.ConcurrentHashMap<>();
		/** Every consumed refresh credential, mapped to its family. */
		final Map<String, String> consumedRefresh = new java.util.concurrent.ConcurrentHashMap<>();
		/** What each rotation answered, by the credential it consumed: {request ID, successor, answer}. */
		final Map<String, String[]> recoveries = new java.util.concurrent.ConcurrentHashMap<>();
		/** Families the server revoked for reuse or a stale retry. */
		final java.util.Set<String> revokedFamilies = java.util.concurrent.ConcurrentHashMap.newKeySet();
		/** True once the 24-hour recovery window of every rotation has passed. */
		volatile boolean recoveryWindowOver;
		/** True once every recovered access credential has expired: recovery answers without one. */
		volatile boolean recoveredAccessExpired;
		private final java.security.SecureRandom random = new java.security.SecureRandom();

		ScriptedServer() throws IOException
		{
			server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
			server.setExecutor(threads);
			server.createContext("/", exchange -> {
				Seen request = new Seen();
				request.method = exchange.getRequestMethod();
				request.path = exchange.getRequestURI().getRawPath();
				request.query = exchange.getRequestURI().getRawQuery();
				try (InputStream in = exchange.getRequestBody())
				{
					request.body = new String(in.readAllBytes(), StandardCharsets.UTF_8);
				}
				request.authorization = exchange.getRequestHeaders().getFirst("Authorization");
				request.cookie = exchange.getRequestHeaders().getFirst("Cookie");
				request.csrfToken = exchange.getRequestHeaders().getFirst("X-CSRF-Token");
				request.idempotencyKey = exchange.getRequestHeaders().getFirst("Idempotency-Key");
				if (!request.body.isEmpty() && "application/x-www-form-urlencoded".equals(
					exchange.getRequestHeaders().getFirst("Content-Type")))
				{
					for (String pair : request.body.split("&"))
					{
						String[] kv = pair.split("=", 2);
						request.form.put(URLDecoder.decode(kv[0], StandardCharsets.UTF_8),
							kv.length < 2 ? "" : URLDecoder.decode(kv[1], StandardCharsets.UTF_8));
					}
				}
				// Seen only once the responder has run, so a test that waits on the request also
				// finds what the server did with it; a held reply is still held after this.
				Reply reply = next(request);
				seen.add(request);
				synchronized (seen)
				{
					seen.notifyAll();
				}
				ACTIVITY.ping();
				if (reply.hold != null)
				{
					try
					{
						reply.hold.await(WAIT.toMillis(), TimeUnit.MILLISECONDS);
					}
					catch (InterruptedException e)
					{
						Thread.currentThread().interrupt();
					}
				}
				if (reply.drop)
				{
					exchange.close();
					return;
				}
				String text = reply.body.contains("{token}")
					? reply.body.replace("{token}", "bearer-" + tokens.incrementAndGet()) : reply.body;
				text = servedFor(request.path, reply.status, text);
				byte[] body = text.getBytes(StandardCharsets.UTF_8);
				exchange.getResponseHeaders().set("Content-Type", "application/json");
				reply.headers.forEach((name, value) -> exchange.getResponseHeaders().set(name, value));
				exchange.sendResponseHeaders(reply.status, body.length == 0 ? -1 : body.length);
				try (OutputStream out = exchange.getResponseBody())
				{
					out.write(body);
				}
			});
			server.start();
		}

		String origin()
		{
			return "http://127.0.0.1:" + server.getAddress().getPort();
		}

		/**
		 * As the server does, a Portfolio 200 names the Character of its path.
		 * A scripted body that already names one (another, to test a mismatch)
		 * is sent as written.
		 */
		private static String servedFor(String path, int status, String body)
		{
			if (status != 200 || !path.startsWith(CHARACTER_PREFIX))
			{
				return body;
			}
			JsonElement parsed;
			try
			{
				parsed = new JsonParser().parse(body);
			}
			catch (RuntimeException notJson)
			{
				return body;
			}
			if (!parsed.isJsonObject() || parsed.getAsJsonObject().has("character_id"))
			{
				return body;
			}
			String characterId = path.substring(CHARACTER_PREFIX.length(), path.indexOf('/', CHARACTER_PREFIX.length()));
			JsonObject served = new JsonObject();
			served.addProperty("character_id", characterId);
			parsed.getAsJsonObject().entrySet().forEach(member -> served.add(member.getKey(), member.getValue()));
			return served.toString();
		}

		String newSecret()
		{
			byte[] raw = new byte[32];
			random.nextBytes(raw);
			return java.util.Base64.getUrlEncoder().withoutPadding().encodeToString(raw);
		}

		/**
		 * The token endpoint as the server answers it: a code grant starts a family
		 * with one refresh credential, a refresh of the live credential rotates it,
		 * a consumed one retried with its original request ID recovers the same
		 * answer while the successor is live and the window is open (without the
		 * access credential once {@link #recoveredAccessExpired}), and any other
		 * consumed or unknown one is invalid_grant (a consumed one ends its family).
		 */
		synchronized Reply token(Seen request)
		{
			String family;
			String requestId = request.form.get("refresh_request_id");
			if ("refresh_token".equals(request.form.get("grant_type")))
			{
				String presented = request.form.get("refresh_token");
				family = null;
				for (Map.Entry<String, String> live : liveRefresh.entrySet())
				{
					if (live.getValue().equals(presented))
					{
						family = live.getKey();
					}
				}
				if (family == null)
				{
					String reused = presented == null ? null : consumedRefresh.get(presented);
					String[] recovery = presented == null ? null : recoveries.get(presented);
					if (reused != null && !revokedFamilies.contains(reused) && recovery != null
						&& recovery[0].equals(requestId) && !recoveryWindowOver
						&& recovery[1].equals(liveRefresh.get(reused)))
					{
						return new Reply(200, recoveredAccessExpired
							? "{\"token_type\":\"Bearer\",\"scope\":\"recommendations:read decisions:write offers:write\","
								+ "\"refresh_token\":\"" + recovery[1] + "\"}"
							: recovery[2]);
					}
					if (reused != null)
					{
						liveRefresh.remove(reused);
						revokedFamilies.add(reused);
					}
					return new Reply(400, "{\"error\":\"invalid_grant\",\"error_description\":\"x\"}");
				}
				consumedRefresh.put(presented, family);
			}
			else
			{
				family = "family-" + (liveRefresh.size() + consumedRefresh.size() + 1) + "-" + newSecret();
			}
			String refresh = newSecret();
			liveRefresh.put(family, refresh);
			String answer = "{\"access_token\":\"bearer-" + tokens.incrementAndGet()
				+ "\",\"token_type\":\"Bearer\",\"expires_in\":" + LIFETIME_SECONDS
				+ ",\"scope\":\"recommendations:read decisions:write offers:write\",\"refresh_token\":\"" + refresh + "\"}";
			if ("refresh_token".equals(request.form.get("grant_type")))
			{
				recoveries.put(request.form.get("refresh_token"), new String[] {requestId, refresh, answer});
			}
			return new Reply(200, answer);
		}

		/**
		 * The revocation endpoint as the server answers it: a live or consumed
		 * refresh credential ends its own family, and every request, recognized
		 * or not, is the same empty 200.
		 */
		synchronized Reply revoke(Seen request)
		{
			String presented = request.form.get("token");
			String family = presented == null ? null : consumedRefresh.get(presented);
			for (Map.Entry<String, String> live : liveRefresh.entrySet())
			{
				if (live.getValue().equals(presented))
				{
					family = live.getKey();
				}
			}
			if (family != null)
			{
				liveRefresh.remove(family);
				revokedFamilies.add(family);
			}
			return new Reply(200, "");
		}

		/** A scripted reply first, then the path's responder, then its default. */
		synchronized Reply next(Seen request)
		{
			String path = request.path;
			ConcurrentLinkedQueue<Reply> queue = scripts.get(path);
			Reply scripted = queue == null ? null : queue.poll();
			if (scripted != null)
			{
				return scripted;
			}
			Function<Seen, Reply> responder = responders.get(path);
			if (responder != null)
			{
				return responder.apply(request);
			}
			Reply fallback = defaults.get(path);
			return fallback != null ? fallback : new Reply(404, "{\"detail\":\"not found\",\"code\":\"not_found\"}");
		}

		synchronized void script(String path, Reply reply)
		{
			scripts.computeIfAbsent(path, p -> new ConcurrentLinkedQueue<>()).add(reply);
		}

		synchronized void byDefault(String path, Reply reply)
		{
			defaults.put(path, reply);
		}

		/** Answers each unscripted request to {@code path} from what it carried. */
		synchronized void respond(String path, Function<Seen, Reply> responder)
		{
			responders.put(path, responder);
		}

		List<Seen> requests(String path)
		{
			List<Seen> matching = new ArrayList<>();
			for (Seen request : seen)
			{
				if (request.path.equals(path))
				{
					matching.add(request);
				}
			}
			return matching;
		}

		@Override
		public void close()
		{
			server.stop(0);
			threads.shutdownNow();
		}
	}

	/** Holds submitted work until the test runs it, so every hop is visible and ordered. */
	static final class QueueExecutor implements java.util.concurrent.Executor
	{
		final BlockingQueue<Runnable> queue = new LinkedBlockingQueue<>();
		volatile boolean running;
		/** Keeps queued tasks unrun, even in {@link SessionHarness#settle}, until cleared. */
		volatile boolean held;
		/** Refuses new tasks as a shut-down executor does. */
		volatile boolean rejecting;

		@Override
		public void execute(Runnable command)
		{
			if (rejecting)
			{
				throw new java.util.concurrent.RejectedExecutionException("shut down");
			}
			queue.add(command);
			ACTIVITY.ping();
		}

		/** Runs what is queued now and anything it queues in turn. */
		void runAll()
		{
			Runnable next;
			while ((next = queue.poll()) != null)
			{
				run(next);
			}
		}

		/** Waits for one task (an HTTP callback or listener hop that has not landed yet) and runs it. */
		boolean runNext(Duration wait) throws InterruptedException
		{
			Runnable next = queue.poll(wait.toMillis(), TimeUnit.MILLISECONDS);
			if (next == null)
			{
				return false;
			}
			run(next);
			return true;
		}

		private void run(Runnable task)
		{
			running = true;
			try
			{
				task.run();
			}
			finally
			{
				running = false;
			}
		}
	}

	/** RuneLite configuration stand-in: a properties file rewritten atomically on every change. */
	static final class FileStorage implements LinkedDeviceHints.Storage
	{
		final Path file;

		FileStorage(Path file)
		{
			this.file = file;
		}

		synchronized Properties load()
		{
			Properties properties = new Properties();
			if (Files.exists(file))
			{
				try (InputStream in = Files.newInputStream(file))
				{
					properties.load(in);
				}
				catch (IOException e)
				{
					throw new UncheckedIOException(e);
				}
			}
			return properties;
		}

		private synchronized void store(Properties properties)
		{
			try
			{
				Path temp = file.resolveSibling(file.getFileName() + ".tmp");
				try (OutputStream out = Files.newOutputStream(temp))
				{
					properties.store(out, null);
				}
				Files.move(temp, file, StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE);
			}
			catch (IOException e)
			{
				throw new UncheckedIOException(e);
			}
		}

		@Override
		public synchronized String get(String key)
		{
			return load().getProperty(key);
		}

		@Override
		public synchronized void set(String key, String value)
		{
			Properties properties = load();
			properties.setProperty(key, value);
			store(properties);
		}

		@Override
		public synchronized void unset(String key)
		{
			Properties properties = load();
			properties.remove(key);
			store(properties);
		}

		String contents()
		{
			try
			{
				return Files.exists(file) ? new String(Files.readAllBytes(file), StandardCharsets.UTF_8) : "";
			}
			catch (IOException e)
			{
				throw new UncheckedIOException(e);
			}
		}
	}

	final ScriptedServer server;
	/** False when another installation's harness owns the server and closes it. */
	private final boolean ownsServer;
	final QueueExecutor work = new QueueExecutor();
	final QueueExecutor ui = new QueueExecutor();
	final QueueExecutor storage = new QueueExecutor();
	/** The private saved-connection directory, beside the hint file and owned by this installation. */
	final Path connectionsDir;
	/** Fault injection for the saved-connection file; replace before {@link #start}. */
	volatile ConnectionStore.Faults faults = ConnectionStore.Faults.NONE;
	/** Every refresh the session sent. */
	final AtomicInteger refreshes = new AtomicInteger();
	/** Lock, write and delete stages and refreshes that ran on the storage executor, in order. */
	final List<String> onStorage = new CopyOnWriteArrayList<>();
	/** The same, run anywhere else: blocking file or network work that escaped the storage executor. */
	final List<String> offStorage = new CopyOnWriteArrayList<>();
	/** How long a saved-connection operation waits for the lock; replace before {@link #start}. */
	volatile java.time.Duration lockWait = SavedConnections.LOCK_WAIT;
	final AuthorizationHarness.ManualScheduler scheduler = new AuthorizationHarness.ManualScheduler();
	final AuthorizationHarness.MovableClock clock = new AuthorizationHarness.MovableClock();
	final AuthorizationHarness.FakeBrowser browser = new AuthorizationHarness.FakeBrowser();
	final FileStorage hintStorage;
	final LinkedDeviceHints hints;
	final OkHttpClient http;
	private final String externalOrigin;
	private Runnable beforeDelivery = () -> { };
	final List<SessionView> views = new CopyOnWriteArrayList<>();
	final List<Boolean> viewsOnUi = new CopyOnWriteArrayList<>();
	final List<java.net.InetAddress> bound = new CopyOnWriteArrayList<>();
	final AtomicInteger logoutStarts = new AtomicInteger();
	/** Every family revocation the session started with a refresh credential. */
	final AtomicInteger revokeStarts = new AtomicInteger();
	final AtomicInteger revokeEnds = new AtomicInteger();
	/** When true, the identity read cannot be called off, as if its reply won the race with a cancel. */
	volatile boolean identityIgnoresCancel;
	PluginSession session;

	SessionHarness(Path hintFile) throws IOException
	{
		this(hintFile, new ScriptedServer(), true);
	}

	/**
	 * Another installation of the Plugin on the same server: its own device
	 * hint file, executors and session. {@code /api/me} answers whichever
	 * device the server is scripted with when this one connects.
	 */
	SessionHarness(Path hintFile, ScriptedServer shared) throws IOException
	{
		this(hintFile, shared, false);
	}

	private SessionHarness(Path hintFile, ScriptedServer server, boolean ownsServer) throws IOException
	{
		this.server = server;
		this.ownsServer = ownsServer;
		this.externalOrigin = null;
		this.http = new OkHttpClient();
		hintStorage = new FileStorage(hintFile);
		hints = new LinkedDeviceHints(hintStorage);
		String name = hintFile.getFileName().toString();
		connectionsDir = hintFile.resolveSibling(name.substring(0, name.lastIndexOf('.') < 0 ? name.length()
			: name.lastIndexOf('.')) + ".connections");
		server.respond(OkHttpTokenExchange.TOKEN_PATH, server::token);
		server.respond(OkHttpTokenRevocation.REVOKE_PATH, server::revoke);
		server.byDefault(OkHttpIdentityCheck.ME_PATH, new Reply(200, me("u-1", "Op Alpha", "active", DEVICE_A)));
	}

	/** Drive the same session machinery against a separately managed compiled server. */
	SessionHarness(Path hintFile, String origin, OkHttpClient http)
	{
		this.server = null;
		this.ownsServer = false;
		this.externalOrigin = origin;
		this.http = http;
		hintStorage = new FileStorage(hintFile);
		hints = new LinkedDeviceHints(hintStorage);
		String name = hintFile.getFileName().toString();
		connectionsDir = hintFile.resolveSibling(name.substring(0, name.lastIndexOf('.') < 0 ? name.length()
			: name.lastIndexOf('.')) + ".connections");
	}

	/** {@code suffix} under {@link #CHARACTER}'s Portfolio, such as "/slots". */
	static String portfolio(String suffix)
	{
		return CHARACTER_PREFIX + CHARACTER.characterId() + suffix;
	}

	/** A transport for this harness's server that detection has already pointed at {@link #CHARACTER}. */
	FlipApiClient detectedApi()
	{
		FlipApiClient api = new FlipApiClient(http, new Gson());
		api.setDetectedCharacter(CHARACTER);
		return api;
	}

	static String me(String userId, String displayName, String status, String deviceId)
	{
		return "{\"user\":{\"user_id\":\"" + userId + "\",\"email\":\"op@example.com\",\"display_name\":\""
			+ displayName + "\",\"email_verified\":true,\"status\":\"" + status + "\",\"role\":\"user\"},"
			+ "\"auth_kind\":\"plugin\",\"device_id\":\"" + deviceId + "\"}";
	}

	String origin()
	{
		return externalOrigin == null ? server.origin() : externalOrigin;
	}

	/** Builds a session (as a fresh Plugin start would) and applies {@code origin} as the setting. */
	PluginSession start(String origin)
	{
		PluginSession.Parts parts = new PluginSession.Parts();
		CallbackListener.Binder real = parts.authorization.binder;
		parts.authorization.binder = address -> {
			bound.add(address);
			return real.bind(address);
		};
		parts.authorization.browser = browser;
		parts.authorization.exchanger = new OkHttpTokenExchange(http);
		OkHttpIdentityCheck check = new OkHttpIdentityCheck(http);
		parts.identity = (o, token, result) -> {
			Scheduler.Cancellable cancel = check.check(o, token, result);
			return () -> {
				if (!identityIgnoresCancel)
				{
					cancel.cancel();
				}
			};
		};
		OkHttpSessionLogout logout = new OkHttpSessionLogout(http);
		parts.ender = (o, token, result) -> {
			logoutStarts.incrementAndGet();
			return logout.end(o, token, result);
		};
		OkHttpTokenRevocation revocation = new OkHttpTokenRevocation(http);
		parts.revoker = (o, credential, result) -> {
			revokeStarts.incrementAndGet();
			return revocation.revoke(o, credential, new SessionEnder.Result()
			{
				@Override public void onEnded()
				{
					revokeEnds.incrementAndGet();
					result.onEnded();
				}
				@Override public void onUnconfirmed()
				{
					revokeEnds.incrementAndGet();
					result.onUnconfirmed();
				}
			});
		};
		parts.work = work;
		parts.ui = ui;
		parts.scheduler = scheduler;
		parts.clock = clock;
		parts.jitter = () -> 0.25;
		parts.hints = hints;
		OkHttpTokenRefresh refresh = new OkHttpTokenRefresh(http);
		parts.connections = new SavedConnections(new ConnectionStore(pluginPath(connectionsDir), null, stage -> {
			blocking(stage);
			faults.at(stage);
		}),
			(o, credential, requestId) -> {
				blocking("refresh");
				refreshes.incrementAndGet();
				return refresh.refresh(o, credential, requestId);
			}, new java.security.SecureRandom(), lockWait);
		parts.storage = storage;
		session = new PluginSession(parts, "Test PC", view -> {
			beforeDelivery.run();
			viewsOnUi.add(ui.running);
			views.add(view);
		});
		session.configure(ServerOrigin.parse(origin));
		settle();
		return session;
	}

	/** Hold the next listener call until shutdown actually contends with delivery. */
	void shutdownDuringDelivery(Runnable whileBlocked) throws InterruptedException
	{
		CountDownLatch started = new CountDownLatch(1);
		Thread shutdown = new Thread(() -> {
			started.countDown();
			session.shutdown();
		}, "session shutdown");
		beforeDelivery = () -> {
			shutdown.start();
			try
			{
				if (!started.await(WAIT.toMillis(), TimeUnit.MILLISECONDS))
				{
					throw new AssertionError("shutdown never started");
				}
			}
			catch (InterruptedException e)
			{
				Thread.currentThread().interrupt();
				throw new AssertionError(e);
			}
			// Entering a synchronized block has no callback. Only BLOCKED
			// proves contention, even when the worker was slow to start.
			long deadline = System.nanoTime() + WAIT.toNanos();
			while (shutdown.getState() != Thread.State.BLOCKED)
			{
				if (!shutdown.isAlive() || System.nanoTime() >= deadline)
				{
					throw new AssertionError("shutdown did not block during delivery");
				}
				Thread.onSpinWait();
			}
			whileBlocked.run();
		};
		try
		{
			if (!ui.runNext(WAIT))
			{
				throw new AssertionError("no snapshot queued for delivery");
			}
		}
		finally
		{
			beforeDelivery = () -> { };
			shutdown.join(WAIT.toMillis());
		}
		if (shutdown.isAlive())
		{
			throw new AssertionError("shutdown did not finish after delivery");
		}
	}

	private void blocking(String stage)
	{
		(storage.running ? onStorage : offStorage).add(stage);
	}

	PluginSession start()
	{
		return start(origin());
	}

	/** Runs every queued work, storage and Sidebar task, and anything they queue. */
	void settle()
	{
		while (!work.queue.isEmpty() || !ui.queue.isEmpty() || (!storage.held && !storage.queue.isEmpty()))
		{
			work.runAll();
			if (!storage.held)
			{
				storage.runAll();
			}
			ui.runAll();
		}
	}

	static Filepath pluginPath(Path directory)
	{
		return Filepath.Unchecked.getRooted(directory.getParent()).joinSegment(directory.getFileName().toString());
	}

	static ConnectionStore store(Path directory)
	{
		return new ConnectionStore(pluginPath(directory));
	}

	/** The saved connection for {@code origin} as the store holds it, or null. */
	SavedConnection saved(String origin) throws ConnectionStore.StoreException
	{
		return store(connectionsDir).locked(ServerOrigin.parse(origin), java.time.Duration.ofSeconds(5),
			ConnectionStore.Locked::read);
	}

	/**
	 * Runs work as it arrives (HTTP and listener hops included) until the Sidebar shows a matching view.
	 * Waits on every executor at once: an HTTP callback may hop straight to {@code ui}, with nothing for
	 * {@code work} to run.
	 */
	SessionView until(Predicate<SessionView> done) throws InterruptedException
	{
		long giveUp = System.nanoTime() + WAIT.toNanos();
		while (true)
		{
			long mark = ACTIVITY.mark();
			settle();
			if (!views.isEmpty() && done.test(last()))
			{
				return last();
			}
			if (!ACTIVITY.awaitAfter(mark, giveUp))
			{
				throw new AssertionError("Sidebar never matched; last view " + (views.isEmpty() ? null : last()));
			}
		}
	}

	/** Runs work as it arrives until the scripted server has seen {@code count} requests to {@code path}. */
	void untilRequested(String path, int count) throws InterruptedException
	{
		long giveUp = System.nanoTime() + WAIT.toNanos();
		while (true)
		{
			long mark = ACTIVITY.mark();
			if (server.requests(path).size() >= count)
			{
				return;
			}
			settle();
			if (!ACTIVITY.awaitAfter(mark, giveUp))
			{
				throw new AssertionError("expected " + count + " requests to " + path);
			}
		}
	}

	SessionView until(SessionView.Phase phase) throws InterruptedException
	{
		return until(view -> view.phase() == phase);
	}

	SessionView last()
	{
		return views.get(views.size() - 1);
	}

	/** Connect, then wait for the authorization page to be open with its copyable URL. */
	SessionView connect() throws InterruptedException
	{
		session.connect();
		return until(view -> view.phase() == SessionView.Phase.AWAITING_BROWSER && view.copyableUrl() != null);
	}

	Map<String, String> authorizationParams()
	{
		return AuthorizationHarness.params(browser.opened.get(browser.opened.size() - 1));
	}

	/** The operator approves in the Browser: the server redirects back to the listener with a code. */
	int approve(String code) throws IOException
	{
		Map<String, String> params = authorizationParams();
		return AuthorizationHarness.get(params.get("redirect_uri"),
			"/callback?code=" + AuthorizationHarness.enc(code) + "&state=" + AuthorizationHarness.enc(params.get("state")));
	}

	int deny() throws IOException
	{
		Map<String, String> params = authorizationParams();
		return AuthorizationHarness.get(params.get("redirect_uri"),
			"/callback?error=access_denied&state=" + AuthorizationHarness.enc(params.get("state")));
	}

	/** Connect, approve, and wait for the session to settle on {@code phase}. */
	SessionView connectAndApprove(SessionView.Phase phase) throws Exception
	{
		connect();
		approve("code-" + browser.opened.size());
		return until(phase);
	}

	String hintFor(String origin)
	{
		return hints.hint(ServerOrigin.parse(origin).url().toString());
	}

	@Override
	public void close()
	{
		if (session != null)
		{
			session.shutdown();
		}
		if (ownsServer && server != null)
		{
			server.close();
		}
		http.dispatcher().executorService().shutdownNow();
		http.connectionPool().evictAll();
	}
}
