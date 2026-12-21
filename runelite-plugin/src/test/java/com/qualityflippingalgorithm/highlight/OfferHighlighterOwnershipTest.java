package com.qualityflippingalgorithm.highlight;

import static org.junit.Assert.assertEquals;

import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import com.google.gson.Gson;
import java.lang.reflect.Proxy;
import java.util.Arrays;
import java.util.function.Consumer;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;
import net.runelite.client.callback.ClientThread;
import net.runelite.client.eventbus.EventBus;
import org.junit.Test;

/** The buy and sell highlighters restore exactly the widget instances they painted. */
public class OfferHighlighterOwnershipTest
{
	// The highlighters ignore the GameTick payload, so ticks pass null.
	private static final int ITEM_ID = 554;
	private static final int GAME_YELLOW = 0xff981f;
	private static final int CHATBOX_BLACK = 0x000000;
	private static final int REPLACEMENT_COLOR = 0x123456;
	private static final int BLUE = SellOfferHighlighter.HIGHLIGHT_BLUE.getRGB();
	private static final int RED = SellOfferHighlighter.HIGHLIGHT_RED.getRGB();

	@Test
	public void unregisteringTheBuyHighlighterRestoresOnlyThePaintedWidgets()
	{
		GeScreen screen = new GeScreen("Buy offer", "500 coins", "500");
		BuyOfferHighlighter highlighter = new BuyOfferHighlighter(screen.client(), immediateClientThread(), quotes(), taxes(), new OfferWidgetColors());
		assertUnregisterRestoresOnlyPaintedWidgets(screen, () -> highlighter.onGameTick(null), highlighter::register, highlighter::unregister);
	}

	@Test
	public void unregisteringTheSellHighlighterRestoresOnlyThePaintedWidgets()
	{
		GeScreen screen = new GeScreen("Sell offer", "200 coins", "200");
		SellOfferHighlighter highlighter = new SellOfferHighlighter(screen.client(), immediateClientThread(), lastBuys(), taxes(), new OfferWidgetColors());
		assertUnregisterRestoresOnlyPaintedWidgets(screen, () -> highlighter.onGameTick(null), highlighter::register, highlighter::unregister);
	}

	@Test
	public void aReplacedWidgetIsRestoredAndTheReplacementKeepsItsOwnColor()
	{
		GeScreen screen = new GeScreen("Sell offer", "200 coins", "200");
		SellOfferHighlighter highlighter = new SellOfferHighlighter(screen.client(), immediateClientThread(), lastBuys(), taxes(), new OfferWidgetColors());
		FakeWidget original = screen.input;

		highlighter.onGameTick(null);
		FakeWidget replacement = new FakeWidget("200", REPLACEMENT_COLOR);
		screen.input = replacement;
		highlighter.onGameTick(null);

		assertEquals("the replaced input gets its original color back", CHATBOX_BLACK, original.textColor);
		assertEquals(BLUE, replacement.textColor);

		screen.chatboxState = 0;
		highlighter.onGameTick(null);
		assertEquals("closing restores the replacement's own color, not the replaced widget's", REPLACEMENT_COLOR, replacement.textColor);
		assertEquals(CHATBOX_BLACK, original.textColor);
	}

	@Test
	public void aBuyToSellTransitionTransfersOwnershipOfReusedWidgets()
	{
		GeScreen screen = new GeScreen("Buy offer", "50 coins", "50");
		Client client = screen.client();
		OfferWidgetColors sharedColors = new OfferWidgetColors();
		BuyOfferHighlighter buy = new BuyOfferHighlighter(client, immediateClientThread(), quotes(), taxes(), sharedColors);
		SellOfferHighlighter sell = new SellOfferHighlighter(client, immediateClientThread(), lastBuys(), taxes(), sharedColors);
		EventBus eventBus = new EventBus();
		sell.register(eventBus);
		buy.register(eventBus);

		sell.onGameTick(null);
		buy.onGameTick(null);
		assertEquals(BLUE, screen.priceField.textColor);
		assertEquals(BLUE, screen.input.textColor);

		// Sell handles the same tick first, before Buy can release its highlight.
		screen.offerType.text = "Sell offer";
		sell.onGameTick(null);
		buy.onGameTick(null);
		assertEquals(RED, screen.priceField.textColor);
		assertEquals(RED, screen.input.textColor);

		buy.unregister(eventBus);
		assertEquals(RED, screen.priceField.textColor);
		assertEquals(RED, screen.input.textColor);
		sell.unregister(eventBus);
		assertEquals(GAME_YELLOW, screen.priceField.textColor);
		assertEquals(CHATBOX_BLACK, screen.input.textColor);
	}

