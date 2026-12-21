package com.qualityflippingalgorithm.highlight;

import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import java.awt.Color;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.events.GameTick;
import net.runelite.api.widgets.Widget;
import net.runelite.client.callback.ClientThread;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;

/**
 * Colors two spots on the GE "Set up offer" sell screen against the item's
 * last recorded buy price: blue above break-even, red below, no highlight
 * at break-even or with no last-buy on record.
 *
 * 1. The "Price per item: X coins" summary on the offer-setup screen itself
 *    (group 465, offer container child 26 -> value child 41, immediately
 *    after the "Price per item:" label at child 37 -- same +4 offset as
 *    "Quantity:" (30) -> its value (34)). This is what's visible for most
 *    of the time the screen is open.
 * 2. The live chatbox input while actively typing a new price. The GE price
 *    prompt is not a widget text field -- it's the chatbox's numeric-input
 *    prompt (confirmed by decompiling both RuneLite's bundled
 *    GrandExchangePlugin and the installed Flipping Utilities plugin, which
 *    hooks the exact same flow to draw its own offer-editor overlay).
 *    VarClientInt index 5 tracks the chatbox dialog state (7 == a numeric
 *    prompt is open); the typed digits live in CHATBOX_FULL_INPUT (group
 *    162, child 44), re-read once per game tick while the prompt is open
 *    (there's no per-keystroke widget event to hook, and a 600ms tick is
 *    imperceptible for a human typing digits).
 *
 * All widget/varc/varp ids here were live-verified against a running client
 * (GeWidgetDebugLogger's tree dump), not guessed.
 */
@Singleton
public class SellOfferHighlighter
{
	// WidgetInfo.GRAND_EXCHANGE_OFFER_CONTAINER / _TEXT (group 465).
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	private static final int GE_OFFER_TEXT_CHILD = 27;
	// Children within the offer container (465, 26).
	private static final int GE_OFFER_TYPE_CHILD = 20;
	private static final int GE_OFFER_PRICE_VALUE_CHILD = 41;

	// WidgetInfo.CHATBOX_TITLE / CHATBOX_FULL_INPUT (group 162).
	private static final int CHATBOX_GROUP = 162;
	private static final int CHATBOX_TITLE_CHILD = 43;
	private static final int CHATBOX_FULL_INPUT_CHILD = 44;

	private static final String PRICE_PROMPT_TITLE = "Set a price for each item:";
	private static final String SELL_OFFER_LABEL = "Sell offer";

	// VarClientInt index for the chatbox dialog "type"; 7 is a numeric-entry
	// prompt (confirmed via Flipping Utilities), 0 is closed.
	private static final int VARC_CHATBOX_STATE_INDEX = 5;
	private static final int VARC_CHATBOX_STATE_NUMERIC_PROMPT = 7;
	// The GE price prompt reports 30 since a client update (live-captured via
	// the F9 widget dump); the quantity prompt still reports 7.
	private static final int VARC_CHATBOX_STATE_PRICE_PROMPT = 30;

	// VarPlayer.CURRENT_GE_ITEM -- the item id backing the open offer.
	private static final int VARP_CURRENT_GE_ITEM = 1151;

	static final Color HIGHLIGHT_BLUE = new Color(0, 133, 255);
	static final Color HIGHLIGHT_RED = new Color(255, 60, 60);
	// GE coin amounts already render in the game's own yellow by default, so
	// this needs to read as deliberately "at break-even" rather than
	// unstyled text -- a warmer gold, clearly apart from both the vanilla
	// coin yellow and the orange "Convenience fee" text on this same screen.
	static final Color HIGHLIGHT_BREAK_EVEN = new Color(255, 200, 0);

	private final Client client;
	private final ClientThread clientThread;
	private final LastBuyPriceCache lastBuyPriceCache;
	private final TaxConfigCache taxConfigCache;

	private final OfferWidgetColors colors;

	@Inject
	public SellOfferHighlighter(Client client, ClientThread clientThread, LastBuyPriceCache lastBuyPriceCache, TaxConfigCache taxConfigCache,
		OfferWidgetColors colors)
	{
		this.client = client;
		this.clientThread = clientThread;
		this.lastBuyPriceCache = lastBuyPriceCache;
		this.taxConfigCache = taxConfigCache;
		this.colors = colors;
	}

	public void register(EventBus eventBus)
	{
		eventBus.register(this);
	}

