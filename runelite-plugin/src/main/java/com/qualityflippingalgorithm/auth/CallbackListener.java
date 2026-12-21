package com.qualityflippingalgorithm.auth;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.function.BiConsumer;
import java.util.regex.Pattern;

/**
 * The one short-lived listener that receives the Browser's redirect. It binds
 * an explicit numeric loopback address on port 0 (IPv4 first, then IPv6; never
 * a wildcard, never a name), answers exactly one fixed path, and stops after
 * the first valid terminal callback. After the winning response, shutdown
 * closes the listening socket immediately and allows up to one second for
 * in-flight exchanges to finish. Explicit cancellation stops immediately.
 *
 * What it accepts: {@code GET /callback} with exactly {@code state} and one of
 * {@code code} or {@code error}, each present once, {@code state} equal to the
 * attempt's own. Anything else -- another path or method, a missing, repeated,
 * extra or malformed parameter, a wrong state, a foreign Host header -- gets a
 * small generic answer and leaves the attempt alive, so unsolicited local
 * traffic cannot end a real attempt. Responses carry no game or Account data,
 * and nothing here logs a request.
 */
final class CallbackListener implements AutoCloseable
{
	static final String CALLBACK_PATH = "/callback";

	private static final int MAX_QUERY_CHARS = 2048;
	private static final Pattern CODE = Pattern.compile("[A-Za-z0-9._~-]{1,512}");
	private static final Pattern OAUTH_ERROR = Pattern.compile("[A-Za-z0-9_]{1,64}");

	/** One accepted terminal callback: a code, or an OAuth error. */
	static final class Result
	{
		private final String code;
		private final String error;

		private Result(String code, String error)
		{
			this.code = code;
			this.error = error;
		}

		boolean isError()
		{
			return error != null;
		}

		/** The authorization code; null for an error result. */
		String code()
		{
			return code;
		}

		/** The OAuth {@code error} value; null for a code result. */
		String error()
		{
			return error;
		}

		@Override
		public String toString()
		{
			return isError() ? "Result{error=" + error + "}" : "Result{code=redacted}";
		}
	}

	/** Binds one server to the given numeric address on an ephemeral port. */
	interface Binder
	{
		HttpServer bind(InetAddress loopback) throws IOException;
	}

	static final Binder SYSTEM_BINDER = loopback -> HttpServer.create(new InetSocketAddress(loopback, 0), 0);

	private static final byte[][] LOOPBACK_ADDRESSES = {
		{127, 0, 0, 1},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
	};

	private final HttpServer server;
	private final ExecutorService handlers;
	private final String hostHeader;
	private final String redirectUri;
	private final String expectedState;
	private final BiConsumer<Result, Runnable> terminal;
	private final AtomicBoolean accepted = new AtomicBoolean();
	private final AtomicBoolean closed = new AtomicBoolean();

	private CallbackListener(HttpServer server, ExecutorService handlers, String hostHeader, String redirectUri,
		String expectedState, BiConsumer<Result, Runnable> terminal)
	{
		this.server = server;
		this.handlers = handlers;
		this.hostHeader = hostHeader;
		this.redirectUri = redirectUri;
		this.expectedState = expectedState;
		this.terminal = terminal;
	}

	/**
	 * Binds the first loopback address that works (IPv4, then IPv6) and starts
	 * answering. {@code terminal} runs at most once, on a handler thread, after
	 * the response is written. It receives the result and the action that closes
	 * this listener, so the attempt can claim the result before draining sockets.
	 *
	 * @throws IOException when neither address binds
	 */
	static CallbackListener open(Binder binder, String expectedState, BiConsumer<Result, Runnable> terminal) throws IOException
	{
		IOException failure = null;
		for (byte[] raw : LOOPBACK_ADDRESSES)
		{
			HttpServer server = null;
			try
			{
				InetAddress address = InetAddress.getByAddress(raw);
				server = binder.bind(address);
				int port = server.getAddress().getPort();
				boolean v6 = raw.length == 16;
				String host = v6 ? "[::1]" : "127.0.0.1";
				ExecutorService handlers = Executors.newFixedThreadPool(2, runnable -> {
					Thread t = new Thread(runnable, "flip-authorization-callback");
					t.setDaemon(true);
					return t;
				});
				CallbackListener listener = new CallbackListener(server, handlers, host + ":" + port,
					"http://" + host + ":" + port + CALLBACK_PATH, expectedState, terminal);
				server.setExecutor(handlers);
				server.createContext("/", listener::handle);
				server.start();
				return listener;
			}
			catch (IOException | RuntimeException e)
			{
				if (server != null)
				{
					server.stop(0);
				}
				failure = e instanceof IOException ? (IOException) e : new IOException("loopback bind failed", e);
			}
		}
		throw new IOException("no loopback address could be bound", failure);
	}

