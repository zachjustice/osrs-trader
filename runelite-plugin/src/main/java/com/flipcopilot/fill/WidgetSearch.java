package com.flipcopilot.fill;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.IdentityHashMap;
import java.util.List;
import java.util.Set;
import javax.annotation.Nullable;
import lombok.extern.slf4j.Slf4j;
import net.runelite.api.widgets.Widget;

/**
 * Shared tree-walk helpers for finding a widget by its own exposed action
 * text and (if the search fails) logging the tree instead of guessing.
 *
 * Extracted from {@link OfferFocuser}, whose class doc comment records the
 * empirical history this design comes from: several earlier attempts at
 * driving a dynamically-built GE if3 screen by a hardcoded position or a
 * guessed widget id all misfired live, because these screens' nested rows
 * don't carry distinct packed ids of their own ({@code getId()} always
 * reports the parent container's id). Searching the actual populated
 * children for whichever widget's {@code getActions()} lists the wanted
 * option text is the only approach that's worked -- and when nothing
 * matches, dumping the tree beats a wrong click, since a stray click on a
 * live GE screen is a real, uncancellable step toward a real offer.
 *
 * Used by both {@link OfferFocuser} (the price/quantity prompt's "Enter
 * price"/"Enter quantity" click) and {@link GeOfferTypeClicker} (the "Set up
 * offer" screen's initial Buy/Sell choice, before an item is picked).
 */
@Slf4j
final class WidgetSearch
{
	static final int DEFAULT_MAX_SEARCH_DEPTH = 8;
	private static final int MAX_DUMP_DEPTH = 6;
	private static final int MAX_DUMP_NODES = 400;

	private WidgetSearch()
	{
	}

	@Nullable
	static Widget findByAction(Widget root, String wantedOption, int maxDepth)
	{
		return findByAction(root, wantedOption, 0, maxDepth);
	}

	@Nullable
	private static Widget findByAction(@Nullable Widget root, String wantedOption, int depth, int maxDepth)
	{
		if (root == null || depth > maxDepth)
		{
			return null;
		}
		if (indexOf(root.getActions(), wantedOption) >= 0)
		{
			return root;
		}
		for (Widget child : allChildrenOf(root))
		{
			Widget found = findByAction(child, wantedOption, depth + 1, maxDepth);
			if (found != null)
			{
				return found;
			}
		}
		return null;
	}

	/** Logs `root`'s subtree (id/index/hidden/text/actions per node) so the real target widget can be identified from the log. */
	static void dumpTree(Widget root)
	{
		dumpTree(root, 0, new int[]{MAX_DUMP_NODES});
	}

	private static void dumpTree(@Nullable Widget widget, int depth, int[] remainingBudget)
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
	 * de-duplicated by identity -- it's unclear which of these a given if3
	 * layer actually populates, so this checks all of them rather than guess
	 * one (see OfferFocuser's class doc comment).
	 */
	static List<Widget> allChildrenOf(Widget widget)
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

	static int indexOf(@Nullable String[] actions, String wanted)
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
