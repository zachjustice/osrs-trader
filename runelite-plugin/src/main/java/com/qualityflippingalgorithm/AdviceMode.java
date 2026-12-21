package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.SellGuidance;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * Which advice the detected Character may be shown, as one immutable value
 * scoped to the access revision of the answer that set it. The Sidebar and
 * every Quote consumer read the same value, so a Free allowance that runs out
 * or recovers changes both at once, whichever reply said so first.
 *
 * <p>{@link Kind#BUY} serves buy plans; {@link Kind#SELL_ONLY} serves only the
 * sell guidance of an exhausted Free allowance; {@link Kind#INACTIVE} serves
 * nothing. {@link #revision()} is the newest accepted access answer, and an
 * answer at an older revision changes nothing, so a reply asked before a
 * newer exhausted answer cannot reopen buy advice. {@link #since()} is the
 * revision the current kind began at: a Quote asked before it was asked
 * under another kind and must not be served.
 */
public final class AdviceMode
{
	public enum Kind
	{
		BUY,
		SELL_ONLY,
		INACTIVE,
	}

	private static final AdviceMode INITIAL = new AdviceMode(Kind.BUY, 0, 0, Collections.emptyList(), null);

	private final Kind kind;
	private final long revision;
	private final long since;
	private final List<SellGuidance> guidance;
	@Nullable
	private final Long resetAtMs;

	private AdviceMode(Kind kind, long revision, long since, List<SellGuidance> guidance, @Nullable Long resetAtMs)
	{
		this.kind = kind;
		this.revision = revision;
		this.since = since;
		this.guidance = List.copyOf(guidance);
		this.resetAtMs = resetAtMs;
	}

	public static AdviceMode initial()
	{
		return INITIAL;
	}

	public Kind kind()
	{
		return kind;
	}

	public long revision()
	{
		return revision;
	}

	public long since()
	{
		return since;
	}

	/** The allocated trades left to finish while {@link Kind#SELL_ONLY}; empty otherwise. */
	public List<SellGuidance> guidance()
	{
		return guidance;
	}

	/** When the Usage window ends while {@link Kind#SELL_ONLY}, null when unknown. */
	@Nullable
	public Long resetAtMs()
	{
		return resetAtMs;
	}

	/** True when an answer at {@code revision} is newer than every accepted one. */
	public boolean accepts(long revision)
	{
		return revision > this.revision;
	}

	/** A newer answer that states no advice mode, such as a Character detection. */
	public AdviceMode superseded(long revision)
	{
		return revision <= this.revision ? this
			: new AdviceMode(kind, revision, since, guidance, resetAtMs);
	}

	/**
	 * A newer answer said the Free allowance is spent. Null {@code guidance}
	 * (a Quote, which names one item) keeps the guidance already known.
	 */
	public AdviceMode exhausted(long revision, @Nullable List<SellGuidance> guidance, @Nullable Long resetAtMs)
	{
		if (revision < this.revision)
		{
			return this;
		}
		boolean already = kind == Kind.SELL_ONLY;
		return new AdviceMode(Kind.SELL_ONLY, revision, already ? since : revision,
			guidance != null ? guidance : already ? this.guidance : Collections.<SellGuidance>emptyList(),
			resetAtMs != null || guidance != null || !already ? resetAtMs : this.resetAtMs);
	}

	/** A newer answer offered buy advice (a new Usage window, or paid access). */
	public AdviceMode restored(long revision)
	{
		if (revision < this.revision)
		{
			return this;
		}
		return new AdviceMode(Kind.BUY, revision, kind == Kind.BUY ? since : revision,
			Collections.emptyList(), null);
	}

	/** The Character holds no Character slot, as of the newest accepted answer. */
	public AdviceMode deactivated()
	{
		return kind == Kind.INACTIVE ? this
			: new AdviceMode(Kind.INACTIVE, revision, revision, Collections.emptyList(), null);
	}

	/** The newest accepted answer gave the Character a slot again; the next advice answer states its allowance. */
	public AdviceMode reactivated()
	{
		return kind != Kind.INACTIVE ? this
			: new AdviceMode(Kind.BUY, revision, revision, Collections.emptyList(), null);
	}

	/** A login, horizon or Account change: buy advice until an answer says otherwise. */
	public AdviceMode newSession()
	{
		return kind == Kind.BUY ? this
			: new AdviceMode(Kind.BUY, revision, revision, Collections.emptyList(), null);
	}

	@Override
	public String toString()
	{
		return "AdviceMode{" + kind + ", revision " + revision + ", since " + since + "}";
	}
}
