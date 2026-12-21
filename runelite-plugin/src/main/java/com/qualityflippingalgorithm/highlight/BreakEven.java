package com.qualityflippingalgorithm.highlight;

import com.qualityflippingalgorithm.api.TaxConfig;

/**
 * Java port of flip/tax.py:101-118's `ge_tax` arithmetic (floor, 5M cap,
 * 50gp floor, exemption set), plus a break-even sell price derived from it.
 * flip/tax.py stays the single source of truth: this only exists so the
 * price-box highlight can react per game tick with no network round trip
 * (the tax constants themselves are fetched from /api/tax-config, never
 * hardcoded here).
 */
public final class BreakEven
{
	private BreakEven()
	{
	}

	/** Tax owed per unit sold at `sellPrice`, mirroring flip/tax.py's `ge_tax`. */
	public static long taxPerUnit(long sellPrice, int itemId, TaxConfig taxConfig)
	{
		if (taxConfig.getExemptItemIds().contains(itemId) || sellPrice < taxConfig.getTaxMinPrice())
		{
			return 0;
		}
		long tax = (long) (sellPrice * taxConfig.getTaxRate());
		return Math.min(tax, taxConfig.getTaxCapPerItem());
	}

	/** After-tax proceeds per unit sold at `sellPrice`. */
	public static long netProceeds(long sellPrice, int itemId, TaxConfig taxConfig)
	{
		return sellPrice - taxPerUnit(sellPrice, itemId, taxConfig);
	}

	/**
	 * The smallest sell price whose after-tax proceeds are at least
	 * `lastBuyPrice` -- i.e. the price at or above which selling is
	 * break-even-or-better against the recorded cost basis.
	 */
	public static long breakEvenPrice(long lastBuyPrice, int itemId, TaxConfig taxConfig)
	{
		if (lastBuyPrice <= 0)
		{
			return 0;
		}
		if (taxConfig.getExemptItemIds().contains(itemId) || lastBuyPrice < taxConfig.getTaxMinPrice())
		{
			return lastBuyPrice;
		}
		// Proceeds never exceed the price, and from the tax floor up they never
		// fall as the price rises, so binary search between the cost and the
		// cost plus the cap (which always covers it). A percentage estimate
		// overshoots once the cap applies.
		long lo = Math.max(lastBuyPrice, taxConfig.getTaxMinPrice());
		long hi = lastBuyPrice + Math.max(0, taxConfig.getTaxCapPerItem());
		while (lo < hi)
		{
			long mid = lo + (hi - lo) / 2;
			if (netProceeds(mid, itemId, taxConfig) >= lastBuyPrice)
			{
				hi = mid;
			}
			else
			{
				lo = mid + 1;
			}
		}
		return lo;
	}
}
