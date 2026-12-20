package com.flipcopilot.fill;

import com.flipcopilot.TradingLog;
import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.List;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;
import net.runelite.api.widgets.WidgetType;
import net.runelite.client.callback.ClientThread;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class OfferFillerTest
{
	@Test
	public void suggestionIsAppendedToTheLayerAndReusedWithoutChangingTheNativeTitle()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget title = new FakeWidget(WidgetType.TEXT);
		title.parent = layer.widget;
		title.text = "Set a price for each item:";
		title.relativeX = 31;
		title.relativeY = 7;
		title.width = 190;
		FakeWidget offerContainer = new FakeWidget(WidgetType.LAYER);
		FakeWidget offerType = new FakeWidget(WidgetType.TEXT);
		offerType.text = "Buy offer";
		offerContainer.indexedChild = offerType.widget;

		Client client = client(7, title.widget, offerContainer.widget, new FakeWidget(WidgetType.TEXT).widget);
		OfferFiller filler = new OfferFiller(client, null);

		filler.labelPricePrompt(155, 160, "E");
		filler.labelPricePrompt(156, 161, "E");

		assertEquals("a text widget must never be asked to create a child", 0, title.createCalls);
		assertEquals("the existing dynamic child must be reused on the next tick", 1, layer.createCalls);
		assertEquals("the plugin must append instead of claiming another plugin's index", -1, layer.createIndex);
		FakeWidget suggestion = layer.dynamicChildren.get(0);
		assertEquals(WidgetType.TEXT, suggestion.type);
		assertEquals("Suggested price (E): 156", suggestion.text);
		assertEquals("left edge shared with Flipping Utilities' hint lines", 10, suggestion.originalX);
		assertEquals("first free line below its single quantity line", 35, suggestion.originalY);
		assertFalse(suggestion.hidden);
		assertEquals("Set a price for each item:", title.text);

		filler.clearSuggestion();
		assertTrue("clear must find and hide the appended child", suggestion.hidden);
	}

	@Test
	public void pricePromptIsRecognisedWhenTheClientReportsChatboxState30()
	{
		// Live capture after the client update: the GE price prompt reports 30, the quantity prompt 7.
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget title = new FakeWidget(WidgetType.TEXT);
		title.parent = layer.widget;
		title.text = "Set a price for each item:";
		FakeWidget offerContainer = new FakeWidget(WidgetType.LAYER);
		FakeWidget offerType = new FakeWidget(WidgetType.TEXT);
		offerType.text = "Buy offer";
		offerContainer.indexedChild = offerType.widget;

		Client client = client(30, title.widget, offerContainer.widget, new FakeWidget(WidgetType.TEXT).widget);
		new OfferFiller(client, null).labelPricePrompt(155, 160, "E");

		assertEquals("Suggested price (E): 155", layer.dynamicChildren.get(0).text);
	}

	@Test
	public void missingFocusActionDoesNotDumpPrivateWidgetText()
	{
		FakeWidget offer = new FakeWidget(WidgetType.LAYER);
		offer.hidden = false;
		offer.text = "Synthetic candidate 835219";
		ClientThread immediate = new ClientThread()
		{
			@Override public void invokeLater(Runnable task) { task.run(); }
		};
		try (TradingLog log = new TradingLog())
		{
			new OfferFocuser(client(0, null, offer.widget, null), immediate).focusPrice();
			assertTrue(log.text().contains("focus click"));
			log.assertOmits("Synthetic candidate", "835219");
		}
	}

	private static Client client(int chatboxState, Widget title, Widget offerContainer, Widget offerText)
	{
		return (Client) Proxy.newProxyInstance(
			OfferFillerTest.class.getClassLoader(),
			new Class<?>[] {Client.class},
			(proxy, method, args) -> {
				if ("getVarcIntValue".equals(method.getName()))
				{
					return chatboxState;
				}
				if ("getWidget".equals(method.getName()))
				{
					int group = (Integer) args[0];
					int child = (Integer) args[1];
					if (group == 162 && child == 43)
					{
						return title;
					}
					if (group == 465 && child == 26)
					{
						return offerContainer;
					}
					if (group == 465 && child == 27)
					{
						return offerText;
					}
					return null;
				}
				return defaultValue(method.getReturnType());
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

	private static final class FakeWidget
	{
		private final Widget widget;
		private final int type;
		private final List<FakeWidget> dynamicChildren = new ArrayList<>();
		private Widget parent;
		private Widget indexedChild;
		private String name;
		private String text = "";
		private int relativeX;
		private int relativeY;
		private int width;
		private int originalX;
		private int originalY;
		private int originalWidth;
		private boolean hidden = true;
		private int createCalls;
		private int createIndex;

		private FakeWidget(int type)
		{
			this.type = type;
			this.widget = (Widget) Proxy.newProxyInstance(
				OfferFillerTest.class.getClassLoader(),
				new Class<?>[] {Widget.class},
				(proxy, method, args) -> invoke(method.getName(), method.getReturnType(), args));
		}

		private Object invoke(String method, Class<?> returnType, Object[] args)
		{
			switch (method)
			{
				case "getType": return type;
				case "getParent": return parent;
				case "getChild": return indexedChild;
				case "getDynamicChildren":
					return dynamicChildren.stream().map(child -> child.widget).toArray(Widget[]::new);
				case "createChild":
					createCalls++;
					createIndex = (Integer) args[0];
					if (type != WidgetType.LAYER)
					{
						throw new UnsupportedOperationException("children can only be created on type layer widgets");
					}
					FakeWidget child = new FakeWidget((Integer) args[1]);
					child.parent = widget;
					dynamicChildren.add(child);
					return child.widget;
				case "getName": return name;
				case "setName": name = (String) args[0]; return widget;
				case "getText": return text;
				case "setText": text = (String) args[0]; return widget;
				case "getRelativeX": return relativeX;
				case "getRelativeY": return relativeY;
				case "getWidth": return width;
				case "setOriginalX": originalX = (Integer) args[0]; return widget;
				case "setOriginalY": originalY = (Integer) args[0]; return widget;
				case "setOriginalWidth": originalWidth = (Integer) args[0]; return widget;
				case "setHidden": hidden = (Boolean) args[0]; return widget;
				case "isHidden": return hidden;
				case "setFontId":
				case "setTextColor":
				case "setXTextAlignment":
				case "setOriginalHeight": return widget;
				case "revalidate": return null;
				default: return defaultValue(returnType);
			}
		}
	}
}
