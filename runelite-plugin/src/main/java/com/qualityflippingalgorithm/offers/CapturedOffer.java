package com.qualityflippingalgorithm.offers;

import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;

/** The values a live callback carried, read once on the client thread. */
public final class CapturedOffer implements GrandExchangeOffer
{
	private final int quantitySold;
	private final int itemId;
	private final int totalQuantity;
	private final long price;
	private final long spent;
	private final GrandExchangeOfferState state;

	public final int slot;
	public final String itemName;

	public CapturedOffer(int slot, GrandExchangeOffer offer, String itemName)
	{
		this.slot = slot;
		this.itemName = itemName;
		quantitySold = offer.getQuantitySold();
		itemId = offer.getItemId();
		totalQuantity = offer.getTotalQuantity();
		price = offer.getPrice();
		spent = offer.getSpent();
		state = offer.getState();
	}

	@Override
	public int getQuantitySold()
	{
		return quantitySold;
	}

	@Override
	public int getItemId()
	{
		return itemId;
	}

	@Override
	public int getTotalQuantity()
	{
		return totalQuantity;
	}

	@Override
	public long getPrice()
	{
		return price;
	}

	@Override
	public long getSpent()
	{
		return spent;
	}

	@Override
	public GrandExchangeOfferState getState()
	{
		return state;
	}
}
