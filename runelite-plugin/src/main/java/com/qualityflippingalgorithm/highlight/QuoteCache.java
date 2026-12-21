package com.qualityflippingalgorithm.highlight;

import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.api.ItemQuote;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;

/**
 * Where every GE slot reads "what would the model suggest for this item right
 * now", so up to 8 open offers share one answer instead of each asking per
 * game tick. A quote is only meaningful under the trade horizon it was priced
 * for, so the tier is read from config on every read and {@link #clear()}
 * drops what the source holds when the operator picks a different one -- a
 * 30-minute quote left on screen under the 8-hour tier would be a wrong
 * number, not a stale one.
 *
 * Nothing here asks the server or keeps a quote: the quote is the Account's,
 * and {@link PersonalSource} (the Plugin session's {@code PersonalQuotes},
 * which owns the 60-second cache, the coalescing and the shared back-off)
 * answers. Without a source (before the Plugin starts, after it stops) there
 * is no quote.
 */
@Singleton
public class QuoteCache
{
	/** The Account's quotes over the Plugin session. */
	public interface PersonalSource
	{
		/** The Quote to show for the item at the trade horizon, or null when none is known yet. Never blocks. */
		@Nullable
		ItemQuote quote(int itemId, int horizonMinutes);

		/** Drops what it holds (the trade horizon changed). */
		void clear();
	}

	private final QfaConfig config;
	private volatile PersonalSource personal;

	@Inject
	public QuoteCache(QfaConfig config)
	{
		this.config = config;
	}

	/** Routes quotes through the Plugin session; null leaves no quote known. */
	public void setPersonalSource(@Nullable PersonalSource source)
	{
		personal = source;
	}

	/**
	 * Drops every quote and every fetch in flight. Called when the operator
	 * changes the trade horizon: those quotes were priced under the previous
	 * tier, and an in-flight one would land under the new tier's label. Safe
	 * to call from any thread.
	 */
	public void clear()
	{
		PersonalSource source = personal;
		if (source != null)
		{
			source.clear();
		}
	}

	/**
	 * The quote for `itemId` under the selected trade horizon, or null if none
	 * is known yet (the source fetches it, and a later call sees it once it
	 * lands). Must be called on the client thread.
	 */
	@Nullable
	public ItemQuote get(int itemId)
	{
		PersonalSource source = personal;
		return source == null ? null : source.quote(itemId, config.tradeHorizonTier().minutes());
	}
}
