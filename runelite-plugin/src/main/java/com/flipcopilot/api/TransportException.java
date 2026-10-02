package com.flipcopilot.api;

import java.io.IOException;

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
		/** 429: over the per-device or per-Account upload budget. */
		RATE_LIMITED,
		/** 413 or 422: the server refused the whole request and stored nothing. */
		REQUEST_REFUSED,
		/** 5xx: the server could not commit. */
		SERVER,
		/** 200 whose body is not the exact documented shape, or any other status. */
		MALFORMED_RESPONSE
	}

	private final Kind kind;
	private final int status;
	private final long retryAfterSeconds;

	public TransportException(Kind kind, int status, long retryAfterSeconds, String message)
	{
		super(message);
		this.kind = kind;
		this.status = status;
		this.retryAfterSeconds = retryAfterSeconds;
	}

	public TransportException(Kind kind, int status, String message, Throwable cause)
	{
		super(message, cause);
		this.kind = kind;
		this.status = status;
		this.retryAfterSeconds = -1;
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
}
