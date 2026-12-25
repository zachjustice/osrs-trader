package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.TaxConfig;
import javax.annotation.Nullable;

/**
 * The server's public tax rules, as one immutable value:
 * {@link Phase#UNKNOWN} until asked, {@link Phase#LOADING} until the first
 * answer, then {@link Phase#READY} or {@link Phase#STALE}.
 *
 * <p>Each send gets a {@link Request} carrying a sequence number that only
 * grows. A reply applies only when no later send has already applied, so
 * overlapping polls that finish out of order never roll the rules back. A
 * failure keeps the last good rules and marks them stale; it is ignored once
 * a later send's answer has applied.
 *
 * <p>Pure. The owner publishes each value under its own lock.
 */
final class TaxRules
{
	enum Phase
	{
		/** Not asked yet. */
		UNKNOWN,
		/** Asked, with no answer yet. */
		LOADING,
		/** The last answer that applied succeeded. */
		READY,
		/** A later send failed; {@link #config()} is the last good answer, if any. */
		STALE,
	}

	/** One send. */
	static final class Request
	{
		private final long sequence;

		private Request(long sequence)
		{
			this.sequence = sequence;
		}
	}

	static final TaxRules INITIAL = new TaxRules(Phase.UNKNOWN, null, 0, 0);

	private final Phase phase;
	@Nullable
	private final TaxConfig config;
	// The last sequence handed out, and the newest one whose reply applied.
	private final long sent;
	private final long applied;

	private TaxRules(Phase phase, @Nullable TaxConfig config, long sent, long applied)
	{
		this.phase = phase;
		this.config = config;
		this.sent = sent;
		this.applied = applied;
	}

	Phase phase()
	{
		return phase;
	}

	@Nullable
	TaxConfig config()
	{
		return config;
	}

	/** The value after a send; {@link #lastRequest} is the send's identity. */
	TaxRules send()
	{
		Phase next = phase == Phase.UNKNOWN ? Phase.LOADING : phase;
		return new TaxRules(next, config, sent + 1, applied);
	}

	/** The identity of the last {@link #send}. */
	Request lastRequest()
	{
		return new Request(sent);
	}

	TaxRules succeeded(Request request, TaxConfig answer)
	{
		if (!appliesTo(request))
		{
			return this;
		}
		return new TaxRules(Phase.READY, answer, sent, request.sequence);
	}

	TaxRules failed(Request request)
	{
		if (!appliesTo(request))
		{
			return this;
		}
		// A failure carries no rules, so an older send's answer may still
		// arrive and replace the stale ones.
		return new TaxRules(Phase.STALE, config, sent, applied);
	}

	private boolean appliesTo(Request request)
	{
		return request.sequence > applied;
	}
}