	/** The exact numeric redirect URI this listener answers, with its bound port. */
	String redirectUri()
	{
		return redirectUri;
	}

	private void handle(HttpExchange exchange) throws IOException
	{
		try
		{
			Result result = null;
			int status = 400;
			if (!"GET".equals(exchange.getRequestMethod()))
			{
				status = 405;
			}
			else if (!CALLBACK_PATH.equals(exchange.getRequestURI().getRawPath()))
			{
				status = 404;
			}
			else if (!hostHeader.equals(exchange.getRequestHeaders().getFirst("Host")))
			{
				status = 400;
			}
			else
			{
				result = parse(exchange.getRequestURI().getRawQuery());
			}

			if (result == null)
			{
				respond(exchange, status, "Request not accepted.");
				return;
			}
			// One winner: a second valid callback, even one racing this one,
			// is refused like any other unsolicited request.
			if (!accepted.compareAndSet(false, true))
			{
				respond(exchange, 409, "This authorization is no longer active.");
				return;
			}
			respond(exchange, 200, "Return to RuneLite. You can close this tab.");
			// JDK 11 can stop before its dispatcher registers a newly accepted
			// socket, leaving the peer waiting for response headers. Give the
			// dispatcher time to finish registration and drain exchanges.
			terminal.accept(result, () -> stop(1));
		}
		finally
		{
			exchange.close();
		}
	}

	/** The accepted result, or null when the query is not exactly one valid callback. */
	private Result parse(String rawQuery)
	{
		if (rawQuery == null || rawQuery.isEmpty() || rawQuery.length() > MAX_QUERY_CHARS)
		{
			return null;
		}
		Map<String, String> params = new HashMap<>();
		for (String pair : rawQuery.split("&", -1))
		{
			int eq = pair.indexOf('=');
			if (eq <= 0)
			{
				return null;
			}
			String key;
			String value;
			try
			{
				key = URLDecoder.decode(pair.substring(0, eq), "UTF-8");
				value = URLDecoder.decode(pair.substring(eq + 1), "UTF-8");
			}
			catch (IllegalArgumentException | java.io.UnsupportedEncodingException e)
			{
				return null;
			}
			if (params.put(key, value) != null)
			{
				return null;
			}
		}
		String state = params.get("state");
		if (state == null || params.size() != 2 || !constantTimeEquals(state, expectedState))
		{
			return null;
		}
		String code = params.get("code");
		if (code != null && CODE.matcher(code).matches())
		{
			return new Result(code, null);
		}
		String error = params.get("error");
		if (error != null && OAUTH_ERROR.matcher(error).matches())
		{
			return new Result(null, error);
		}
		return null;
	}

	private static boolean constantTimeEquals(String a, String b)
	{
		return MessageDigest.isEqual(a.getBytes(StandardCharsets.UTF_8), b.getBytes(StandardCharsets.UTF_8));
	}

	private static void respond(HttpExchange exchange, int status, String text) throws IOException
	{
		byte[] body = text.getBytes(StandardCharsets.UTF_8);
		exchange.getResponseHeaders().set("Content-Type", "text/plain; charset=utf-8");
		exchange.getResponseHeaders().set("Cache-Control", "no-store");
		exchange.getResponseHeaders().set("Referrer-Policy", "no-referrer");
		exchange.getResponseHeaders().set("Connection", "close");
		exchange.sendResponseHeaders(status, body.length);
		exchange.getResponseBody().write(body);
		exchange.getResponseBody().close();
	}

	/** Stops listening immediately. Safe to call repeatedly and from a handler. */
	@Override
	public void close()
	{
		// Cancellation can run under the session's lock on the Sidebar thread.
		stop(0);
	}

	private void stop(int delaySeconds)
	{
		if (closed.compareAndSet(false, true))
		{
			server.stop(delaySeconds);
			handlers.shutdown();
		}
	}

	boolean isClosed()
	{
		return closed.get();
	}
}
