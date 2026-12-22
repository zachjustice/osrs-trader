package com.qualityflippingalgorithm.history;

import com.qualityflippingalgorithm.OfferStatus;
import java.awt.Rectangle;
import javax.annotation.Nullable;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;

/**
 * Identifies a history view by its item and one-based Offer status slot.
 * Offer Setup uses slot zero, so inspecting the same item starts a new view.
 */
final class OfferScreen
{
	static final OfferScreen NONE = new OfferScreen(-1, 0);

	// Widget and var ids shared with OfferFiller and QfaPlugin, live-verified there.
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	private static final int GE_OFFER_TYPE_CHILD = 20;
	private static final int VARP_CURRENT_GE_ITEM = 1151;
	private static final String BUY_OFFER_LABEL = "Buy offer";
	private static final String SELL_OFFER_LABEL = "Sell offer";
	// 0 is the plain chat view; Item Search (14) and the numeric prompts (7, 30) own the Chatbox.
	private static final int VARC_CHATBOX_STATE_INDEX = 5;
	private static final int VARC_CHATBOX_STATE_CHAT = 0;

	private static final int CHATBOX_GROUP = 162;
	private static final int CHATBOX_ROOT_CHILD = 0;
	// The chat tab buttons along the Chatbox's bottom edge stay usable below the graph.
	static final int CHAT_BUTTONS_HEIGHT = 23;
	static final int MIN_WIDTH = 300;
	static final int MIN_HEIGHT = 90;

	final int itemId;
	private final int slot;

	private OfferScreen(int itemId, int slot)
	{
		this.itemId = itemId;
		this.slot = slot;
	}

	boolean sameOffer(OfferScreen other)
	{
		return itemId == other.itemId && slot == other.slot;
	}

	static OfferScreen read(Client client)
	{
		OfferStatus status = OfferStatus.read(client);
		if (status != null)
		{
			return status.itemId > 0 ? new OfferScreen(status.itemId, status.slot) : NONE;
		}
		Widget offer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		if (offer == null || offer.isHidden())
		{
			return NONE;
		}
		Widget type = offer.getChild(GE_OFFER_TYPE_CHILD);
		String label = type != null ? type.getText() : null;
		int itemId = client.getVarpValue(VARP_CURRENT_GE_ITEM);
		if (!BUY_OFFER_LABEL.equals(label) && !SELL_OFFER_LABEL.equals(label) || itemId < 1)
		{
			return NONE;
		}
		return new OfferScreen(itemId, 0);
	}

	/** Prompts and Item Search hide the graph without changing the offer. */
	@Nullable
	static Rectangle chatArea(Client client)
	{
		if (client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) != VARC_CHATBOX_STATE_CHAT)
		{
			return null;
		}
		Widget chatbox = client.getWidget(CHATBOX_GROUP, CHATBOX_ROOT_CHILD);
		Rectangle bounds = chatbox != null && !chatbox.isHidden() ? chatbox.getBounds() : null;
		if (bounds == null || bounds.width < MIN_WIDTH || bounds.height - CHAT_BUTTONS_HEIGHT < MIN_HEIGHT)
		{
			return null;
		}
		return new Rectangle(bounds.x, bounds.y, bounds.width, bounds.height - CHAT_BUTTONS_HEIGHT);
	}
}
