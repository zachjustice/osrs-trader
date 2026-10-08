package com.flipcopilot.highlight;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.LastBuyPrice;
import java.io.IOException;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Map;
import java.util.Set;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.client.callback.ClientThread;

/**
 * Client-thread-only cache of GET /api/last-buy/{item_id}, shared by every
 * highlighter so up to 8 GE slots plus the offer-setup screen don't each
 * fire their own HTTP request per item per game tick.
 *
 * `HashMap` (not a concurrent map) is safe here because every read and every
 * cache write is done via `ClientThread.invokeLater`, so all access is
 * serialized onto the client thread -- matching the rest of this codebase's
 * convention that `Client`/`Widget` state is only ever touched there.
 *
 * With a Server address set, nothing here asks the loopback server: the price
 * is the Account's, and {@link PersonalSource} (the Plugin session's
 * {@code PersonalPortfolio}, which owns the cache, the bearer and the
 * isolation between Accounts) answers instead.
 */
@Singleton
public class LastBuyPriceCache
{
	/** The Account's last buy prices over the Plugin session, used instead of the loopback server while {@link #active()}. */
	public interface PersonalSource
	{
		/** True with a Server address set. */
		boolean active();

		/** The price, or null when there is none or it is not known yet. Never blocks. */
		@Nullable
		Long get(int itemId);

		/** The client saw a buy complete at this price. */
		void set(int itemId, long price);

		/** Drops what it holds. */
		void clear();
	}

	private final FlipApiClient apiClient;
	private final ClientThread clientThread;
	private volatile PersonalSource personal;

	// Absence of a key means "never fetched"; a present key mapped to null
	// means "fetched, and there's no buy on record" -- both render the same
	// way (no highlight), but only the former should trigger a fetch.
	private final Map<Integer, Long> priceByItem = new HashMap<>();
	private final Set<Integer> pending = new HashSet<>();
	/** Bumped by {@link #clear()}; a reply from an older generation is dropped. */
	private long generation;

	@Inject
	public LastBuyPriceCache(FlipApiClient apiClient, ClientThread clientThread)
	{
		this.apiClient = apiClient;
		this.clientThread = clientThread;
	}

	/** Routes prices through the Plugin session whenever {@code source} is active; null restores local mode only. */
	public void setPersonalSource(@Nullable PersonalSource source)
	{
		personal = source;
	}

	/**
	 * Drops every cached price and every fetch in flight (an Account, Linked
	 * device or origin change). Safe from any thread; it hops to the client
	 * thread for the local maps.
	 */
	public void clear()
	{
		PersonalSource source = personal;
		if (source != null)
		{
			source.clear();
		}
		clientThread.invokeLater(() -> {
			priceByItem.clear();
			pending.clear();
			generation++;
		});
	}

	/**
	 * The cached last-buy price for `itemId`, or null if there's no record
	 * OR it hasn't been fetched yet (kicking off a fetch in the latter
	 * case). Must be called on the client thread; a fresh fetch's result
	 * only becomes visible on a later call once it lands.
	 */
	@Nullable
	public Long get(int itemId)
	{
		PersonalSource source = personal;
		if (source != null && source.active())
		{
			return source.get(itemId);
		}
		if (priceByItem.containsKey(itemId))
		{
			return priceByItem.get(itemId);
		}
		if (pending.add(itemId))
		{
			final long requested = generation;
			apiClient.fetchLastBuyPrice(itemId, new FlipApiClient.LastBuyPriceCallback()
			{
				@Override
				public void onSuccess(LastBuyPrice result)
				{
					clientThread.invokeLater(() -> {
						if (requested != generation)
						{
							return;
						}
						priceByItem.put(itemId, result.getLastBuyPrice());
						pending.remove(itemId);
					});
				}

				@Override
				public void onFailure(IOException e)
				{
					clientThread.invokeLater(() -> {
						if (requested == generation)
						{
							pending.remove(itemId);
						}
					});
				}
			});
		}
		return null;
	}

	/**
	 * Immediately updates the cached price for `itemId`, bypassing the
	 * server round trip -- called by {@link com.flipcopilot.offers.OfferTracker}
	 * the moment a buy offer completes, since the client already knows the
	 * authoritative price it just paid. Without this, {@link #get} never
	 * re-fetches once an item has been looked up once, so a price cached
	 * (or cached as "no record") before this trade completed would
	 * otherwise linger -- stale, and possibly on the wrong side of
	 * break-even -- for the rest of the session.
	 */
	public void set(int itemId, long price)
	{
		PersonalSource source = personal;
		if (source != null && source.active())
		{
			source.set(itemId, price);
			return;
		}
		priceByItem.put(itemId, price);
	}
}
