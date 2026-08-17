package com.flipcopilot.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/**
 * Mirrors GET /api/last-buy/{item_id} in flip/tradelog/web.py.
 */
public class LastBuyPrice
{
	@SerializedName("item_id")
	private int itemId;

	@SerializedName("last_buy_price")
	@Nullable
	private Integer lastBuyPrice;

	public int getItemId()
	{
		return itemId;
	}

	@Nullable
	public Integer getLastBuyPrice()
	{
		return lastBuyPrice;
	}
}
