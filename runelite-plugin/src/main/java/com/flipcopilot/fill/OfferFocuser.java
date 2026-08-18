package com.flipcopilot.fill;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.IdentityHashMap;
import java.util.List;
import java.util.Set;
import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;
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
 * for the "open" step to copy.
 *
 * Three earlier attempts at this failed live:
 * 1. Hardcoded option text ("Set price"/"Set quantity", copied from
 *    Flipping Copilot's own custom overlay widget, not the real client)
 *    with a hardcoded id=1.
 * 2. Real option text ("Enter price"/"Enter quantity") but still clicked
 *    via {@code offerContainer.getChild(34 or 41)} -- live logging showed
 *    that lookup doesn't return a distinct quantity/price widget at all;
 *    it returns something reporting the *offer container's own* id
 *    (465,26) with a null actions array, so every click landed on a
 *    non-clickable fallback instead of the real field.
 * 3. Gated the whole method on {@code getWidget(465,27) != null} as a
 *    stand-in for "is the setup screen open" -- but per OfferFiller's own
 *    logic, that widget only appears once a chatbox prompt is *already*
 *    open, which is exactly the state that doesn't exist yet when we're
 *    trying to open one. Every call returned at that guard, silently
 *    (debug-level), before ever reaching a click or a log line.
 * 4. Found the right widget (distinct "Enter price" vs "Enter quantity"
 *    actions, resolved correctly) and clicked it via
 *    {@code menuAction(-1, target.getId(), CC_OP, id, -1, option, "")} --
 *    live logging showed BOTH clicks reported the exact same
 *    widget=30474266 (465,26, the offer container itself), for what were
 *    two different Widget objects with two different single-entry actions
 *    arrays. That confirms these nested offer-row widgets don't carry
 *    their own distinct packed id at all; {@code getId()} always reports
 *    the parent container's id no matter which row it's called on. So
 *    param1 (which widget) can never distinguish price from quantity --
 *    every such click actually targets the container.
 *
 * This version stops guessing a position under the container and instead
 * walks its actual populated children (getChildren() /
 * getStaticChildren() / getDynamicChildren() / getNestedChildren() --
 * checking all four since it's unclear which one this if3 layer actually
 * populates) looking for whichever real widget's own getActions() lists
 * the wanted option text. Given attempt 4's finding that these rows share
 * one id, it now addresses the specific row the same way RuneLite plugins
 * address one slot in a shared-id container (inventory/bank slots use the
 * identical pattern): param0 = the target widget's own getIndex() (its
 * position within its immediate parent), param1 = its (shared, parent's)
 * packed id. If nothing in the subtree carries the option, it logs the
 * whole tree (id/index/hidden/text/actions per node) instead of guessing
 * and misfiring a click on the wrong button -- a stray click here places a
 * real, uncancellable step toward a real offer, so "no-op and report"
 * beats "guess."
 *
 * The menuAction call shape's non-widget-specific parts (MenuAction.CC_OP,
 * itemId=-1) are confirmed against a live decompile of quest-helper's
 * QuestBankTabInterface.activateTab, which drives the same kind of
 * programmatic widget click:
 * `client.menuAction(-1, 786558, MenuAction.CC_OP, 1, -1, "Potion store",
 * "")` -- though that widget was a plain top-level static one (its own
 * unique id), unlike the shared-id nested rows here, hence param0 there
 * being -1 rather than an index.
 */
@Slf4j
@Singleton
public class OfferFocuser
{
	// GE "Set up offer" screen offer container -- same top-level (465, 26)
	// fetch OfferFiller and SellOfferHighlighter already use.
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;

	private static final String ENTER_PRICE_OPTION = "Enter price";
	private static final String ENTER_QUANTITY_OPTION = "Enter quantity";

	private static final int MAX_SEARCH_DEPTH = 8;
	private static final int MAX_DUMP_DEPTH = 6;
	private static final int MAX_DUMP_NODES = 400;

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
	 * box themselves. No-op if the offer-setup screen isn't open, or if no
	 * widget under the offer container exposes an "Enter price" action
	 * (logs the widget tree in that case instead of guessing). Safe to call
	 * from any thread.
	 */
	public void focusPrice()
	{
		clientThread.invokeLater(() -> click(ENTER_PRICE_OPTION));
	}

