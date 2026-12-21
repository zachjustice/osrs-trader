package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/**
 * One item's free sell guidance for a {@code free_exhausted} Character
 * (internal/tradelog/web/sell_guidance.go's {@code sellGuidance}): the units
 * of buys counted against the Free allowance still waiting for a sell, and
 * those buys still active. It carries no buy price or quantity, so nothing
 * built from it can start a new trade.
 */
public final class SellGuidance
{
	@SerializedName("item_id")
	private int itemId;
	private String name;
	private long units;
	@SerializedName("active_buy_offers")
	private int activeBuyOffers;
	@Nullable
	private Integer sell;

	public int itemId() { return itemId; }
	public String name() { return name; }
	/** Units held and not already in an active sell Offer. */
	public long units() { return units; }
	/** Counted buy Offers still active in the game read. */
	public int activeBuyOffers() { return activeBuyOffers; }
	/** The proposed sell price, or null when the server has none. */
	@Nullable public Integer sell() { return sell; }
}
