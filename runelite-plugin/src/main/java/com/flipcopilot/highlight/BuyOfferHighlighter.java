package com.flipcopilot.highlight;

import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import java.awt.Color;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.events.GameTick;
import net.runelite.api.widgets.Widget;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;

/**
 * Colors two spots on the GE "Set up offer" buy screen against the item's
 * current recommended sell price: blue below break-even, red above, no
 * highlight at break-even or with no live quote for the item.
 *
 * Break-even here is not {@link BreakEven#breakEvenPrice} -- that answers
 * "what sell price recovers a known cost basis", which doesn't apply before
 * a buy exists. A buy's break-even is simpler: the model's own current
 * recommended sell price already fixes the tax, so the largest buy price
 * that still profits is just that sell price's after-tax proceeds
 * ({@link BreakEven#netProceeds}) -- no search needed.
 *
 * Widget ids and mechanism mirror {@link SellOfferHighlighter} exactly (same
 * offer-container price field, same chatbox numeric-prompt hook); only the
 * offer-type gate, price source, and comparison direction differ (a *lower*
 * buy price is the profitable direction, unlike a sell offer's higher).
 */
@Singleton
public class BuyOfferHighlighter
{
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	private static final int GE_OFFER_TEXT_CHILD = 27;
	private static final int GE_OFFER_TYPE_CHILD = 20;
	private static final int GE_OFFER_PRICE_VALUE_CHILD = 41;

	private static final int CHATBOX_GROUP = 162;
	private static final int CHATBOX_TITLE_CHILD = 43;
	private static final int CHATBOX_FULL_INPUT_CHILD = 44;

	private static final String PRICE_PROMPT_TITLE = "Set a price for each item:";
	private static final String BUY_OFFER_LABEL = "Buy offer";

	private static final int VARC_CHATBOX_STATE_INDEX = 5;
	private static final int VARC_CHATBOX_STATE_NUMERIC_PROMPT = 7;
	// The GE price prompt reports 30 since a client update (live-captured via
	// the F9 widget dump); the quantity prompt still reports 7.
	private static final int VARC_CHATBOX_STATE_PRICE_PROMPT = 30;

	private static final int VARP_CURRENT_GE_ITEM = 1151;

	private final Client client;
	private final QuoteCache quoteCache;
	private final TaxConfigCache taxConfigCache;

	private boolean chatboxPriceEntryOpen;
	@Nullable
	private Integer chatboxDefaultColor;
	@Nullable
	private Integer priceFieldDefaultColor;

	@Inject
	public BuyOfferHighlighter(Client client, QuoteCache quoteCache, TaxConfigCache taxConfigCache)
	{
		this.client = client;
		this.quoteCache = quoteCache;
		this.taxConfigCache = taxConfigCache;
	}

	public void register(EventBus eventBus)
	{
		eventBus.register(this);
	}

	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
		resetChatboxState();
		priceFieldDefaultColor = null;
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
		boolean open = isPriceChatboxOpenNow();
		if (open)
		{
			recolorChatboxInput();
		}
		else if (chatboxPriceEntryOpen)
		{
			restoreChatboxColor();
			resetChatboxState();
		}
		chatboxPriceEntryOpen = open;
	}

	/** True only while the OPEN chatbox is the buy-side price prompt -- never the quantity prompt or an unrelated (bank/shop) numeric prompt. */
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
		// Sell-side highlighting is SellOfferHighlighter's job.
		return isBuyOfferOpen();
	}

	/** True while the offer container is showing a buy offer's setup screen. */
	private boolean isBuyOfferOpen()
	{
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		Widget offerType = offerContainer != null ? offerContainer.getChild(GE_OFFER_TYPE_CHILD) : null;
		return offerType != null && BUY_OFFER_LABEL.equals(offerType.getText());
	}

	/** The "Price per item: X coins" summary -- visible whenever the buy-setup screen is, not just while typing. */
	private void recolorPriceField()
	{
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		Widget priceField = offerContainer != null ? offerContainer.getChild(GE_OFFER_PRICE_VALUE_CHILD) : null;
		// Same staleness caveat as SellOfferHighlighter: the offer-type
		// label's text goes stale while the container is hidden, so
		// isBuyOfferOpen() is only trustworthy at the moment priceField
		// itself is visible.
		if (priceField == null || priceField.isHidden() || !isBuyOfferOpen())
		{
			priceFieldDefaultColor = null;
			return;
		}
		if (priceFieldDefaultColor == null)
		{
			priceFieldDefaultColor = priceField.getTextColor();
		}

		int itemId = client.getVarpValue(VARP_CURRENT_GE_ITEM);
		applyBreakEvenColor(priceField, itemId, priceFieldDefaultColor);
	}

	private void recolorChatboxInput()
	{
		Widget input = client.getWidget(CHATBOX_GROUP, CHATBOX_FULL_INPUT_CHILD);
		if (input == null)
		{
			return;
		}
		if (chatboxDefaultColor == null)
		{
			chatboxDefaultColor = input.getTextColor();
		}

		int itemId = client.getVarpValue(VARP_CURRENT_GE_ITEM);
		applyBreakEvenColor(input, itemId, chatboxDefaultColor);
	}

	private void applyBreakEvenColor(Widget widget, int itemId, int defaultColor)
	{
		ItemQuote quote = quoteCache.get(itemId);
		TaxConfig taxConfig = taxConfigCache.get();
		if (quote == null || !quote.hasQuote() || taxConfig == null)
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

		long breakEvenPrice = BreakEven.netProceeds(quote.getSell(), itemId, taxConfig);
		long shown = Long.parseLong(digits);
		if (shown < breakEvenPrice)
		{
			widget.setTextColor(SellOfferHighlighter.HIGHLIGHT_BLUE.getRGB());
		}
		else if (shown > breakEvenPrice)
		{
			widget.setTextColor(SellOfferHighlighter.HIGHLIGHT_RED.getRGB());
		}
		else
		{
			widget.setTextColor(SellOfferHighlighter.HIGHLIGHT_BREAK_EVEN.getRGB());
		}
	}

	private void restoreChatboxColor()
	{
		Widget input = client.getWidget(CHATBOX_GROUP, CHATBOX_FULL_INPUT_CHILD);
		if (input != null && chatboxDefaultColor != null)
		{
			input.setTextColor(chatboxDefaultColor);
		}
	}

	private void resetChatboxState()
	{
		chatboxPriceEntryOpen = false;
		chatboxDefaultColor = null;
	}
}
