package com.qualityflippingalgorithm;

/**
 * The visible GE screen and, only during setup, the native numeric prompt.
 * A client-thread transition publishes all three together. Browsing the
 * Sidebar never writes this value.
 */
public final class GeContext
{
	enum Kind { OVERVIEW, SEARCH, BUY, SELL, STATUS }
	public enum Prompt { NONE, PRICE, QUANTITY }

	static final GeContext OVERVIEW = new GeContext(Kind.OVERVIEW, QfaPlugin.NO_ITEM, Prompt.NONE);
	static final GeContext SEARCH = new GeContext(Kind.SEARCH, QfaPlugin.NO_ITEM, Prompt.NONE);

	final Kind kind;
	final int itemId;
	final Prompt prompt;

	private GeContext(Kind kind, int itemId, Prompt prompt)
	{
		this.kind = kind;
		this.itemId = itemId;
		this.prompt = prompt;
	}

	static GeContext setup(int itemId, boolean sell, Prompt prompt)
	{
		return itemId > 0 ? new GeContext(sell ? Kind.SELL : Kind.BUY, itemId, prompt) : SEARCH;
	}

	static GeContext status(int itemId)
	{
		return itemId > 0 ? new GeContext(Kind.STATUS, itemId, Prompt.NONE) : OVERVIEW;
	}

	boolean isSale()
	{
		return kind == Kind.SELL;
	}

	boolean sameScreen(GeContext other)
	{
		return kind == other.kind && itemId == other.itemId && prompt == other.prompt;
	}
}
