package com.flipcopilot.highlight;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.ItemQuote;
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
 * Client-thread-only cache of GET /api/quote/{item_id}, shared by every GE
 * slot that needs "what would the model suggest for this item right now" --
 * so up to 8 open offers don't each fire their own HTTP request per game
 * tick. Modeled on {@link LastBuyPriceCache}, with one difference: a last
 * buy price is a fixed historical fact once fetched, but a model's suggested
 * buy/sell price drifts with the market, so an entry is refetched once it's
 * older than {@link #TTL_MS} rather than being cached forever.
 */
@Singleton
public class QuoteCache
{
	private static final long TTL_MS = 15_000;

	private final FlipApiClient apiClient;
	private final ClientThread clientThread;

	private final Map<Integer, ItemQuote> quoteByItem = new HashMap<>();
	private final Map<Integer, Long> fetchedAtByItem = new HashMap<>();
	private final Set<Integer> pending = new HashSet<>();

	@Inject
	public QuoteCache(FlipApiClient apiClient, ClientThread clientThread)
	{
		this.apiClient = apiClient;
		this.clientThread = clientThread;
	}

	/**
	 * The cached quote for `itemId`, or null if there's no record yet, the
	 * last fetch failed, or the cached entry is stale (kicking off a fetch
	 * in the latter two cases). Must be called on the client thread; a fresh
	 * fetch's result only becomes visible on a later call once it lands.
	 */
	@Nullable
	public ItemQuote get(int itemId)
	{
		Long fetchedAt = fetchedAtByItem.get(itemId);
		boolean fresh = fetchedAt != null && System.currentTimeMillis() - fetchedAt < TTL_MS;
		if (fresh)
		{
			return quoteByItem.get(itemId);
		}
		if (pending.add(itemId))
		{
			apiClient.fetchQuote(itemId, new FlipApiClient.ItemQuoteCallback()
			{
				@Override
				public void onSuccess(ItemQuote itemQuote)
				{
					clientThread.invokeLater(() -> {
						quoteByItem.put(itemId, itemQuote);
						fetchedAtByItem.put(itemId, System.currentTimeMillis());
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
		return quoteByItem.get(itemId);
	}
}
