package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * Mirrors GET /api/flips: every FIFO-matched lot the
 * server derived from the account's offer history, grouped by item.
 *
 * Only the three per-lot figures the Stats card needs are declared -- Gson
 * drops the rest of each lot (prices, uuids, standing time) on the floor.
 * The server's own `totals` block is deliberately NOT read: it covers the
 * whole response, and the card slices the lots into its own time windows
 * locally (see {@link com.qualityflippingalgorithm.ui.StatsLedger}), so a totals field
 * here would only ever be a second, disagreeing source for "All".
 *
 * Matched lots are the whole point: a sell with no buy to pair against (loot
 * the operator offloaded) never becomes a lot, so reading this endpoint is
 * what makes the card count flips and nothing else.
 */
public class FlipStats
{
	@Nullable
	private List<Item> items;

	@SerializedName("held_buys")
	@Nullable
	private List<HeldBuy> heldBuys;

	/** Missing evidence is different from a confirmed empty balance. */
	@Nullable
	public List<HeldBuy> getHeldBuys()
	{
		return heldBuys;
	}

	public List<Item> getItems()
	{
		return items != null ? items : Collections.emptyList();
	}

	public static class Item
	{
		@Nullable
		private List<Lot> lots;

		public List<Lot> getLots()
		{
			return lots != null ? lots : Collections.emptyList();
		}
	}

	/** One buy quantity paired against one sell quantity. */
	public static class Lot
	{
		/**
		 * When the sell side finished -- the moment the server recognizes the
		 * profit, and so the timestamp every window filters on. Null when the
		 * offer record carried no completion time; such lots are dropped
		 * rather than guessed at.
		 */
		@SerializedName("sell_completed_at_ms")
		@Nullable
		private Long sellCompletedAtMs;

		/** After-tax gold on this lot. Negative on a loss. */
		private long profit;

		@SerializedName("buy_cost")
		private long buyCost;

		@Nullable
		public Long getSellCompletedAtMs()
		{
			return sellCompletedAtMs;
		}

		public long getProfit()
		{
			return profit;
		}

		public long getBuyCost()
		{
			return buyCost;
		}
	}
}