	/**
	 * Restores the widgets still painted. Plugin shutdown runs off the client
	 * thread, so the restore hops there; no tick can repaint after it since
	 * this is already off the event bus.
	 */
	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
		clientThread.invoke(() -> {
			colors.priceField.release(PaintedWidget.Owner.SELL);
			colors.chatboxInput.release(PaintedWidget.Owner.SELL);
		});
	}

	@Subscribe
	public void onGameTick(GameTick event)
	{
		recolorPriceField();

		// Re-derived fresh every tick, deliberately not latched off
		// VarClientIntChanged: that event can fire on the same tick the
		// chatbox title widget's text is still the PREVIOUS prompt's (the
		// title repaint and the varc flip aren't ordered against each
		// other), so a one-time read at the transition can wrongly latch
		// "price prompt open" onto what is actually the quantity prompt --
		// and once latched it stayed wrong until the box closed, painting
		// break-even colors into the quantity digits for the whole prompt.
		// A GameTick always lands after a tick's widget updates settle, so
		// checking here instead is race-free.
		if (isPriceChatboxOpenNow())
		{
			recolorChatboxInput();
		}
		else
		{
			colors.chatboxInput.release(PaintedWidget.Owner.SELL);
		}
	}

	/** True only while the OPEN chatbox is the sell-side price prompt -- never the quantity prompt or an unrelated (bank/shop) numeric prompt. */
	private boolean isPriceChatboxOpenNow()
	{
		int chatboxState = client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX);
		if (chatboxState != VARC_CHATBOX_STATE_NUMERIC_PROMPT && chatboxState != VARC_CHATBOX_STATE_PRICE_PROMPT)
		{
			return false;
		}
		if (client.getWidget(GE_GROUP, GE_OFFER_TEXT_CHILD) == null)
		{
			// A numeric prompt is open, but not one belonging to the GE
			// offer flow (e.g. bank "Enter quantity") -- ignore it.
			return false;
		}
		Widget chatboxTitle = client.getWidget(CHATBOX_GROUP, CHATBOX_TITLE_CHILD);
		if (chatboxTitle == null || !PRICE_PROMPT_TITLE.equals(chatboxTitle.getText()))
		{
			// The quantity prompt, not the price prompt -- out of scope.
			return false;
		}
		// Buy-side highlighting is BuyOfferHighlighter's job.
		return isSellOfferOpen();
	}

	/** True while the offer container is showing a sell offer's setup screen. */
	private boolean isSellOfferOpen()
	{
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		Widget offerType = offerContainer != null ? offerContainer.getChild(GE_OFFER_TYPE_CHILD) : null;
		return offerType != null && SELL_OFFER_LABEL.equals(offerType.getText());
	}

	/** The "Price per item: X coins" summary -- visible whenever the sell-setup screen is, not just while typing. */
	private void recolorPriceField()
	{
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		Widget field = offerContainer != null ? offerContainer.getChild(GE_OFFER_PRICE_VALUE_CHILD) : null;
		// The offer-type label's text goes stale while the container is
		// hidden (it isn't cleared on close, just hidden with the rest of
		// the subview), so isSellOfferOpen() is only trustworthy at the
		// moment priceField itself is visible -- confirmed live: every
		// child under the offer container hides/shows together.
		if (field == null || field.isHidden() || !isSellOfferOpen())
		{
			colors.priceField.release(PaintedWidget.Owner.SELL);
			return;
		}
		int defaultColor = colors.priceField.claim(PaintedWidget.Owner.SELL, field);

		int itemId = client.getVarpValue(VARP_CURRENT_GE_ITEM);
		applyBreakEvenColor(field, itemId, defaultColor);
	}

	private void recolorChatboxInput()
	{
		Widget input = client.getWidget(CHATBOX_GROUP, CHATBOX_FULL_INPUT_CHILD);
		if (input == null)
		{
			colors.chatboxInput.release(PaintedWidget.Owner.SELL);
			return;
		}
		int defaultColor = colors.chatboxInput.claim(PaintedWidget.Owner.SELL, input);

		int itemId = client.getVarpValue(VARP_CURRENT_GE_ITEM);
		applyBreakEvenColor(input, itemId, defaultColor);
	}

	private void applyBreakEvenColor(Widget widget, int itemId, int defaultColor)
	{
		Long lastBuyPrice = lastBuyPriceCache.get(itemId);
		TaxConfig taxConfig = taxConfigCache.get();
		if (lastBuyPrice == null || taxConfig == null)
		{
			widget.setTextColor(defaultColor);
			return;
		}

		String digits = widget.getText().replaceAll("[^0-9]", "");
		if (digits.isEmpty())
		{
			widget.setTextColor(defaultColor);
			return;
		}

		long breakEvenPrice = BreakEven.breakEvenPrice(lastBuyPrice, itemId, taxConfig);
		long shown = Long.parseLong(digits);
		if (shown > breakEvenPrice)
		{
			widget.setTextColor(HIGHLIGHT_BLUE.getRGB());
		}
		else if (shown < breakEvenPrice)
		{
			widget.setTextColor(HIGHLIGHT_RED.getRGB());
		}
		else
		{
			widget.setTextColor(HIGHLIGHT_BREAK_EVEN.getRGB());
		}
	}
}
