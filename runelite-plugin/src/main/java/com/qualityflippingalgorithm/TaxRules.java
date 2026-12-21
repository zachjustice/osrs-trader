package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.TaxConfig;
import java.util.Objects;
import javax.annotation.Nullable;

/**
 * The tax rules for the connected origin, as one immutable value:
 * {@link Phase#UNKNOWN} until asked, {@link Phase#LOADING} until the first
 * answer, then {@link Phase#READY} or {@link Phase#STALE}.
 *
 * <p>Each send gets a {@link Request} carrying the origin and a sequence
 * number that only grows. A reply applies only under the origin it was sent
 * for and only when no later send has already applied, so overlapping polls
 * that finish out of order never roll the rules back. A failure keeps the
 * last good rules and marks them stale; it is ignored once a later send's
 * answer has applied. {@link #forOrigin} with a new origin
 * drops the old rules, so they never price another server's offers.
 *
 * <p>Pure. The owner publishes each value under its own lock.
 */
final class TaxRules
{
	enum Phase
	{
		/** No origin asked yet, or no origin set. */
		UNKNOWN,
		/** Asked, with no answer from this origin yet. */
		LOADING,
		/** The last answer that applied succeeded. */
		READY,
		/** A later send failed; {@link #config()} is the last good answer, if any. */
		STALE,
	}

	/** One send under one origin. */
	static final class Request
	{
		private final String origin;
		private final long sequence;

		private Request(String origin, long sequence)
		{
			this.origin = origin;
			this.sequence = sequence;
		}
	}

	static final TaxRules INITIAL = new TaxRules(Phase.UNKNOWN, "", null, 0, 0);

	private final Phase phase;
	private final String origin;
	@Nullable
	private final TaxConfig config;
	// The last sequence handed out, and the newest one whose reply applied.
	private final long sent;
	private final long applied;

	private TaxRules(Phase phase, String origin, @Nullable TaxConfig config, long sent, long applied)
	{
		this.phase = phase;
		this.origin = origin;
		this.config = config;
		this.sent = sent;
		this.applied = applied;
	}

	Phase phase()
	{
		return phase;
	}

	String origin()
	{
		return origin;
	}

	@Nullable
	TaxConfig config()
	{
		return config;
	}

	/** Binds to {@code origin}; a different origin drops the rules and starts over. */
	TaxRules forOrigin(String origin)
	{
		if (Objects.equals(origin, this.origin))
		{
			return this;
		}
		// The sequence carries over, so a request from an earlier binding of
		// this same origin can never outrank one sent after it.
		return new TaxRules(Phase.UNKNOWN, origin, null, sent, sent);
	}

	/** The value after a send; {@link #lastRequest} is the send's identity. */
	TaxRules send()
	{
		Phase next = phase == Phase.UNKNOWN ? Phase.LOADING : phase;
		return new TaxRules(next, origin, config, sent + 1, applied);
	}

	/** The identity of the last {@link #send}. */
	Request lastRequest()
	{
		return new Request(origin, sent);
	}

	TaxRules succeeded(Request request, TaxConfig answer)
	{
		if (!appliesTo(request))
		{
			return this;
		}
		return new TaxRules(Phase.READY, origin, answer, sent, request.sequence);
	}

	TaxRules failed(Request request)
	{
		if (!appliesTo(request))
		{
			return this;
		}
		// A failure carries no rules, so an older send's answer may still
		// arrive and replace the stale ones.
		return new TaxRules(Phase.STALE, origin, config, sent, applied);
	}

	private boolean appliesTo(Request request)
	{
		return request.origin.equals(origin) && request.sequence > applied;
	}
}
