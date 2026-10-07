package com.flipcopilot.auth;

import java.io.IOException;
import java.security.SecureRandom;
import java.time.Clock;
import java.time.Duration;
import java.util.concurrent.Executor;
import java.util.function.Consumer;
import okhttp3.HttpUrl;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * Authorization Code + S256 PKCE for the fixed public client
 * {@code flip-runelite}, from the RuneLite side: Connect binds one ephemeral
 * numeric-loopback listener, opens the HTTPS authorization page in the
 * external Browser, accepts one validated callback, exchanges the code over
 * HTTPS and hands back a credential that lives only in this object's memory.
 *
 * <b>One attempt at a time.</b> Every transition runs under one lock, and each
 * attempt carries its own id. A listener thread, a deadline, an HTTP callback
 * or the Browser launcher that arrives after its attempt has ended or been
 * superseded finds a different current attempt and does nothing. Repeated
 * Connect deliberately supersedes the old attempt (closing its listener) and
 * emits no status for it. Success, denial, failure, the two-minute deadline,
 * {@link #cancel()}, {@link #logout()} and {@link #shutdown()} each close the
 * listener, call off the deadline and any exchange, and drop the verifier and
 * state before the next thing can run.
 *
 * <b>Secrets.</b> The verifier, code and token are never logged, printed,
 * stored in configuration, or written to a file. This class never logs state
 * either, but RuneLite's {@code LinkBrowser} logs the authorization URL it
 * opens, so state and the challenge can appear in the RuneLite log. The only
 * thing persisted anywhere near this flow is the non-secret Linked device ID in
 * {@link LinkedDeviceHints}, which this class reads and never writes: the
 * server may refuse a hint, and only the caller that verified identity with
 * {@code /api/me} may record one.
 *
 * <b>Credential.</b> {@link #credential()} is empty after the server-stated
 * lifetime, {@link #invalidate()} (an invalid bearer) and {@link #logout()}.
 * There is no refresh and no fallback: every such exit needs another Browser
 * authorization.
 *
 * Statuses are delivered under the lock, in order, on whichever thread caused
 * them; a listener must hand work to its own thread and must not block.
 */
public final class BrowserAuthorization
{
	/** The whole attempt, from Connect to a valid callback. */
	static final Duration DEADLINE = Duration.ofMinutes(2);

	static final String AUTHORIZE_PATH = "/api/auth/authorize";
	private static final int MAX_DEVICE_NAME_CHARS = 64;

	private static final Logger log = LoggerFactory.getLogger(BrowserAuthorization.class);

	/** Everything outside the state machine, so tests control it without sleeping. */
	static final class Parts
	{
		CallbackListener.Binder binder = CallbackListener.SYSTEM_BINDER;
		BrowserLauncher browser = BrowserLauncher.RUNELITE;
		Executor io;
		Scheduler scheduler;
		TokenExchanger exchanger;
		SecureRandom random = new SecureRandom();
		Clock clock = Clock.systemUTC();
		LinkedDeviceHints hints;
	}

	private enum Step
	{
		AWAITING, EXCHANGING
	}

	private final class Attempt
	{
		final long id;
		final HttpUrl origin;
		String authorizationUrl;
		PkceChallenge pkce;
		CallbackListener listener;
		Scheduler.Cancellable deadline;
		Scheduler.Cancellable exchange;
		Step step = Step.AWAITING;

		Attempt(long id, HttpUrl origin, PkceChallenge pkce)
		{
			this.id = id;
			this.origin = origin;
			this.pkce = pkce;
		}
	}

	private final Object lock = new Object();
	private final Parts parts;
	private final String deviceName;
	private final Consumer<AuthorizationStatus> statuses;

	private long attempts;
	private Attempt current;
	private AccessToken token;
	private long tokenExpiresAtMs;
	private boolean shutDown;

	/**
	 * @param io        runs the Browser launch off the calling thread
	 * @param scheduler the two-minute deadline
	 */
	public BrowserAuthorization(OkHttpTokenExchange exchange, Executor io, Scheduler scheduler,
		LinkedDeviceHints hints, String deviceName, Consumer<AuthorizationStatus> statuses)
	{
		this(partsFor(exchange, io, scheduler, hints), deviceName, statuses);
	}

	private static Parts partsFor(TokenExchanger exchange, Executor io, Scheduler scheduler, LinkedDeviceHints hints)
	{
		Parts parts = new Parts();
		parts.exchanger = exchange;
		parts.io = io;
		parts.scheduler = scheduler;
		parts.hints = hints;
		return parts;
	}

	BrowserAuthorization(Parts parts, String deviceName, Consumer<AuthorizationStatus> statuses)
	{
		this.parts = parts;
		this.deviceName = cleanDeviceName(deviceName);
		this.statuses = statuses;
	}

	private static String cleanDeviceName(String raw)
	{
		String trimmed = raw == null ? "" : raw.replaceAll("\\p{Cntrl}", " ").trim();
		if (trimmed.isEmpty())
		{
			return "RuneLite";
		}
		return trimmed.length() > MAX_DEVICE_NAME_CHARS ? trimmed.substring(0, MAX_DEVICE_NAME_CHARS) : trimmed;
	}

	/**
	 * Starts a new authorization against {@code origin}, superseding any attempt
	 * already running. When neither loopback address binds, emits
	 * {@link AuthorizationStatus.Phase#BIND_FAILED} and creates no attempt.
	 *
	 * @throws IllegalArgumentException if {@code origin} is not an https origin
	 *                                  (or an explicit numeric-loopback http one)
	 */
	public void connect(String origin)
	{
		HttpUrl base = parseOrigin(origin);
		synchronized (lock)
		{
			if (shutDown)
			{
				throw new IllegalStateException("authorization is shut down");
			}
			if (current != null)
			{
				end(current);
			}

			Attempt attempt = new Attempt(attempts + 1, base, PkceChallenge.generate(parts.random));
			try
			{
				// The URL needs the bound port, so the listener opens first. Its
				// callback can fire only once a request arrives, and every
				// callback takes the lock this method still holds.
				attempt.listener = CallbackListener.open(parts.binder, attempt.pkce.state(),
					result -> onCallback(attempt, result));
			}
			catch (IOException e)
			{
				log.debug("authorization listener could not bind");
				emit(AuthorizationStatus.of(0, AuthorizationStatus.Phase.BIND_FAILED));
				return;
			}
			attempt.authorizationUrl = authorizationUrl(base, attempt.listener.redirectUri(), attempt.pkce);
			attempts = attempt.id;
			current = attempt;
			attempt.deadline = parts.scheduler.schedule(() -> deadline(attempt), DEADLINE);
			// LinkBrowser reports no failure, so the copyable URL is offered from the start.
			emit(AuthorizationStatus.awaitingBrowser(attempt.id, attempt.authorizationUrl));
			openBrowser(attempt);
		}
	}

	private String authorizationUrl(HttpUrl base, String redirectUri, PkceChallenge pkce)
	{
		HttpUrl.Builder url = base.newBuilder()
			.encodedPath(AUTHORIZE_PATH)
			.addQueryParameter("response_type", "code")
			.addQueryParameter("client_id", OkHttpTokenExchange.CLIENT_ID)
			.addQueryParameter("redirect_uri", redirectUri)
			.addQueryParameter("code_challenge", pkce.challenge())
			.addQueryParameter("code_challenge_method", "S256")
			.addQueryParameter("state", pkce.state())
			.addQueryParameter("device_name", deviceName);
		String hint = parts.hints == null ? null : parts.hints.hint(base.toString());
		if (hint != null)
		{
			url.addQueryParameter("requested_device_id", hint);
		}
		return url.build().toString();
	}

	private void openBrowser(Attempt attempt)
	{
		parts.io.execute(() -> {
			try
			{
				parts.browser.open(attempt.authorizationUrl);
			}
			catch (RuntimeException e)
			{
				browserFailed(attempt);
			}
		});
	}

	private void browserFailed(Attempt attempt)
	{
		synchronized (lock)
		{
			if (current == attempt && attempt.step == Step.AWAITING)
			{
				emit(AuthorizationStatus.awaitingBrowser(attempt.id, attempt.authorizationUrl));
			}
		}
	}

	private void deadline(Attempt attempt)
	{
		synchronized (lock)
		{
			if (current == attempt && attempt.step == Step.AWAITING)
			{
				finish(attempt, AuthorizationStatus.of(attempt.id, AuthorizationStatus.Phase.TIMED_OUT));
			}
		}
	}

	private void onCallback(Attempt attempt, CallbackListener.Result result)
	{
		synchronized (lock)
		{
			if (current != attempt || attempt.step != Step.AWAITING)
			{
				return;
			}
			cancel(attempt.deadline);
			attempt.deadline = null;
			if (result.isError())
			{
				AuthorizationStatus.Phase phase = "access_denied".equals(result.error())
					? AuthorizationStatus.Phase.DENIED : AuthorizationStatus.Phase.REFUSED;
				finish(attempt, AuthorizationStatus.of(attempt.id, phase));
				return;
			}
			TokenExchanger.Grant grant = new TokenExchanger.Grant(result.code(), attempt.listener.redirectUri(),
				attempt.pkce.verifier());
			attempt.step = Step.EXCHANGING;
			attempt.pkce = null;
			emit(AuthorizationStatus.of(attempt.id, AuthorizationStatus.Phase.EXCHANGING));
			attempt.exchange = parts.exchanger.exchange(attempt.origin, grant, new TokenExchanger.Result()
			{
				@Override
				public void onToken(AccessToken accessToken)
				{
					exchanged(attempt, accessToken);
				}

				@Override
				public void onFailure(String reason)
				{
					exchangeFailed(attempt);
				}
			});
		}
	}

	private void exchanged(Attempt attempt, AccessToken accessToken)
	{
		synchronized (lock)
		{
			if (current != attempt)
			{
				return;
			}
			token = accessToken;
			tokenExpiresAtMs = parts.clock.millis() + accessToken.expiresInSeconds() * 1000;
			finish(attempt, AuthorizationStatus.authorized(attempt.id, accessToken));
		}
	}

	private void exchangeFailed(Attempt attempt)
	{
		synchronized (lock)
		{
			if (current == attempt)
			{
				finish(attempt, AuthorizationStatus.of(attempt.id, AuthorizationStatus.Phase.EXCHANGE_FAILED));
			}
		}
	}

	/** Cancels the running attempt, if any. */
	public void cancel()
	{
		synchronized (lock)
		{
			if (current != null)
			{
				finish(current, AuthorizationStatus.of(current.id, AuthorizationStatus.Phase.CANCELLED));
			}
		}
	}

	/** Ends any attempt and forgets the credential; the next use needs the Browser again. */
	public void logout()
	{
		synchronized (lock)
		{
			token = null;
			cancel();
		}
	}

	/** Like {@link #logout()}, and refuses every later {@link #connect}. For Plugin shutdown. */
	public void shutdown()
	{
		synchronized (lock)
		{
			shutDown = true;
			logout();
		}
	}

	/** Forgets a credential the server refused (an invalid bearer). */
	public void invalidate()
	{
		synchronized (lock)
		{
			token = null;
		}
	}

	/** The credential, or null when there is none, it expired, or it was invalidated. */
	public AccessToken credential()
	{
		synchronized (lock)
		{
			if (token != null && parts.clock.millis() >= tokenExpiresAtMs)
			{
				token = null;
			}
			return token;
		}
	}

	/** Ends {@code attempt} with a terminal status and clears everything it held. */
	private void finish(Attempt attempt, AuthorizationStatus status)
	{
		end(attempt);
		emit(status);
	}

	/** Releases an attempt's listener, deadline, exchange and secrets, silently. */
	private void end(Attempt attempt)
	{
		current = null;
		attempt.pkce = null;
		cancel(attempt.deadline);
		cancel(attempt.exchange);
		attempt.deadline = null;
		attempt.exchange = null;
		if (attempt.listener != null)
		{
			attempt.listener.close();
		}
	}

	private static void cancel(Scheduler.Cancellable handle)
	{
		if (handle != null)
		{
			handle.cancel();
		}
	}

	private void emit(AuthorizationStatus status)
	{
		log.debug("authorization attempt {}: {}", status.attempt(), status.phase());
		try
		{
			statuses.accept(status);
		}
		catch (RuntimeException e)
		{
			log.debug("authorization status listener failed");
		}
	}

	/**
	 * https, or http only for a numeric loopback address, with no user info,
	 * query, fragment or path. Returns the normalized origin.
	 */
	static HttpUrl parseOrigin(String raw)
	{
		HttpUrl url = raw == null ? null : HttpUrl.parse(raw.trim());
		if (url == null)
		{
			throw new IllegalArgumentException("server origin is not a URL");
		}
		boolean loopback = url.host().equals("127.0.0.1") || url.host().equals("::1");
		if (!url.isHttps() && !loopback)
		{
			throw new IllegalArgumentException("server origin must be https");
		}
		if (!url.username().isEmpty() || !url.password().isEmpty() || url.encodedQuery() != null
			|| url.fragment() != null || !url.encodedPath().equals("/"))
		{
			throw new IllegalArgumentException("server origin must be scheme, host and port only");
		}
		return url;
	}
}
