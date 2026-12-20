package com.flipcopilot.fill;

import java.util.ArrayList;
import java.util.Collections;
import java.util.IdentityHashMap;
import java.util.List;
import java.util.Set;
import javax.annotation.Nullable;
import net.runelite.api.widgets.Widget;

/** Nested GE rows share widget IDs. Match the exposed action and leave missing actions alone. */
final class WidgetSearch
{
	static final int DEFAULT_MAX_SEARCH_DEPTH = 8;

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
