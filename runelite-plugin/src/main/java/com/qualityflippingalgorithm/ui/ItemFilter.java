package com.qualityflippingalgorithm.ui;

import java.util.Locale;
import javax.annotation.Nullable;

/** Exact drill-in retains a readable label without parsing an item name as a query. */
final class ItemFilter
{
	static final ItemFilter ALL = new ItemFilter("", null);
	final String text;
	@Nullable private final String id;
	private final String substring;

	private ItemFilter(String text, @Nullable String id)
	{
		this.text = text;
		this.id = id;
		substring = text.strip().toLowerCase(Locale.ROOT);
	}

	static ItemFilter exact(int id, String name)
	{
		return new ItemFilter(id + " · " + name, Integer.toString(id));
	}

	static ItemFilter typed(String input)
	{
		String query = input.strip();
		// Compare decimal strings, so even a number too large for an int stays an ID.
		String id = query.matches("[0-9]+") ? query.replaceFirst("^0+(?!$)", "") : null;
		return new ItemFilter(input, id);
	}

	boolean matches(int itemId, String name)
	{
		return id != null ? id.equals(Integer.toString(itemId)) : name.toLowerCase(Locale.ROOT).contains(substring);
	}

	boolean unrestricted()
	{
		return substring.isEmpty();
	}
}
