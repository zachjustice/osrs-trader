package com.flipcopilot.highlight;

import com.flipcopilot.api.TaxConfig;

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
	// Linear estimate (ignoring the floor) is off by at most a few gp; this
	// window comfortably covers that rounding slack without an unbounded
	// search.
	private static final int SEARCH_WINDOW = 5;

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
		// Exempt items owe no tax at any price, so the linear estimate must
		// use rate 0 for them -- otherwise it lands ~2% away from the true
		// (exact) break-even and the fixed search window below misses it.
		double rate = taxConfig.getExemptItemIds().contains(itemId) ? 0.0 : taxConfig.getTaxRate();
		long estimate = rate >= 1.0 ? lastBuyPrice : (long) Math.ceil(lastBuyPrice / (1.0 - rate));
		long lo = Math.max(0, estimate - SEARCH_WINDOW);
		long hi = estimate + SEARCH_WINDOW;
		for (long s = lo; s <= hi; s++)
		{
			if (netProceeds(s, itemId, taxConfig) >= lastBuyPrice)
			{
				return s;
			}
		}
		return estimate;
	}
}
