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
 */
@Singleton
public class LastBuyPriceCache
{
	private final FlipApiClient apiClient;
	private final ClientThread clientThread;

	// Absence of a key means "never fetched"; a present key mapped to null
	// means "fetched, and there's no buy on record" -- both render the same
	// way (no highlight), but only the former should trigger a fetch.
	private final Map<Integer, Integer> priceByItem = new HashMap<>();
	private final Set<Integer> pending = new HashSet<>();

	@Inject
	public LastBuyPriceCache(FlipApiClient apiClient, ClientThread clientThread)
	{
		this.apiClient = apiClient;
		this.clientThread = clientThread;
	}

	/**
	 * The cached last-buy price for `itemId`, or null if there's no record
	 * OR it hasn't been fetched yet (kicking off a fetch in the latter
	 * case). Must be called on the client thread; a fresh fetch's result
	 * only becomes visible on a later call once it lands.
	 */
	@Nullable
	public Integer get(int itemId)
	{
		if (priceByItem.containsKey(itemId))
		{
			return priceByItem.get(itemId);
		}
		if (pending.add(itemId))
		{
			apiClient.fetchLastBuyPrice(itemId, new FlipApiClient.LastBuyPriceCallback()
			{
				@Override
				public void onSuccess(LastBuyPrice result)
				{
					clientThread.invokeLater(() -> {
						priceByItem.put(itemId, result.getLastBuyPrice());
						pending.remove(itemId);
					});
				}

				@Override
				public void onFailure(IOException e)
				{
					clientThread.invokeLater(() -> pending.remove(itemId));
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
	public void set(int itemId, int price)
	{
		priceByItem.put(itemId, price);
	}
}
