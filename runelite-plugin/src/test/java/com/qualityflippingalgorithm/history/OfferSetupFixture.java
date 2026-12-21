package com.qualityflippingalgorithm.history;

import java.awt.Rectangle;
import java.lang.reflect.Proxy;
import net.runelite.api.Client;
import net.runelite.api.Point;
import net.runelite.api.widgets.Widget;

/** A client showing the GE, its Offer Setup screen and the Chatbox, each scriptable. */
final class OfferSetupFixture
{
	static final Rectangle CHATBOX = new Rectangle(0, 338, 519, 165);

	boolean inGe = true;
	boolean setupVisible = true;
	String offerType = "Buy offer";
	int itemId = 4151;
	int chatboxState;
	boolean chatboxVisible = true;
	Rectangle chatboxBounds = new Rectangle(CHATBOX);
	Point mouse = new Point(-1, -1);

	private final Widget typeLabel = widget(() -> offerType, () -> false, null, null);
	private final Widget offer = widget(() -> "", () -> !setupVisible, typeLabel, null);
	private final Widget chatbox = widget(() -> "", () -> !chatboxVisible, null, this);

	final Client client = (Client) Proxy.newProxyInstance(OfferSetupFixture.class.getClassLoader(),
		new Class<?>[] {Client.class}, (proxy, method, args) -> {
			switch (method.getName())
			{
				case "getWidget":
					if (args.length != 2)
					{
						return null;
					}
					if ((Integer) args[0] == 465 && (Integer) args[1] == 26)
					{
						return inGe ? offer : null;
					}
					return (Integer) args[0] == 162 && (Integer) args[1] == 0 ? chatbox : null;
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
		setupVisible = false;
	}

	void showSetup(int itemId)
	{
		setupVisible = true;
		inGe = true;
		this.itemId = itemId;
		chatboxState = 0;
	}

	void leaveGe()
	{
		inGe = false;
	}

	private interface Text
	{
		String get();
	}

	private interface Flag
	{
		boolean get();
	}

	private static Widget widget(Text text, Flag hidden, Widget typeChild, OfferSetupFixture bounds)
	{
		return (Widget) Proxy.newProxyInstance(OfferSetupFixture.class.getClassLoader(),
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
