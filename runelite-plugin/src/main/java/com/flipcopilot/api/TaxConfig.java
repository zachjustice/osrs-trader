package com.flipcopilot.api;

import com.google.gson.annotations.SerializedName;
import java.util.List;

/**
 * Mirrors GET /api/tax-config in flip/tradelog/web.py. Field names match the
 * JSON keys via @SerializedName since flip.tax.py's constants are snake_case.
 */
public class TaxConfig
{
	@SerializedName("tax_rate")
	private double taxRate;

	@SerializedName("tax_cap_per_item")
	private long taxCapPerItem;

	@SerializedName("tax_min_price")
	private int taxMinPrice;

	@SerializedName("exempt_item_ids")
	private List<Integer> exemptItemIds;

	// Gson populates fields via reflection on the network path; this
	// constructor exists only so tests can build fixtures without going
	// through JSON.
	public TaxConfig(double taxRate, long taxCapPerItem, int taxMinPrice, List<Integer> exemptItemIds)
	{
		this.taxRate = taxRate;
		this.taxCapPerItem = taxCapPerItem;
		this.taxMinPrice = taxMinPrice;
		this.exemptItemIds = exemptItemIds;
	}

	public double getTaxRate()
	{
		return taxRate;
	}

	public long getTaxCapPerItem()
	{
		return taxCapPerItem;
	}

	public int getTaxMinPrice()
	{
		return taxMinPrice;
	}

	public List<Integer> getExemptItemIds()
	{
		return exemptItemIds;
	}
}
