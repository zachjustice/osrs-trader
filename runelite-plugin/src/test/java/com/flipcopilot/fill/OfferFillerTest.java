package com.flipcopilot.fill;

import com.flipcopilot.FlipCopilotConfig;
import com.flipcopilot.FlipCopilotPlugin;
import java.awt.Canvas;
import java.awt.event.KeyEvent;
import java.lang.reflect.Field;
import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.List;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;
import net.runelite.api.widgets.JavaScriptCallback;
import net.runelite.api.widgets.WidgetType;
import net.runelite.client.callback.ClientThread;
import net.runelite.client.config.Keybind;
import net.runelite.client.input.KeyListener;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class OfferFillerTest
{
	@Test
	public void suggestionIsAppendedToTheLayerAndReusedWithoutChangingTheNativeTitle()
	{
		Prompt prompt = new Prompt();
		FakeWidget layer = prompt.layer;
		FakeWidget title = prompt.title;
		OfferFiller filler = prompt.filler;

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
		Prompt prompt = new Prompt();
		prompt.filler.labelPricePrompt(155, 160, "E");

		assertEquals("Suggested price (E): 155", prompt.line().text);
	}

	@Test
	public void clicksFillPriceAndQuantityWithNoKeyConfigured() throws Exception
	{
		Prompt prompt = new Prompt();
		prompt.filler.labelPricePrompt(155, 160, null);
		assertEquals("Suggested price: 155", prompt.line().text);
		KeyListener listener = prompt.listener(Keybind.NOT_SET);
		listener.keyPressed(fillKeyEvent());
		assertEquals("", prompt.value);
		prompt.line().click.run(null);
		assertEquals("155", prompt.value);
		assertEquals("155*", prompt.input.text);
		assertEquals(30, prompt.state);

		prompt.openQuantity();
		prompt.filler.labelQuantityPrompt(5000, null);
		prompt.line().click.run(null);
		assertEquals("5000", prompt.value);
		assertEquals("5000*", prompt.input.text);
		assertEquals(7, prompt.state);
	}

	@Test
	public void configuredFillKeyFillsOnlyTheDisplayedNumericPrompt() throws Exception
	{
		Prompt prompt = new Prompt();
		KeyListener listener = prompt.listener(new Keybind(KeyEvent.VK_E, 0));
		prompt.offerType.text = "Sell offer";
		prompt.filler.labelPricePrompt(155, 160, "E");
		KeyEvent key = fillKeyEvent();
		listener.keyPressed(key);
		assertTrue(key.isConsumed());
		assertEquals("160", prompt.value);
		assertEquals("160*", prompt.input.text);
		assertEquals(30, prompt.state);

		prompt.openQuantity();
		prompt.filler.labelQuantityPrompt(5000, "E");
		listener.keyPressed(fillKeyEvent());
		assertEquals("5000", prompt.value);
		assertEquals("5000*", prompt.input.text);
		assertEquals(7, prompt.state);

		prompt.state = 0;
		KeyEvent closed = fillKeyEvent();
		listener.keyPressed(closed);
		assertFalse(closed.isConsumed());
		assertEquals("5000", prompt.value);
	}

	@Test
	public void queuedFillKeySurvivesAnUnchangedRedrawAndRejectsChangedAdvice() throws Exception
	{
		List<Runnable> pending = new ArrayList<>();
		Prompt prompt = new Prompt(new ClientThread()
		{
			@Override public void invokeLater(Runnable task) { pending.add(task); }
		});
		KeyListener listener = prompt.listener(new Keybind(KeyEvent.VK_E, 0));
		prompt.filler.labelPricePrompt(155, 160, "E");
		listener.keyPressed(fillKeyEvent());
		prompt.filler.labelPricePrompt(155, 160, "E");
		pending.remove(0).run();
		assertEquals("155", prompt.value);

		listener.keyPressed(fillKeyEvent());
		prompt.item = 555;
		prompt.filler.labelPricePrompt(166, 170, "E");
		pending.remove(0).run();
		assertEquals("155", prompt.value);
	}

	@Test
	public void staleSuggestionCannotFillADifferentItemOrPrompt()
	{
		Prompt prompt = new Prompt();
		prompt.filler.labelPricePrompt(155, 160, null);
		JavaScriptCallback click = prompt.line().click;
		prompt.item = 555;
		click.run(null);
		assertEquals("", prompt.value);
		prompt.item = 554;
		prompt.offerType.text = "Sell offer";
		click.run(null);
		assertEquals("", prompt.value);
		prompt.offerType.text = "Buy offer";
		prompt.openQuantity();
		click.run(null);
		assertEquals("", prompt.value);
		prompt.filler.labelQuantityPrompt(5000, null);
		click.run(null);
		assertEquals("", prompt.value);
		prompt.line().click.run(null);
		assertEquals("5000", prompt.value);
	}

	@Test
	public void clearedOrGameHiddenSuggestionCannotWrite()
	{
		Prompt prompt = new Prompt();
		prompt.filler.labelPricePrompt(155, 160, null);
		JavaScriptCallback click = prompt.line().click;
		prompt.input.hidden = true;
		click.run(null);
		assertEquals("", prompt.value);
		prompt.input.hidden = false;
		prompt.filler.clearSuggestion();
		click.run(null);
		assertEquals("", prompt.value);
	}

	private static KeyEvent fillKeyEvent()
	{
		return new KeyEvent(new Canvas(), KeyEvent.KEY_PRESSED, 0, 0, KeyEvent.VK_E, 'e')
		{
			@Override public int getExtendedKeyCode() { return KeyEvent.VK_E; }
		};
	}

	private static final class Prompt
	{
		final FakeWidget layer = new FakeWidget(WidgetType.LAYER);
		final FakeWidget title = new FakeWidget(WidgetType.TEXT);
		final FakeWidget offer = new FakeWidget(WidgetType.LAYER);
		final FakeWidget offerType = new FakeWidget(WidgetType.TEXT);
		final FakeWidget input = new FakeWidget(WidgetType.TEXT);
		final Client client;
		final OfferFiller filler;
		int item = 554;
		int state = 30;
		String value = "";

		Prompt()
		{
			this(new ClientThread()
			{
				@Override public void invokeLater(Runnable task) { task.run(); }
			});
		}

		Prompt(ClientThread thread)
		{
			title.parent = layer.widget;
			title.text = "Set a price for each item:";
			offerType.text = "Buy offer";
			offer.indexedChild = offerType.widget;
			client = (Client) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Client.class},
				(proxy, method, args) -> {
					switch (method.getName())
					{
						case "getVarcIntValue": return state;
						case "getVarpValue": return item;
						case "setVarcStrValue": value = (String) args[1]; return null;
						case "getWidget":
							int group = (Integer) args[0];
							int child = (Integer) args[1];
							if (group == 162 && child == 43) return title.widget;
							if (group == 162 && child == 44) return input.widget;
							if (group == 465 && child == 26) return offer.widget;
							if (group == 465 && child == 27) return offerType.widget;
							return null;
						case "menuAction": throw new AssertionError("GE action dispatched by plugin");
						default: return defaultValue(method.getReturnType());
					}
				});
			filler = new OfferFiller(client, thread);
		}

		FakeWidget line()
		{
			return layer.dynamicChildren.get(0);
		}

		void openQuantity()
		{
			state = 7;
			title.text = "How many do you wish to buy?";
		}

		KeyListener listener(Keybind key) throws Exception
		{
			// Script the plugin's registered RuneLite key-listener boundary.
			FlipCopilotPlugin plugin = new FlipCopilotPlugin();
			inject(plugin, "client", client);
			inject(plugin, "offerFiller", filler);
			inject(plugin, "config", new FlipCopilotConfig()
			{
				@Override public Keybind fillHotkey() { return key; }
			});
			Field field = FlipCopilotPlugin.class.getDeclaredField("hotkeyListener");
			field.setAccessible(true);
			return (KeyListener) field.get(plugin);
		}

		private static void inject(FlipCopilotPlugin plugin, String name, Object value) throws Exception
		{
			Field field = FlipCopilotPlugin.class.getDeclaredField(name);
			field.setAccessible(true);
			field.set(plugin, value);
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

	private static final class FakeWidget
	{
		private final Widget widget;
		private final int type;
		private final List<FakeWidget> dynamicChildren = new ArrayList<>();
		private Widget parent;
		private Widget indexedChild;
		private String name;
		private JavaScriptCallback click;
		private String text = "";
		private int relativeX;
		private int relativeY;
		private int width;
		private int originalX;
		private int originalY;
		private int originalWidth;
		private boolean hidden;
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
				case "setOnOpListener": click = (JavaScriptCallback) ((Object[]) args[0])[0]; return widget;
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
				case "isHidden":
				case "isSelfHidden": return hidden;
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
