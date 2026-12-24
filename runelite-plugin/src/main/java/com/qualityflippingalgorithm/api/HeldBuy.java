package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/** One outstanding purchase from the Character's unfiltered Flips response. */
public final class HeldBuy
{
	@SerializedName("item_id")
	private int itemId;
	@SerializedName("item_name")
	private String name;
	private long bought;
	private long remaining;
	@Nullable
	private Long cost;
	@Nullable
	@SerializedName("bought_at_ms")
	private Long boughtAtMs;

	public int itemId() { return itemId; }
	public String name() { return name; }
	public long bought() { return bought; }
	public long remaining() { return remaining; }
	/** Exact cost of only the unsold units. */
	@Nullable public Long cost() { return cost; }
	@Nullable public Long boughtAtMs() { return boughtAtMs; }
}
