package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.HeldBuy;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.highlight.BreakEven;
import java.util.List;
import javax.annotation.Nullable;

/** Unsold purchases only. Keep exact aggregate cost through the projection. */
public final class Holding
{
	final long bought;
	final long remaining;
	@Nullable final Long cost;

	private Holding(long bought, long remaining, @Nullable Long cost)
	{
		this.bought = bought;
		this.remaining = remaining;
		this.cost = cost;
	}

	@Nullable
	static Holding of(@Nullable List<HeldBuy> purchases, int itemId)
	{
		if (purchases == null)
		{
			return null;
		}
		long bought = 0;
		long remaining = 0;
		Long cost = 0L;
		for (HeldBuy buy : purchases)
		{
			if (buy.itemId() == itemId)
			{
				bought += buy.bought();
				remaining += buy.remaining();
				cost = cost == null || buy.cost() == null ? null : cost + buy.cost();
			}
		}
		return new Holding(bought, remaining, remaining == 0 ? null : cost);
	}

	@Nullable
	public static Long remaining(@Nullable List<HeldBuy> purchases, int itemId)
	{
		Holding holding = of(purchases, itemId);
		return holding == null ? null : holding.remaining;
	}

	@Nullable
	Long breakEven(int itemId, @Nullable TaxConfig tax)
	{
		// Integer proceeds must cover the fractional average cost too.
		return cost == null || tax == null ? null
			: BreakEven.breakEvenPrice(1 + (cost - 1) / remaining, itemId, tax);
	}
}
