package com.qualityflippingalgorithm.history;

import java.awt.Rectangle;
import javax.annotation.Nullable;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;

/**
 * What the graph needs from the game in one read: the item chosen in buy
 * or sell Offer Setup, and the Chatbox area to draw in when the graph may
 * show now. Item Search, Price and Quantity Prompts and any other Chatbox
 * input leave the item set but no area, so the snapshot survives them.
 * The GE Overview, an Offer status screen and leaving the GE have no item.
 */
final class OfferSetupScreen
{
	static final int NO_ITEM = -1;
	static final OfferSetupScreen NONE = new OfferSetupScreen(NO_ITEM, null);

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
	@Nullable
	final Rectangle area;

	OfferSetupScreen(int itemId, @Nullable Rectangle area)
	{
		this.itemId = itemId;
		this.area = area;
	}

	static int selectedItem(Client client)
	{
		Widget offer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		if (offer == null || offer.isHidden())
		{
			return NO_ITEM;
		}
		Widget type = offer.getChild(GE_OFFER_TYPE_CHILD);
		String label = type != null ? type.getText() : null;
		int itemId = client.getVarpValue(VARP_CURRENT_GE_ITEM);
		if (!BUY_OFFER_LABEL.equals(label) && !SELL_OFFER_LABEL.equals(label) || itemId < 1)
		{
			return NO_ITEM;
		}
		return itemId;
	}

	static OfferSetupScreen read(Client client)
	{
		int itemId = selectedItem(client);
		if (itemId == NO_ITEM)
		{
			return NONE;
		}
		if (client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) != VARC_CHATBOX_STATE_CHAT)
		{
			return new OfferSetupScreen(itemId, null);
		}
		Widget chatbox = client.getWidget(CHATBOX_GROUP, CHATBOX_ROOT_CHILD);
		Rectangle bounds = chatbox != null && !chatbox.isHidden() ? chatbox.getBounds() : null;
		if (bounds == null || bounds.width < MIN_WIDTH || bounds.height - CHAT_BUTTONS_HEIGHT < MIN_HEIGHT)
		{
			return new OfferSetupScreen(itemId, null);
		}
		return new OfferSetupScreen(itemId, new Rectangle(bounds.x, bounds.y, bounds.width, bounds.height - CHAT_BUTTONS_HEIGHT));
	}
}
