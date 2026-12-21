package com.qualityflippingalgorithm.highlight;

import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;

/**
 * Where every highlighter reads the Account's last buy price for an item, so
 * up to 8 GE slots plus the offer-setup screen share one answer instead of
 * each asking per item per game tick.
 *
 * Nothing here asks the server or keeps a price: the price is the Account's,
 * and {@link PersonalSource} (the Plugin session's {@code PersonalPortfolio},
 * which owns the cache, the bearer and the isolation between Accounts)
 * answers. Without a source (before the Plugin starts, after it stops) there
 * is no price.
 */
@Singleton
public class LastBuyPriceCache
{
	/** The Account's last buy prices over the Plugin session. */
	public interface PersonalSource
	{
		/** The price, or null when there is none or it is not known yet. Never blocks. */
		@Nullable
		Long get(int itemId);

		/** The client saw a buy complete at this price. */
		void set(int itemId, long price);

		/** Drops what it holds. */
		void clear();
	}

	private volatile PersonalSource personal;

	@Inject
	public LastBuyPriceCache()
	{
	}

	/** Routes prices through the Plugin session; null leaves no price known. */
	public void setPersonalSource(@Nullable PersonalSource source)
	{
		personal = source;
	}

	/**
	 * Drops every cached price and every fetch in flight (an Account, Linked
	 * device or origin change). Safe from any thread.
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
	 * The last-buy price for `itemId`, or null if there's no record OR it
	 * isn't known yet (the source fetches it, and a later call sees it once it
	 * lands). Must be called on the client thread.
	 */
	@Nullable
	public Long get(int itemId)
	{
		PersonalSource source = personal;
		return source == null ? null : source.get(itemId);
	}

	/**
	 * Immediately updates the price for `itemId`, bypassing the server round
	 * trip -- for the moment a buy offer completes, since the client already
	 * knows the authoritative price it just paid. Without this, a price cached
	 * (or cached as "no record") before this trade completed would otherwise
	 * linger -- stale, and possibly on the wrong side of break-even.
	 */
	public void set(int itemId, long price)
	{
		PersonalSource source = personal;
		if (source != null)
		{
			source.set(itemId, price);
		}
	}
}
