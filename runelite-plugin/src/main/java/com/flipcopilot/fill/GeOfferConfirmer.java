package com.flipcopilot.fill;

import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;
import net.runelite.api.Client;
import net.runelite.api.MenuAction;
import net.runelite.api.widgets.Widget;
import net.runelite.client.callback.ClientThread;

/**
 * Clicks the GE "Set up offer" screen's Confirm button, as if the player had
 * clicked it themselves -- the confirmOfferHotkey (default Enter) this class
 * backs. No-ops unless the offer-setup screen is open AND neither the price
 * nor the quantity chatbox prompt is showing (varc 5 == 0): those prompts
 * have their own Enter semantics (typing/committing a value into the box),
 * so this class must never fire while either is open, only once the player
 * is back on the setup screen itself with both values already set.
 *
 * GE_OFFER_CONFIRM_CHILD (465,30) is InterfaceID.GeOffers.SETUP_CONFIRM, a
 * top-level sibling of GE_OFFER_CONTAINER_CHILD (465,26 == SETUP) and
 * OfferFiller's GE_OFFER_TEXT_CHILD (465,27 == SETUP_DESC) -- fetched
 * directly via Client.getWidget, not nested under the container, matching
 * how OfferFiller already reads 465,27 the same way.
 */
@Slf4j
@Singleton
public class GeOfferConfirmer
{
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	private static final int GE_OFFER_CONFIRM_CHILD = 30;
	private static final String CONFIRM_OPTION = "Confirm";

	private static final int VARC_CHATBOX_STATE_INDEX = 5;
	private static final int VARC_CHATBOX_STATE_CLOSED = 0;

	private final Client client;
	private final ClientThread clientThread;

	@Inject
	public GeOfferConfirmer(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/**
	 * Clicks the offer-setup screen's Confirm button, as if the player had
	 * clicked it themselves. No-op if the "Set up offer" screen isn't open,
	 * a chatbox prompt (price, quantity, or otherwise) is currently showing,
	 * or no Confirm action is found. Safe to call from any thread.
	 */
	public void confirm()
	{
		clientThread.invokeLater(this::click);
	}

	private void click()
	{
		if (client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) != VARC_CHATBOX_STATE_CLOSED)
		{
			// A price/quantity (or other) chatbox prompt is open -- Enter
			// belongs to that box, not the Confirm button.
			return;
		}
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		if (offerContainer == null || offerContainer.isHidden())
		{
			// "Set up offer" screen isn't open.
			return;
		}
		Widget confirmWidget = client.getWidget(GE_GROUP, GE_OFFER_CONFIRM_CHILD);
		if (confirmWidget == null || confirmWidget.isHidden())
		{
			// Confirm button not available right now.
			return;
		}

		Widget target = WidgetSearch.findByAction(confirmWidget, CONFIRM_OPTION, WidgetSearch.DEFAULT_MAX_SEARCH_DEPTH);
		if (target == null)
		{
			log.warn("confirm click: no widget under {},{} exposes action \"{}\" -- dumping its tree so the real widget can be identified",
				GE_GROUP, GE_OFFER_CONFIRM_CHILD, CONFIRM_OPTION);
			WidgetSearch.dumpTree(confirmWidget);
			return;
		}

		int id = WidgetSearch.indexOf(target.getActions(), CONFIRM_OPTION) + 1;
		int index = target.getIndex();
		log.warn("confirm click: widget={} index={} id={} option=\"{}\"", target.getId(), index, id, CONFIRM_OPTION);
		client.menuAction(index, target.getId(), MenuAction.CC_OP, id, -1, CONFIRM_OPTION, "");
	}
}
