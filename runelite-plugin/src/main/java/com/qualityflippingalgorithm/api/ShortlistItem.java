package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/**
 * One row of the `items` array of a POST /api/recommendations response
 * (RecommendationSet).
 */
public class ShortlistItem
{
	@SerializedName("item_id")
	private int itemId;

	private String name;

	private int buy;

	private int sell;

	private int qty;

	@SerializedName("net_unit")
	private double netUnit;

	@SerializedName("e_profit")
	private double eProfit;

	private double score;

	@SerializedName("slot_hours")
	private double slotHours;
	@SerializedName("expected_bought")
	private double expectedBought;
	@SerializedName("expected_sold")
	private double expectedSold;

	public double getSlotHours() { return slotHours; }
	public double getExpectedBought() { return expectedBought; }
	public double getExpectedSold() { return expectedSold; }

	// The wiki's own last-trade prices (not the fitted buy/sell suggestion
	// above) -- null if the item was absent from the wiki's /latest snapshot.
	@SerializedName("insta_buy")
	@Nullable
	private Integer instaBuy;

	@SerializedName("insta_sell")
	@Nullable
	private Integer instaSell;

	// The operator's own most recent offers for this item, pre-tax -- null if
	// they've never bought/sold it (per the server's offer ledger).
	@SerializedName("last_buy_price")
	@Nullable
	private Long lastBuyPrice;

	@SerializedName("last_sell_price")
	@Nullable
	private Long lastSellPrice;

	// Every authenticated recommendation item has a priced plan, so full_qty
	// must be present and numeric on the wire. The transport validates this
	// before decoding.
	@SerializedName("full_qty")
	@Nullable
	private Integer fullQty;

	@SerializedName("remaining_buy_limit")
	private long remainingBuyLimit;

	public int getItemId()
	{
		return itemId;
	}

	public String getName()
	{
		return name;
	}

	public int getBuy()
	{
		return buy;
	}

	public int getSell()
	{
		return sell;
	}

	public int getQty()
	{
		return qty;
	}

	public double getNetUnit()
	{
		return netUnit;
	}

	public double getEProfit()
	{
		return eProfit;
	}

	public double getScore()
	{
		return score;
	}

	@Nullable
	public Integer getInstaBuy()
	{
		return instaBuy;
	}

	@Nullable
	public Integer getInstaSell()
	{
		return instaSell;
	}

	@Nullable
	public Long getLastBuyPrice()
	{
		return lastBuyPrice;
	}

	@Nullable
	public Long getLastSellPrice()
	{
		return lastSellPrice;
	}

	@Nullable
	public Integer getFullQty()
	{
		return fullQty;
	}

	public long getRemainingBuyLimit()
	{
		return remainingBuyLimit;
	}
}