	private static void assertUnregisterRestoresOnlyPaintedWidgets(GeScreen screen, Runnable tick,
		Consumer<EventBus> register, Consumer<EventBus> unregister)
	{
		EventBus eventBus = new EventBus();
		register.accept(eventBus);
		FakeWidget paintedPrice = screen.priceField;
		FakeWidget paintedInput = screen.input;

		tick.run();
		assertEquals(BLUE, paintedPrice.textColor);
		assertEquals(BLUE, paintedInput.textColor);

		FakeWidget replacementPrice = new FakeWidget(paintedPrice.text, REPLACEMENT_COLOR);
		FakeWidget replacementInput = new FakeWidget(paintedInput.text, REPLACEMENT_COLOR);
		screen.priceField = replacementPrice;
		screen.input = replacementInput;
		unregister.accept(eventBus);

		assertEquals(GAME_YELLOW, paintedPrice.textColor);
		assertEquals(CHATBOX_BLACK, paintedInput.textColor);
		assertEquals("a replacement the highlighter never painted is left alone", 0, replacementPrice.colorWrites);
		assertEquals("a replacement the highlighter never painted is left alone", 0, replacementInput.colorWrites);
	}

	private static ClientThread immediateClientThread()
	{
		return new ClientThread()
		{
			@Override
			public void invoke(Runnable task)
			{
				task.run();
			}
		};
	}

	private static TaxConfigCache taxes()
	{
		TaxConfigCache cache = new TaxConfigCache();
		cache.set(new TaxConfig(0.02, 5_000_000L, 50, Arrays.asList(13190)));
		return cache;
	}

	private static QuoteCache quotes()
	{
		ItemQuote quote = new Gson().fromJson("{\"item_id\":554,\"buy\":900,\"sell\":1000,\"qty\":1}", ItemQuote.class);
		QuoteCache cache = new QuoteCache(null)
		{
			@Override
			public ItemQuote get(int itemId)
			{
				return itemId == ITEM_ID ? quote : null;
			}
		};
		return cache;
	}

	private static LastBuyPriceCache lastBuys()
	{
		LastBuyPriceCache cache = new LastBuyPriceCache();
		cache.setPersonalSource(new LastBuyPriceCache.PersonalSource()
		{
			@Override
			public Long get(int itemId)
			{
				return itemId == ITEM_ID ? 100L : null;
			}

			@Override
			public void set(int itemId, long price)
			{
			}

			@Override
			public void clear()
			{
			}
		});
		return cache;
	}

	/** The GE offer-setup screen with its price prompt open; tests swap the widgets at each id. */
	private static final class GeScreen
	{
		private final FakeWidget offerType;
		private final FakeWidget title = new FakeWidget("Set a price for each item:", 0);
		private final FakeWidget offerText = new FakeWidget("", 0);
		private FakeWidget priceField;
		private FakeWidget input;
		private int chatboxState = 30;

		private GeScreen(String offerLabel, String price, String typed)
		{
			offerType = new FakeWidget(offerLabel, 0);
			priceField = new FakeWidget(price, GAME_YELLOW);
			input = new FakeWidget(typed, CHATBOX_BLACK);
		}

		private Client client()
		{
			Widget offerContainer = (Widget) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Widget.class},
				(proxy, method, args) -> {
					if ("getChild".equals(method.getName()))
					{
						int child = (Integer) args[0];
						return child == 20 ? offerType.widget : child == 41 ? priceField.widget : null;
					}
					return defaultValue(method.getReturnType());
				});
			return (Client) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Client.class},
				(proxy, method, args) -> {
					switch (method.getName())
					{
						case "getVarcIntValue":
							return chatboxState;
						case "getVarpValue":
							return ITEM_ID;
						case "getWidget":
							int group = (Integer) args[0];
							int child = (Integer) args[1];
							if (group == 465 && child == 26)
							{
								return offerContainer;
							}
							if (group == 465 && child == 27)
							{
								return offerText.widget;
							}
							if (group == 162 && child == 43)
							{
								return title.widget;
							}
							if (group == 162 && child == 44)
							{
								return input.widget;
							}
							return null;
						default:
							return defaultValue(method.getReturnType());
					}
				});
		}
	}

	private static final class FakeWidget
	{
		private final Widget widget;
		private String text;
		private int textColor;
		private int colorWrites;

		private FakeWidget(String text, int textColor)
		{
			this.text = text;
			this.textColor = textColor;
			this.widget = (Widget) Proxy.newProxyInstance(getClass().getClassLoader(), new Class<?>[] {Widget.class},
				(proxy, method, args) -> {
					switch (method.getName())
					{
						case "getText":
							return this.text;
						case "getTextColor":
							return this.textColor;
						case "setTextColor":
							this.textColor = (Integer) args[0];
							colorWrites++;
							return proxy;
						case "isHidden":
							return false;
						default:
							return defaultValue(method.getReturnType());
					}
				});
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