	/**
	 * Opens the quantity chatbox prompt, as if the player had clicked the
	 * quantity box themselves. Same no-op/log-instead-of-guess rules as
	 * {@link #focusPrice()}. Safe to call from any thread.
	 */
	public void focusQuantity()
	{
		clientThread.invokeLater(() -> click(ENTER_QUANTITY_OPTION));
	}

	private void click(String wantedOption)
	{
		// GE_OFFER_TEXT_CHILD (465,27) is NOT a general "is the setup screen
		// open" signal -- OfferFiller only relies on it *together with* the
		// chatbox-numeric-prompt varc, i.e. it only appears once a prompt is
		// already open. An earlier version of this method gated on it alone
		// and always returned here (silently, at debug level) before ever
		// reaching the click -- that's why nothing showed up in the log at
		// all last time. The offer container's own hidden flag (a top-level
		// fetch, unlike the broken nested getChild() lookup this class used
		// to do) is what actually tracks whether the setup screen is
		// showing.
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		if (offerContainer == null)
		{
			log.warn("focus click: GE offer container {},{} not found -- is the Grand Exchange window even open?", GE_GROUP, GE_OFFER_CONTAINER_CHILD);
			return;
		}
		if (offerContainer.isHidden())
		{
			log.warn("focus click: GE offer container {},{} is hidden -- open the 'Set up offer' screen for an item first", GE_GROUP, GE_OFFER_CONTAINER_CHILD);
			return;
		}

		Widget target = findByAction(offerContainer, wantedOption, 0);
		if (target == null)
		{
			log.warn("focus click: no widget under {},{} exposes action \"{}\" -- dumping its tree so the real widget can be identified",
				GE_GROUP, GE_OFFER_CONTAINER_CHILD, wantedOption);
			dumpTree(offerContainer, 0, new int[]{MAX_DUMP_NODES});
			return;
		}

		int id = indexOf(target.getActions(), wantedOption) + 1;
		int index = target.getIndex();
		log.warn("focus click: widget={} index={} id={} option=\"{}\"", target.getId(), index, id, wantedOption);
		client.menuAction(index, target.getId(), MenuAction.CC_OP, id, -1, wantedOption, "");
	}

	@javax.annotation.Nullable
	private static Widget findByAction(Widget root, String wantedOption, int depth)
	{
		if (root == null || depth > MAX_SEARCH_DEPTH)
		{
			return null;
		}
		if (indexOf(root.getActions(), wantedOption) >= 0)
		{
			return root;
		}
		for (Widget child : allChildrenOf(root))
		{
			Widget found = findByAction(child, wantedOption, depth + 1);
			if (found != null)
			{
				return found;
			}
		}
		return null;
	}

	private static void dumpTree(Widget widget, int depth, int[] remainingBudget)
	{
		if (widget == null || depth > MAX_DUMP_DEPTH || remainingBudget[0] <= 0)
		{
			return;
		}
		remainingBudget[0]--;
		log.warn("{}id={} index={} hidden={} text=\"{}\" actions={}",
			"  ".repeat(depth), widget.getId(), widget.getIndex(), widget.isHidden(), widget.getText(),
			Arrays.toString(widget.getActions()));
		for (Widget child : allChildrenOf(widget))
		{
			dumpTree(child, depth + 1, remainingBudget);
		}
	}

	/**
	 * Every non-null child across all four of RuneLite's child accessors,
	 * de-duplicated by identity -- it's unclear which of these this if3
	 * offer-setup layer actually populates, so this checks all of them
	 * rather than guess one.
	 */
	private static List<Widget> allChildrenOf(Widget widget)
	{
		Set<Widget> seen = Collections.newSetFromMap(new IdentityHashMap<>());
		List<Widget> result = new ArrayList<>();
		Widget[][] sources = {
			widget.getChildren(), widget.getStaticChildren(), widget.getDynamicChildren(), widget.getNestedChildren()
		};
		for (Widget[] source : sources)
		{
			if (source == null)
			{
				continue;
			}
			for (Widget child : source)
			{
				if (child != null && seen.add(child))
				{
					result.add(child);
				}
			}
		}
		return result;
	}

	private static int indexOf(String[] actions, String wanted)
	{
		if (actions == null)
		{
			return -1;
		}
		for (int i = 0; i < actions.length; i++)
		{
			if (wanted.equals(actions[i]))
			{
				return i;
			}
		}
		return -1;
	}
}
