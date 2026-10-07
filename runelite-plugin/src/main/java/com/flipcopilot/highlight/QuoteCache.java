package com.flipcopilot.highlight;

import com.flipcopilot.FlipCopilotConfig;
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
 *
 * A quote is only meaningful under the trade horizon it was priced for, so
 * the tier is read from config on every fetch and {@link #clear()} drops the
 * whole cache when the operator picks a different one -- a 30-minute quote
 * left on screen under the 8-hour tier would be a wrong number, not a stale
 * one.
 *
 * With a Server address set, nothing here asks the loopback server: the
 * quote is the Account's, and {@link PersonalSource} (the Plugin session's
 * {@code PersonalQuotes}, which owns the 60-second cache, the coalescing and
 * the shared back-off) answers instead.
 */
@Singleton
public class QuoteCache
{
	private static final long TTL_MS = 15_000;

	/** The Account's quotes over the Plugin session, used instead of the loopback server while {@link #active()}. */
	public interface PersonalSource
	{
		/** True with a Server address set. */
		boolean active();

		/** The Quote to show for the item at the trade horizon, or null when none is known yet. Never blocks. */
		@Nullable
		ItemQuote quote(int itemId, int horizonMinutes);

		/** Drops what it holds (the trade horizon changed). */
		void clear();
	}

	private final FlipApiClient apiClient;
	private final ClientThread clientThread;
	private final FlipCopilotConfig config;
	private volatile PersonalSource personal;

	private final Map<Integer, ItemQuote> quoteByItem = new HashMap<>();
	private final Map<Integer, Long> fetchedAtByItem = new HashMap<>();
	private final Set<Integer> pending = new HashSet<>();

	/** Bumped by {@link #clear()}; a response from an older generation was priced under a trade horizon that is no longer selected, so it is dropped on arrival. Client-thread-only, like every other field here. */
	private long generation;

	@Inject
	public QuoteCache(FlipApiClient apiClient, ClientThread clientThread, FlipCopilotConfig config)
	{
		this.apiClient = apiClient;
		this.clientThread = clientThread;
		this.config = config;
	}

	/** Routes quotes through the Plugin session whenever {@code source} is active; null restores local mode only. */
	public void setPersonalSource(@Nullable PersonalSource source)
	{
		personal = source;
	}

	/**
	 * Drops every cached quote and every fetch in flight. Called when the
	 * operator changes the trade horizon: those quotes were priced under the
	 * previous tier, and an in-flight one would land under the new tier's
	 * label. Safe to call from any thread -- it hops to the client thread
	 * itself, the only thread that ever touches these maps.
	 */
	public void clear()
	{
		PersonalSource source = personal;
		if (source != null)
		{
			source.clear();
		}
		clientThread.invokeLater(() -> {
			quoteByItem.clear();
			fetchedAtByItem.clear();
			// Clearing `pending` too means a request in flight no longer
			// blocks a refetch; its own callback still writes an entry, which
			// the next get() then finds stale-or-wrong-tier only after TTL.
			// So drop it on arrival instead -- see the generation check below.
			pending.clear();
			generation++;
		});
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
		PersonalSource source = personal;
		if (source != null && source.active())
		{
			return source.quote(itemId, config.tradeHorizonTier().minutes());
		}
		Long fetchedAt = fetchedAtByItem.get(itemId);
		boolean fresh = fetchedAt != null && System.currentTimeMillis() - fetchedAt < TTL_MS;
		if (fresh)
		{
			return quoteByItem.get(itemId);
		}
		if (pending.add(itemId))
		{
			final long requested = generation;
			apiClient.fetchQuote(itemId, config.tradeHorizonTier().minutes(), new FlipApiClient.ItemQuoteCallback()
			{
				@Override
				public void onSuccess(ItemQuote itemQuote)
				{
					clientThread.invokeLater(() -> {
						if (requested != generation)
						{
							// Priced under a trade horizon the operator has
							// since changed away from.
							return;
						}
						quoteByItem.put(itemId, itemQuote);
						fetchedAtByItem.put(itemId, System.currentTimeMillis());
						pending.remove(itemId);
					});
				}

				@Override
				public void onFailure(IOException e)
				{
					clientThread.invokeLater(() -> {
						if (requested != generation)
						{
							return;
						}
						pending.remove(itemId);
					});
				}
			});
		}
		return quoteByItem.get(itemId);
	}
}
