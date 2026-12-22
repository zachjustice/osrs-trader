package com.qualityflippingalgorithm;

import javax.annotation.Nullable;
import net.runelite.api.Client;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.gameval.InterfaceID;
import net.runelite.api.gameval.VarbitID;
import net.runelite.api.widgets.Widget;

/**
 * The open GE Offer status screen. The setup item varp stays stale here.
 * After collection the screen can still be open with no item, so the
 * Sidebar can keep its viewing item while the graph stops immediately.
 */
public final class OfferStatus
{
	private static final int NO_ITEM = -1;

	public final int slot;
	public final int itemId;

	private OfferStatus(int slot, int itemId)
	{
		this.slot = slot;
		this.itemId = itemId;
	}

	@Nullable
	public static OfferStatus read(Client client)
	{
		Widget details = client.getWidget(InterfaceID.GeOffers.DETAILS);
		if (details == null || details.isHidden())
		{
			return null;
		}
		int slot = client.getVarbitValue(VarbitID.GE_SELECTEDSLOT);
		return new OfferStatus(slot, detailsScreenItemId(slot, client.getGrandExchangeOffers()));
	}

	// The selected slot is one-based, the offers array zero-based.
	static int detailsScreenItemId(int selectedSlot, GrandExchangeOffer[] offers)
	{
		int slot = selectedSlot - 1;
		if (offers == null || slot < 0 || slot >= offers.length)
		{
			return NO_ITEM;
		}
		GrandExchangeOffer offer = offers[slot];
		if (offer == null || offer.getState() == GrandExchangeOfferState.EMPTY)
		{
			return NO_ITEM;
		}
		int itemId = offer.getItemId();
		return itemId > 0 ? itemId : NO_ITEM;
	}
}
