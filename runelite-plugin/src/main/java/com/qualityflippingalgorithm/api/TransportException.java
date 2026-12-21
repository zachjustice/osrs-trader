package com.qualityflippingalgorithm.api;

import java.io.IOException;
import javax.annotation.Nullable;

/**
 * A failed authenticated call, classified so the caller can tell why work was
 * kept. Every kind is retryable from the outbox's point of view: none carries
 * an acknowledgement, so none may remove or dead-letter a queued event.
 * Permanent per-event rejections are never an exception; they arrive inside a
 * valid committed response.
 */
public class TransportException extends IOException
{
	public enum Kind
	{
		/** 401: missing, expired or revoked credential. */
		AUTHENTICATION,
		/** 403: valid credential whose scope does not cover the route. */
		SCOPE,
		/**
		 * 403 character_inactive on an advice route: the credential is fine,
		 * but the Character holds no Character slot. {@link #character()}
		 * says why. The session keeps running: evidence and reads go on.
		 */
		CHARACTER_INACTIVE,
		/** 429: over the per-device or per-Account upload budget. */
		RATE_LIMITED,
		/** 404: the named resource is not one this Account may act on (an unknown item, an unsuggested Decision target). */
		NOT_FOUND,
		/**
		 * 409: the idempotency key or Decision id already answered a different
		 * request. Retrying the same request cannot succeed; the caller must
		 * start a new logical request under a new identifier.
		 */
		CONFLICT,
		/** 413 or 422: the server refused the whole request and stored nothing. */
		REQUEST_REFUSED,
		/** 503: the server has no usable Market Snapshot or evaluation right now; retry later. */
		UNAVAILABLE,
		/** Any other 5xx: the server could not commit. */
		SERVER,
		/** 200 whose body is not the exact documented shape, or any other status. */
		MALFORMED_RESPONSE
	}

	private final Kind kind;
	private final int status;
	private final long retryAfterSeconds;
	private final String code;
	@Nullable
	private final CharacterDetection.Character character;

	public TransportException(Kind kind, int status, long retryAfterSeconds, String message)
	{
		this(kind, status, retryAfterSeconds, null, message);
	}

	public TransportException(Kind kind, int status, long retryAfterSeconds, String code, String message)
	{
		super(message);
		this.kind = kind;
		this.status = status;
		this.retryAfterSeconds = retryAfterSeconds;
		this.code = code;
		this.character = null;
	}

	/** A {@link Kind#CHARACTER_INACTIVE} refusal and the Character it names. */
	public TransportException(CharacterDetection.Character character)
	{
		super("Unexpected response: 403");
		this.kind = Kind.CHARACTER_INACTIVE;
		this.status = 403;
		this.retryAfterSeconds = -1;
		this.code = "character_inactive";
		this.character = character;
	}

	public TransportException(Kind kind, int status, String message, Throwable cause)
	{
		super(message, cause);
		this.kind = kind;
		this.status = status;
		this.retryAfterSeconds = -1;
		this.code = null;
		this.character = null;
	}

	/** Log the failure category alone. Messages and server codes can contain request data. */
	public static String category(IOException failure)
	{
		return failure instanceof TransportException
			? ((TransportException) failure).kind().name() : failure.getClass().getSimpleName();
	}

	public Kind kind()
	{
		return kind;
	}

	/** The HTTP status, or 0 when the failure was not tied to one. */
	public int status()
	{
		return status;
	}

	/** The server's Retry-After in seconds, or -1 when it sent none. */
	public long retryAfterSeconds()
	{
		return retryAfterSeconds;
	}

	/**
	 * The server's machine-readable error {@code code} (for example
	 * {@code insufficient_scope} or {@code idempotency_key_reused}), or null
	 * when the response carried none. Never a message to show verbatim.
	 */
	public String code()
	{
		return code;
	}

	/** For {@link Kind#CHARACTER_INACTIVE}: the Character as the server shows it now, with its access. */
	@Nullable
	public CharacterDetection.Character character()
	{
		return character;
	}
}
