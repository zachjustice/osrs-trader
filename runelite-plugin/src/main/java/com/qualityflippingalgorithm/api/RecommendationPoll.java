package com.qualityflippingalgorithm.api;

import java.util.UUID;

/**
 * One logical recommendation poll: its inputs and the Idempotency-Key that
 * names it. The server answers a key it has already answered with the same
 * inputs byte for byte (the original recommendation_id and times), and the
 * same key with different inputs with a 409, so the pairing matters in both
 * directions:
 *
 * <ul>
 * <li>A new poll (the 12-second timer fired, the tier changed, a skip was
 * recorded) is a new {@code RecommendationPoll} and so a fresh random key.
 * Reusing an old key for new inputs would be a 409; reusing it for the same
 * inputs would replay a stale answer instead of reading the current market.</li>
 * <li>A transport retry of the same poll (the connection dropped, the answer
 * was a 5xx, 429 or 503 with nothing saved, or the reply was lost) sends this
 * same object again, so the server returns the stored answer instead of
 * saving a second Recommendation.</li>
 * </ul>
 *
 * The key and the inputs are final, so the pairing cannot be broken by
 * accident.
 */
public final class RecommendationPoll
{
	private final String idempotencyKey;
	private final RecommendationRequest request;

	/** Starts a new logical poll under a fresh random key. */
	public RecommendationPoll(RecommendationRequest request)
	{
		this(UUID.randomUUID().toString(), request);
	}

	/** Resumes a poll whose key was stored (for example by a retry queue). */
	public RecommendationPoll(String idempotencyKey, RecommendationRequest request)
	{
		if (request == null)
		{
			throw new IllegalArgumentException("request is required");
		}
		try
		{
			UUID.fromString(idempotencyKey);
		}
		catch (RuntimeException e)
		{
			throw new IllegalArgumentException("idempotency key must be a UUID", e);
		}
		this.idempotencyKey = idempotencyKey;
		this.request = request;
	}

	public String idempotencyKey()
	{
		return idempotencyKey;
	}

	public RecommendationRequest request()
	{
		return request;
	}
}
