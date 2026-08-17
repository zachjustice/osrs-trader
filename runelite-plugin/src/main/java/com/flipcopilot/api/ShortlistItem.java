package com.flipcopilot.api;

import com.google.gson.annotations.SerializedName;

/**
 * One row of GET /api/live-shortlist's `items` array in flip/tradelog/web.py
 * (`_serialize_shortlist`), mirroring `_print_shortlist`'s columns in
 * flip/cli.py.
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
}
