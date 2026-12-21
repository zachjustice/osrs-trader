package com.qualityflippingalgorithm.highlight;

import java.lang.reflect.Proxy;
import java.util.HashMap;
import java.util.Map;
import net.runelite.api.Client;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.widgets.Widget;

/** A local client holding just the GE widgets, slots and vars the highlighters read. */
final class GeClientFixture
{
	private final Map<Long, Widget> widgets = new HashMap<>();
	private final Map<Integer, Integer> varps = new HashMap<>();
	private GrandExchangeOffer[] offers = new GrandExchangeOffer[8];

	final Client client = (Client) Proxy.newProxyInstance(GeClientFixture.class.getClassLoader(),
		new Class<?>[] {Client.class}, (proxy, method, args) -> {
			switch (method.getName())
			{
				case "getWidget":
					return args.length == 2 ? widgets.get(key((Integer) args[0], (Integer) args[1])) : null;
				case "getGrandExchangeOffers": return offers;
				case "getVarpValue": return varps.getOrDefault((Integer) args[0], 0);
				case "getVarcIntValue": return 0;
				default: return defaultValue(method.getReturnType());
			}
		});

	GeClientFixture widget(int group, int child, FakeWidget widget)
	{
		widgets.put(key(group, child), widget.widget);
		return this;
	}

	GeClientFixture varp(int index, int value)
	{
		varps.put(index, value);
		return this;
	}

	GeClientFixture offers(GrandExchangeOffer... offers)
	{
		this.offers = offers;
		return this;
	}

	static GrandExchangeOffer sellOffer(int itemId, long price)
	{
		return new GrandExchangeOffer()
		{
			@Override public int getQuantitySold() { return 0; }
			@Override public int getItemId() { return itemId; }
			@Override public int getTotalQuantity() { return 1; }
			@Override public long getPrice() { return price; }
			@Override public long getSpent() { return 0; }
			@Override public GrandExchangeOfferState getState() { return GrandExchangeOfferState.SELLING; }
		};
	}

	static LastBuyPriceCache lastBuy(int itemId, long price)
	{
		LastBuyPriceCache cache = new LastBuyPriceCache();
		cache.setPersonalSource(new LastBuyPriceCache.PersonalSource()
		{
			@Override public Long get(int id) { return id == itemId ? price : null; }
			@Override public void set(int id, long p) { }
			@Override public void clear() { }
		});
		return cache;
	}

	private static long key(int group, int child)
	{
		return ((long) group << 32) | child;
	}

	private static Object defaultValue(Class<?> type)
	{
		if (type == boolean.class)
		{
			return false;
		}
		if (type.isPrimitive())
		{
			return 0;
		}
		return null;
	}

	static final class FakeWidget
	{
		static final int GAME_YELLOW = 0xFF981F;

		final Widget widget;
		final Map<Integer, Widget> children = new HashMap<>();
		String text = "";
		int textColor = GAME_YELLOW;

		FakeWidget()
		{
			widget = (Widget) Proxy.newProxyInstance(GeClientFixture.class.getClassLoader(),
				new Class<?>[] {Widget.class}, (proxy, method, args) -> {
					switch (method.getName())
					{
						case "getText": return text;
						case "getTextColor": return textColor;
						case "setTextColor": textColor = (Integer) args[0]; return proxy;
						case "getChild": return children.get((Integer) args[0]);
						case "isHidden": return false;
						default: return defaultValue(method.getReturnType());
					}
				});
		}

		FakeWidget child(int index, FakeWidget child)
		{
			children.put(index, child.widget);
			return this;
		}
	}
}
