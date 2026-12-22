package com.qualityflippingalgorithm.history;

import com.qualityflippingalgorithm.OfferSetup;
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
		Widget offer = OfferSetup.visible(client);
		if (offer == null || !OfferSetup.hasOfferType(offer))
		{
			return NONE;
		}
		int itemId = OfferSetup.item(client);
		return itemId > 0 ? new OfferScreen(itemId, 0) : NONE;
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
