package com.flipcopilot.fill;

import java.util.Arrays;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;
import net.runelite.api.Client;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.MenuAction;
import net.runelite.api.widgets.Widget;
import net.runelite.client.callback.ClientThread;

/**
 * Clicks an empty GE slot on the GE Overview to start a new Buy or Sell
 * offer. Buy and Sell are two separate actions exposed on that SAME slot
 * widget (465, 7+slot) -- not a separate chooser screen, which an earlier
 * version of this class wrongly assumed: it searched the "Set up offer"
 * container (465, 26, SETUP) for a Buy/Sell choice, but SETUP stays HIDDEN
 * until AFTER a slot's already been clicked. On the GE Overview itself (the
 * screen this hotkey is actually meant to fire from -- no slot clicked yet)
 * that search always found nothing, which is why live feedback (2026-08-18)
 * confirmed the hotkeys did nothing there. This version clicks the empty
 * slot widget directly instead.
 *
 * Which slot is empty is read from the typed
 * {@code Client.getGrandExchangeOffers()} API -- the same source
 * {@code GeOverviewHighlighter} already uses for slot state, not guessed
 * from widget text -- and the first empty slot (lowest index) is clicked,
 * same as a player would naturally reach for whichever empty box appears
 * first.
 *
 * The exact action text for either option on an empty slot is still
 * UNVERIFIED against a live client: no public RuneLite source (including
 * the installed Flipping Utilities/Flipping Copilot decompiles
 * {@link OfferFocuser} cites) references it, since neither plugin interacts
 * with starting a new offer at all -- both only drive the price/quantity
 * entry that comes after an item's already picked. The candidate lists
 * below are a best guess pending one live check; if none of them match,
 * {@link WidgetSearch#findByAction} no-ops and this class logs the real
 * tree instead of guessing further (see {@link WidgetSearch}'s class doc
 * comment for why that beats guessing: a stray click here is a real,
 * uncancellable step toward a real offer).
 */
@Slf4j
@Singleton
public class GeOfferTypeClicker
{
	// Same top-level GE group OfferFiller/OfferFocuser/SellOfferHighlighter
	// already use.
	private static final int GE_GROUP = 465;
	// "Set up offer" (SETUP) -- checked here only to bail out if a DIFFERENT
	// offer is already mid-setup, in which case none of the Overview's own
	// slot widgets are the relevant target right now.
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	// Slot containers -- same base/count GeOverviewHighlighter already uses
	// (slot i -> child SLOT_CHILD_BASE+i).
	private static final int SLOT_CHILD_BASE = 7;
	private static final int SLOT_COUNT = 8;

	private static final String[] BUY_OPTION_CANDIDATES = {
		"Offer to buy items", "Offer to buy item", "Buy items", "Buy"
	};
	private static final String[] SELL_OPTION_CANDIDATES = {
		"Offer to sell items", "Offer to sell item", "Sell items", "Sell"
	};

	private final Client client;
	private final ClientThread clientThread;

	@Inject
	public GeOfferTypeClicker(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/**
	 * Clicks an empty GE slot's "Buy" action, as if the player had clicked
	 * it themselves. No-op if the GE isn't open, another offer is already
	 * mid-setup, or every slot is full. Safe to call from any thread.
	 */
	public void clickBuy()
	{
		clientThread.invokeLater(() -> click(BUY_OPTION_CANDIDATES));
	}

	/** Same as {@link #clickBuy()} for the "Sell" action. Safe to call from any thread. */
	public void clickSell()
	{
		clientThread.invokeLater(() -> click(SELL_OPTION_CANDIDATES));
	}

	private void click(String[] candidates)
	{
		if (client.getWidget(GE_GROUP, 0) == null)
		{
			// GE isn't open at all.
			return;
		}
		Widget setupContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		if (setupContainer != null && !setupContainer.isHidden())
		{
			// Already mid-setup for a different offer -- the Overview's own
			// slot widgets aren't the relevant target right now.
			return;
		}

		Widget emptySlot = firstEmptySlotWidget();
		if (emptySlot == null)
		{
			// No empty slot to start a new offer in.
			return;
		}

		for (String option : candidates)
		{
			Widget target = WidgetSearch.findByAction(emptySlot, option, WidgetSearch.DEFAULT_MAX_SEARCH_DEPTH);
			if (target != null)
			{
				int id = WidgetSearch.indexOf(target.getActions(), option) + 1;
				log.warn("offer-type click: widget={} index={} id={} option=\"{}\"", target.getId(), target.getIndex(), id, option);
				client.menuAction(target.getIndex(), target.getId(), MenuAction.CC_OP, id, -1, option, "");
				return;
			}
		}
		log.warn("offer-type click: none of {} found under empty slot widget {} -- dumping its tree so the real action text can be identified",
			Arrays.toString(candidates), emptySlot.getId());
		WidgetSearch.dumpTree(emptySlot);
	}

	@Nullable
	private Widget firstEmptySlotWidget()
	{
		GrandExchangeOffer[] offers = client.getGrandExchangeOffers();
		for (int slot = 0; slot < SLOT_COUNT && slot < offers.length; slot++)
		{
			if (offers[slot].getState() == GrandExchangeOfferState.EMPTY)
			{
				Widget widget = client.getWidget(GE_GROUP, SLOT_CHILD_BASE + slot);
				if (widget != null)
				{
					return widget;
				}
			}
		}
		return null;
	}
}
