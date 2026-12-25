package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.CharacterAccess;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.SellGuidance;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.stream.Collectors;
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
 * older answer cannot change access. Within the same sell-only period, a
 * Quote can still update its own sale if no later list or Quote for that
 * item has arrived. {@link #since()} is the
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

	/** A Quote can refresh one row of a sell list while its neighbours stay old. */
	private static final class Sale
	{
		final long revision;
		@Nullable final SellGuidance guidance;
		@Nullable final Double scoredAt;
		final boolean unverified;

		Sale(long revision, @Nullable SellGuidance guidance, @Nullable Double scoredAt, boolean unverified)
		{
			this.revision = revision;
			this.guidance = guidance;
			this.scoredAt = guidance == null ? null : scoredAt;
			this.unverified = unverified;
		}
	}

	private static final AdviceMode INITIAL = new AdviceMode(Kind.BUY, 0, 0, Collections.emptyMap(), null);

	private final Kind kind;
	private final long revision;
	private final long since;
	/** A full list or a change of advice kind supersedes every older sale, including missing items. */
	private final long listRevision;
	private final Map<Integer, Sale> sales;
	@Nullable
	private final Long resetAtMs;

	private AdviceMode(Kind kind, long revision, long since, Map<Integer, Sale> sales, @Nullable Long resetAtMs)
	{
		this(kind, revision, since, revision, sales, resetAtMs);
	}

	private AdviceMode(Kind kind, long revision, long since, long listRevision, Map<Integer, Sale> sales,
		@Nullable Long resetAtMs)
	{
		this.listRevision = listRevision;
		this.kind = kind;
		this.revision = revision;
		this.since = since;
		this.sales = sales;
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
		return sales.values().stream().map(sale -> sale.guidance).filter(Objects::nonNull)
			.collect(Collectors.toUnmodifiableList());
	}

	/** A standing buy alone does not allocate units to sell. */
	@Nullable
	SellGuidance allocatedSale(int itemId)
	{
		Sale sale = sales.get(itemId);
		return sale != null && sale.guidance != null && sale.guidance.units() > 0 ? sale.guidance : null;
	}

	@Nullable
	Double oldestSaleScore()
	{
		return sales.values().stream().map(sale -> sale.scoredAt).filter(Objects::nonNull)
			.min(Double::compare).orElse(null);
	}

	/** A failed price check keeps only that item's last good figures marked until refreshed. */
	AdviceMode saleFailed(int itemId, long revision)
	{
		Sale sale = sales.get(itemId);
		if (sale == null || sale.guidance == null || revision <= sale.revision || revision <= listRevision)
		{
			return this;
		}
		Map<Integer, Sale> next = new LinkedHashMap<>(sales);
		next.put(itemId, new Sale(revision, sale.guidance, sale.scoredAt, true));
		return new AdviceMode(kind, this.revision, since, listRevision, Collections.unmodifiableMap(next), resetAtMs);
	}

	boolean unverifiedSale(int itemId)
	{
		Sale sale = sales.get(itemId);
		return sale != null && sale.unverified;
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

	/** A detection can change the allowance before the next prices arrive. */
	AdviceMode detected(long revision, @Nullable CharacterAccess access)
	{
		if (access == null || access.inactive())
		{
			return superseded(revision);
		}
		return access.exhausted() ? exhausted(revision, null, access.allowanceResetMs()) : restored(revision);
	}

	/** Advance past older replies without changing the current guidance. */
	public AdviceMode superseded(long revision)
	{
		return revision <= this.revision ? this
			: new AdviceMode(kind, revision, since, sales, resetAtMs);
	}

	/** Null guidance keeps the known sales and any known reset time. */
	public AdviceMode exhausted(long revision, @Nullable List<SellGuidance> guidance, @Nullable Long resetAtMs)
	{
		return exhausted(revision, guidance, resetAtMs, null);
	}

	/** A full Recommendation replaces every sale, in server order. */
	AdviceMode exhausted(long revision, @Nullable List<SellGuidance> guidance, @Nullable Long resetAtMs,
		@Nullable Double scoredAt)
	{
		if (revision < this.revision)
		{
			return this;
		}
		if (guidance == null)
		{
			// A Character check updates access but supplies no new prices.
			return withSales(revision, sales, resetAtMs == null ? this.resetAtMs : resetAtMs);
		}
		Map<Integer, Sale> next = new LinkedHashMap<>();
		for (SellGuidance item : guidance)
		{
			next.put(item.itemId(), new Sale(revision, item, scoredAt, false));
		}
		return new AdviceMode(Kind.SELL_ONLY, revision, kind == Kind.SELL_ONLY ? since : revision,
			Collections.unmodifiableMap(next), resetAtMs);
	}

	/** A Quote speaks only for its item. No entry means that item needs no further sale. */
	public AdviceMode quoted(long revision, PersonalQuote quote)
	{
		if (!quote.isExhausted())
		{
			return accepts(revision) ? restored(revision) : this;
		}
		int id = quote.getItemId();
		Sale known = sales.get(id);
		if (revision <= listRevision || (known != null && revision <= known.revision))
		{
			return this;
		}

		Map<Integer, Sale> next = new LinkedHashMap<>(sales);
		SellGuidance entry = quote.sellGuidance();
		if (entry == null || entry.itemId() == id)
		{
			// Keep a removal's revision until the next list so a late price cannot restore it.
			Double score = entry == null ? null : quote.getScoreGeneratedAtMs() / 1000.0;
			next.put(id, new Sale(revision, entry, score, false));
		}
		Long reset = accepts(revision) && quote.allowance() != null ? quote.allowance().windowEndMs() : resetAtMs;
		return withSales(Math.max(this.revision, revision), Collections.unmodifiableMap(next), reset);
	}

	/** Neither a detection nor a single Quote replaces the whole list within a sell-only period. */
	private AdviceMode withSales(long revision, Map<Integer, Sale> next, @Nullable Long reset)
	{
		boolean continuing = kind == Kind.SELL_ONLY;
		return new AdviceMode(Kind.SELL_ONLY, revision, continuing ? since : revision,
			continuing ? listRevision : revision, next, reset);
	}

	/** A newer answer offered buy advice (a new Usage window, or paid access). */
	public AdviceMode restored(long revision)
	{
		if (revision < this.revision)
		{
			return this;
		}
		return new AdviceMode(Kind.BUY, revision, kind == Kind.BUY ? since : revision,
			Collections.emptyMap(), null);
	}

	/** The Character holds no Character slot, as of the newest accepted answer. */
	public AdviceMode deactivated()
	{
		return kind == Kind.INACTIVE ? this
			: new AdviceMode(Kind.INACTIVE, revision, revision, Collections.emptyMap(), null);
	}

	/** The newest accepted answer gave the Character a slot again; the next advice answer states its allowance. */
	public AdviceMode reactivated()
	{
		return kind != Kind.INACTIVE ? this
			: new AdviceMode(Kind.BUY, revision, revision, Collections.emptyMap(), null);
	}

	/** The allowance belongs to the Character, but prices belong to one horizon. */
	AdviceMode withoutPrices()
	{
		return sales.isEmpty() ? this : new AdviceMode(kind, revision, since, Collections.emptyMap(), resetAtMs);
	}

	/** A login or Account change: buy advice until an answer says otherwise. */
	public AdviceMode newSession()
	{
		return kind == Kind.BUY ? this
			: new AdviceMode(Kind.BUY, revision, revision, Collections.emptyMap(), null);
	}

	@Override
	public String toString()
	{
		return "AdviceMode{" + kind + ", revision " + revision + ", since " + since + "}";
	}
}
