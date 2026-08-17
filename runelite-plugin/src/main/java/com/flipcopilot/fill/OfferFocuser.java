package com.flipcopilot.fill;

import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.MenuAction;
import net.runelite.api.widgets.Widget;
import net.runelite.client.callback.ClientThread;

/**
 * Opens the GE offer-setup screen's native price or quantity chatbox
 * prompt -- the same prompt {@link OfferFiller} fills once it's already
 * open -- without typing a value into it. This is the "focus shortcut"
 * plans/runelite-plugin.md Commit 8 asks for: move focus into the field so
 * the player can type by hand, don't set anything.
 *
 * Mechanism: simulate the left-click the player would make on the
 * price/quantity box via {@code Client.menuAction(..., MenuAction.CC_OP,
 * ...)}. Neither Flipping Utilities nor Flipping Copilot's own decompiled
 * jars simulate this click -- both bypass the native prompt entirely and
 * write straight to VarClientID.MESLAYERINPUT, same as OfferFiller does
 * once a prompt is already open -- so there's no reference implementation
 * for the "open" step to copy. The menuAction call shape (param0=-1,
 * param1=the packed widget id, MenuAction.CC_OP, id=1 for the widget's
 * first/only option, itemId=-1) is confirmed against a live decompile of
 * quest-helper's QuestBankTabInterface.activateTab, which drives the same
 * kind of programmatic widget click:
 * `client.menuAction(-1, 786558, MenuAction.CC_OP, 1, -1, "Potion store",
 * "")`.
 *
 * The "Set price" / "Set quantity" option text passed here matches what
 * Flipping Copilot's own OfferEditor sets on its custom price/quantity
 * overlay widgets (Widget.setAction(0, "Set price"),
 * Widget.setAction(1, "Set quantity")), mirroring the real widgets' native
 * click option -- but like the widget ids below, this is decompile
 * evidence, not a live client-verified fact, and should be re-checked
 * against a running client (GeWidgetDebugLogger's tree dump) at review
 * time.
 */
@Singleton
public class OfferFocuser
{
	// GE "Set up offer" screen (465, 26): same offer container OfferFiller
	// and SellOfferHighlighter already read from (live-verified there).
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	// Children within the offer container (465, 26) -- same "Quantity:" (30)
	// -> value (34) and "Price per item:" (37) -> value (41) offsets
	// documented in SellOfferHighlighter's class doc comment.
	private static final int GE_OFFER_QUANTITY_VALUE_CHILD = 34;
	private static final int GE_OFFER_PRICE_VALUE_CHILD = 41;

	// MenuAction id for a widget's first (and here, only) left-click option.
	private static final int CC_OP_FIRST_OPTION = 1;
	private static final String SET_PRICE_OPTION = "Set price";
	private static final String SET_QUANTITY_OPTION = "Set quantity";

	private final Client client;
	private final ClientThread clientThread;

	@Inject
	public OfferFocuser(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/**
	 * Opens the price chatbox prompt, as if the player had clicked the price
	 * box themselves. No-op if the offer-setup screen isn't open. Safe to
	 * call from any thread.
	 */
	public void focusPrice()
	{
		clientThread.invokeLater(() -> click(GE_OFFER_PRICE_VALUE_CHILD, SET_PRICE_OPTION));
	}

	/**
	 * Opens the quantity chatbox prompt, as if the player had clicked the
	 * quantity box themselves. No-op if the offer-setup screen isn't open.
	 * Safe to call from any thread.
	 */
	public void focusQuantity()
	{
		clientThread.invokeLater(() -> click(GE_OFFER_QUANTITY_VALUE_CHILD, SET_QUANTITY_OPTION));
	}

	private void click(int childId, String option)
	{
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		Widget field = offerContainer != null ? offerContainer.getChild(childId) : null;
		if (field == null || field.isHidden())
		{
			// Offer container children hide/show together (confirmed live in
			// SellOfferHighlighter) -- hidden means the setup screen isn't
			// the thing currently showing, even though the container's last
			// data is still sitting there stale.
			return;
		}
		client.menuAction(-1, field.getId(), MenuAction.CC_OP, CC_OP_FIRST_OPTION, -1, option, "");
	}
}
