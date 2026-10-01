package com.flipcopilot.fill;

import com.flipcopilot.api.ShortlistItem;
import com.google.gson.Gson;
import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.List;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;
import net.runelite.api.widgets.WidgetType;
import net.runelite.client.callback.ClientThread;
import org.junit.Test;

import static org.junit.Assert.assertEquals;

public class GeSearchSuggestionTest
{
	@Test
	public void createsTheSearchSuggestionInTheResultsLayer()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.TEXT);
		results.parent = layer.widget;
		results.relativeX = 10;
		results.relativeY = 20;

		Client client = (Client) Proxy.newProxyInstance(
			getClass().getClassLoader(), new Class<?>[] {Client.class},
			(proxy, method, args) -> {
				if ("getWidget".equals(method.getName()))
				{
					return (Integer) args[0] == 162 && (Integer) args[1] == 53 ? results.widget : null;
				}
				if ("getVarpValue".equals(method.getName()))
				{
					return -1;
				}
				if ("getVarbitValue".equals(method.getName()))
				{
					return 1;
				}
				return defaultValue(method.getReturnType());
			});

		ShortlistItem item = new Gson().fromJson("{\"item_id\":554,\"name\":\"Fire rune\"}", ShortlistItem.class);
		new GeSearchSuggestion(client, new ImmediateClientThread()).show(item);
		new GeSearchSuggestion(client, new ImmediateClientThread()).show(item);

		assertEquals("the current results widget is text, so plugin children belong on its layer", 0, results.createCalls);
		assertEquals(4, layer.dynamicChildren.size());
		assertEquals(124, layer.dynamicChildren.get(0).originalX);
		assertEquals(20, layer.dynamicChildren.get(0).originalY);
	}

	@Test
	public void nativeRowIsOverwrittenAndNoOwnRowIsDrawnBesideIt()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;
		for (int i = 0; i < 4; i++)
		{
			results.indexed.put(i, new FakeWidget(i == 0 ? WidgetType.RECTANGLE : i == 3 ? WidgetType.GRAPHIC : WidgetType.TEXT));
		}
		results.indexed.get(1).text = "Previous search:";

		new GeSearchSuggestion(client(results, 12900), new ImmediateClientThread()).show(fireRune());

		assertEquals("Suggested item:", results.indexed.get(1).text);
		assertEquals("Fire rune", results.indexed.get(2).text);
		assertEquals("the native row is reused, so no second row may be created", 0, layer.dynamicChildren.size());
	}

	@Test
	public void ownRowIsOnlyDrawnAfterTheNativeRowNeverAppears()
	{
		FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		FakeWidget results = new FakeWidget(WidgetType.LAYER);
		results.parent = layer.widget;

		new GeSearchSuggestion(client(results, 12900), new ImmediateClientThread()).show(fireRune());

		assertEquals(4, layer.dynamicChildren.size());
	}

	private static ShortlistItem fireRune()
	{
		return new Gson().fromJson("{\"item_id\":554,\"name\":\"Fire rune\"}", ShortlistItem.class);
	}

	private static Client client(FakeWidget results, int lastSearchItem)
	{
		return (Client) Proxy.newProxyInstance(
			GeSearchSuggestionTest.class.getClassLoader(), new Class<?>[] {Client.class},
			(proxy, method, args) -> {
				switch (method.getName())
				{
					case "getWidget": return (Integer) args[0] == 162 && (Integer) args[1] == 53 ? results.widget : null;
					case "getVarpValue": return lastSearchItem;
					case "getVarbitValue": return 0;
					default: return defaultValue(method.getReturnType());
				}
			});
	}

	private static final class ImmediateClientThread extends ClientThread
	{
		@Override
		public void invokeLater(Runnable runnable)
		{
			runnable.run();
		}
	}

	private static final class FakeWidget
	{
		private final Widget widget;
		private final int type;
		private final List<FakeWidget> dynamicChildren = new ArrayList<>();
		private Widget parent;
		private int relativeX;
		private int relativeY;
		private int originalX;
		private int originalY;
		private int createCalls;
		private String name;
		private String text = "";
		private final java.util.Map<Integer, FakeWidget> indexed = new java.util.HashMap<>();

		private FakeWidget(int type)
		{
			this.type = type;
			widget = (Widget) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Widget.class},
				(proxy, method, args) -> invoke(method.getName(), method.getReturnType(), args));
		}

		private Object invoke(String methodName, Class<?> returnType, Object[] args)
		{
			switch (methodName)
			{
				case "getType": return type;
				case "getParent": return parent;
				case "isHidden": return false;
				case "getRelativeX": return relativeX;
				case "getRelativeY": return relativeY;
				case "getDynamicChildren": return dynamicChildren.stream().map(child -> child.widget).toArray(Widget[]::new);
				case "getName": return this.name;
				case "getChild": return indexed.containsKey((Integer) args[0]) ? indexed.get((Integer) args[0]).widget : null;
				case "setText": this.text = (String) args[0]; return widget;
				case "createChild":
					createCalls++;
					if (type != WidgetType.LAYER)
					{
						throw new UnsupportedOperationException("children can only be created on type layer widgets");
					}
					FakeWidget child = new FakeWidget((Integer) args[1]);
					child.parent = widget;
					dynamicChildren.add(child);
					return child.widget;
				case "setOriginalX": originalX = (Integer) args[0]; return widget;
				case "setOriginalY": originalY = (Integer) args[0]; return widget;
				case "setName": this.name = (String) args[0]; return widget;
				case "setFontId":
				case "setOriginalWidth":
				case "setOriginalHeight":
				case "setYTextAlignment":
				case "setItemId":
				case "setItemQuantity":
				case "setItemQuantityMode":
				case "setRotationX":
				case "setModelZoom":
				case "setBorderType":
				case "setTextColor":
				case "setOpacity":
				case "setFilled":
				case "setHasListener":
				case "setOnOpListener":
				case "setOnKeyListener":
				case "setAction":
				case "setOnMouseOverListener":
				case "setOnMouseLeaveListener":
				case "setHidden": return widget;
				case "revalidate": return null;
				default: return defaultValue(returnType);
			}
		}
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
