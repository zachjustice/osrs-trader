package com.qualityflippingalgorithm.history;

import java.awt.Rectangle;
import java.lang.reflect.Proxy;
import net.runelite.api.Client;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.Menu;
import net.runelite.api.Point;
import net.runelite.api.widgets.Widget;

/** A client showing the GE, its offer screens and the Chatbox, each scriptable. */
final class OfferScreenFixture
{
	static final Rectangle CHATBOX = new Rectangle(0, 338, 519, 165);

	private enum Screen { SETUP, STATUS, OVERVIEW, CLOSED }

	private Screen screen = Screen.SETUP;
	private final GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
	int selectedSlot;
	int messages;
	boolean stretched;
	Rectangle menu;
	String offerType = "Buy offer";
	int itemId = 4151;
	int chatboxState;
	boolean chatboxVisible = true;
	Rectangle chatboxBounds = new Rectangle(CHATBOX);
	Point mouse = new Point(-1, -1);

	private final Widget details = widget(() -> "", () -> screen != Screen.STATUS, null, null);
	private final Widget typeLabel = widget(() -> offerType, () -> false, null, null);
	private final Widget offer = widget(() -> "", () -> screen != Screen.SETUP, typeLabel, null);
	private final Widget chatbox = widget(() -> "", () -> !chatboxVisible, null, this);

	private final Menu nativeMenu = (Menu) Proxy.newProxyInstance(OfferScreenFixture.class.getClassLoader(),
		new Class<?>[] {Menu.class}, (proxy, method, args) -> {
			switch (method.getName())
			{
				case "getMenuX": return menu.x;
				case "getMenuY": return menu.y;
				case "getMenuWidth": return menu.width;
				case "getMenuHeight": return menu.height;
				default: return defaultValue(method.getReturnType());
			}
		});

	final Client client = (Client) Proxy.newProxyInstance(OfferScreenFixture.class.getClassLoader(),
		new Class<?>[] {Client.class}, (proxy, method, args) -> {
			switch (method.getName())
			{
				case "isMenuOpen": return menu != null;
				case "getMenu": return nativeMenu;
				case "isStretchedEnabled": return stretched;
				case "addChatMessage": messages++; return null;
				case "getWidget":
					if (args.length == 1 && (Integer) args[0] == (465 << 16 | 15))
					{
						return screen != Screen.CLOSED ? details : null;
					}
					if (args.length != 2)
					{
						return null;
					}
					if ((Integer) args[0] == 465 && (Integer) args[1] == 26)
					{
						return screen != Screen.CLOSED ? offer : null;
					}
					return (Integer) args[0] == 162 && (Integer) args[1] == 0 ? chatbox : null;
				case "getGrandExchangeOffers": return offers;
				case "getVarbitValue": return (Integer) args[0] == 4439 ? selectedSlot : 0;
				case "getVarpValue": return (Integer) args[0] == 1151 ? itemId : 0;
				case "getVarcIntValue": return (Integer) args[0] == 5 ? chatboxState : 0;
				case "getMouseCanvasPosition": return mouse;
				default: return defaultValue(method.getReturnType());
			}
		});

	void openItemSearch()
	{
		chatboxState = 14;
	}

	void openPricePrompt()
	{
		chatboxState = 30;
	}

	void openQuantityPrompt()
	{
		chatboxState = 7;
	}

	void closePrompt()
	{
		chatboxState = 0;
	}

	/** Back to the GE Overview: the setup container is hidden. */
	void showOverview()
	{
		screen = Screen.OVERVIEW;
	}

	void inspect(int slot, GrandExchangeOfferState state, int id)
	{
		screen = Screen.STATUS;
		selectedSlot = slot;
		offers[slot - 1] = (GrandExchangeOffer) Proxy.newProxyInstance(getClass().getClassLoader(),
			new Class<?>[] {GrandExchangeOffer.class}, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "getItemId": return id;
					case "getState": return state;
					default: return defaultValue(method.getReturnType());
				}
			});
	}

	void showSetup(int itemId)
	{
		screen = Screen.SETUP;
		this.itemId = itemId;
		chatboxState = 0;
	}

	void leaveGe()
	{
		screen = Screen.CLOSED;
	}

	private interface Text
	{
		String get();
	}

	private interface Flag
	{
		boolean get();
	}

	private static Widget widget(Text text, Flag hidden, Widget typeChild, OfferScreenFixture bounds)
	{
		return (Widget) Proxy.newProxyInstance(OfferScreenFixture.class.getClassLoader(),
			new Class<?>[] {Widget.class}, (proxy, method, args) -> {
				switch (method.getName())
				{
					case "getText": return text.get();
					case "isHidden": return hidden.get();
					case "getChild": return (Integer) args[0] == 20 ? typeChild : null;
					case "getBounds": return bounds != null ? new Rectangle(bounds.chatboxBounds) : new Rectangle();
					default: return defaultValue(method.getReturnType());
				}
			});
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
}
