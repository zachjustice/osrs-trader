package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * Character-scoped Flips. The server matches lots and reports exact money.
 * History and Stats derive local totals from those lots. Outstanding purchases
 * are separate and never contribute to realized results.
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
		@SerializedName("item_id")
		private int itemId;
		@SerializedName("item_name")
		private String itemName;
		private long qty;
		@SerializedName("buy_price")
		private long buyPrice;
		@SerializedName("sell_price")
		private long sellPrice;
		@SerializedName("buy_completed_at_ms")
		@Nullable private Long buyCompletedAtMs;
		private long tax;

		public int getItemId() { return itemId; }
		public String getItemName() { return itemName == null || itemName.isBlank() ? "Item #" + itemId : itemName; }
		public long getQty() { return qty; }
		public long getBuyPrice() { return buyPrice; }
		public long getSellPrice() { return sellPrice; }
		@Nullable public Long getBuyCompletedAtMs() { return buyCompletedAtMs; }
		public long getTax() { return tax; }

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
