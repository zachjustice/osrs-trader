package com.qualityflippingalgorithm.fill;

import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.gameval.VarClientID;
import net.runelite.api.widgets.JavaScriptCallback;
import net.runelite.api.widgets.Widget;
import net.runelite.api.widgets.WidgetSizeMode;
import net.runelite.api.widgets.WidgetTextAlignment;
import net.runelite.api.widgets.WidgetType;
import net.runelite.client.callback.ClientThread;

/**
 * Fills the GE offer-setup screen's price/quantity chatbox prompt with a
 * suggested value. Fill only -- it never presses Enter or clicks Confirm,
 * so the user still commits the value themselves.
 *
 * The mechanism (write the digits into the chatbox's full-input widget text
 * *and* into VarClientID.MESLAYERINPUT) is exactly what the game itself does
 * as the player types, decompiled from the installed Flipping Utilities
 * plugin's own quick-fill buttons
 * (~/.runelite/plugins/flipping-utilities*.jar:
 * GameUiChangesHandler.lambda$onVarClientIntChanged$2 selects
 * OfferEditor.showQuantityWidgets/showInstaSellPrices/showInstaBuyPrices by
 * matching the chatbox title *exactly* against the native strings, and each
 * of those wire a click to OfferEditor.lambda$showQuantityWidgets$4 /
 * lambda$showInstaSellPrices$7 / lambda$showInstaBuyPrices$11, which all do
 * `widget(162,44).setText(value + "*")` then
 * `client.setVarcStrValue(359, String.valueOf(value))` -- 359 is
 * VarClientID.MESLAYERINPUT, the chatbox's own backing input string.
 * That same decompile also confirms the GE quantity prompt is titled "How
 * many do you wish to buy?" for both buy *and* sell offers -- Jagex's own
 * text doesn't distinguish them, so this class doesn't either.
 *
 * This class only fills an *already open* prompt -- like Flipping
 * Utilities, it does not simulate the initial click that opens the price or
 * quantity box, so the player opens it the normal way first.
 *
 * IMPORTANT: because Flipping Utilities' own insta-buy/insta-sell/quantity
 * quick-fill buttons key off an *exact* match against the chatbox's native
 * title text (see above), this class must never overwrite
 * CHATBOX_TITLE_CHILD (162, 43) -- doing so silently breaks Flipping
 * Utilities' own detection, so its buttons stop rendering entirely (not
 * just visually covered) while this plugin's title text is showing. The
 * native title always stays untouched; the suggestion line instead lives in
 * a small text widget this class creates in the title's layer parent. RuneLite
 * only permits layer widgets to own children. The child is appended and found
 * again by a plugin-private name, so it does not claim a fixed dynamic-child
 * index that another plugin may use. Its style and position follow Flipping
 * Utilities' hint lines in the same layer, measured from a live widget dump
 * (see showSuggestion).
 */
@Singleton
public class OfferFiller
{
	// GE "Set up offer" screen (465, 26): offer-type label, read to decide
	// whether the current candidate's buy or sell price applies. Same ids
	// SellOfferHighlighter already uses (live-verified there).
	private static final int GE_GROUP = 465;
	private static final int VARP_CURRENT_GE_ITEM = 1151;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	private static final int GE_OFFER_TYPE_CHILD = 20;
	private static final String BUY_OFFER_LABEL = "Buy offer";
	private static final String SELL_OFFER_LABEL = "Sell offer";

	// Chatbox numeric-entry prompt (group 162) -- same ids SellOfferHighlighter
	// reads from.
	private static final int CHATBOX_GROUP = 162;
	private static final int CHATBOX_TITLE_CHILD = 43;
	private static final int CHATBOX_FULL_INPUT_CHILD = 44;

	private static final int VARC_CHATBOX_STATE_INDEX = 5;
	private static final int VARC_CHATBOX_STATE_NUMERIC_PROMPT = 7;
	// The GE price prompt reports 30 since a client update (live-captured via
	// the F9 widget dump); the quantity prompt still reports 7.
	private static final int VARC_CHATBOX_STATE_PRICE_PROMPT = 30;

	private static final String PRICE_PROMPT_TITLE = "Set a price for each item:";
	// Shared by buy AND sell quantity prompts -- see class doc comment.
	private static final String QUANTITY_PROMPT_TITLE = "How many do you wish to buy?";

	private static final String PRICE_SUGGESTION_PREFIX = "Suggested price";
	private static final String QUANTITY_SUGGESTION_PREFIX = "Suggested quantity";

	private static final String SUGGESTION_WIDGET_NAME = "QFA offer suggestion";
	// Matched to Flipping Utilities' hint lines in the same layer (live F9
	// capture): font 1443, colour 0x800000, left edge 10, height 20, one line
	// every 15px starting at y=5. It uses one line on the quantity prompt and
	// two on the price prompt, so ours goes on the first free line.
	private static final int SUGGESTION_FONT_ID = 1443;
	private static final int SUGGESTION_TEXT_COLOR = 0x800000;
	private static final int SUGGESTION_HOVER_COLOR = 0xFFFFFF;
	private static final int SUGGESTION_X = 10;
	private static final int SUGGESTION_HEIGHT = 20;
	private static final int QUANTITY_LINE_Y = 20;
	private static final int PRICE_LINE_Y = 35;

	private final Client client;
	private final ClientThread clientThread;
	// The key listener captures the displayed suggestion on the AWT thread.
	// Its identity and the live prompt are checked again on the client thread.
	private volatile Suggestion currentSuggestion;

	private static final class Suggestion
	{
		final Widget line;
		final Widget title;
		final Widget input;
		final Widget offer;
		final int itemId;
		final String prompt;
		final boolean buy;
		final int value;

		Suggestion(Widget line, Widget title, Widget input, Widget offer, int itemId, String prompt, boolean buy, int value)
		{
			this.line = line;
			this.title = title;
			this.input = input;
			this.offer = offer;
			this.itemId = itemId;
			this.prompt = prompt;
			this.buy = buy;
			this.value = value;
		}
	}

	@Inject
	public OfferFiller(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/**
	 * Fills the displayed suggestion after a deliberate Fill key press.
	 * Safe to call from any thread. The player accepts the value separately.
	 */
	public boolean fillSuggestion()
	{
		Suggestion suggestion = currentSuggestion;
		if (suggestion == null)
		{
			return false;
		}
		clientThread.invokeLater(() -> fill(suggestion));
		return true;
	}

	/**
	 * Shows a suggestion line ("Suggested price (E): 155") below the price
	 * prompt's native title -- which stays untouched, see class doc comment
	 * -- using whichever of buyPrice/sellPrice matches the offer type
	 * currently open. `hotkeyLabel` is the configured fill hotkey's display
	 * text (e.g. "E"), or null/blank to omit the parenthetical when no
	 * hotkey is configured. No-op if the price prompt isn't open. Client-
	 * thread-only (no ClientThread hop), reasserted each GameTick. Returns
	 * true when a suggestion is displayed. Identical redraws preserve the
	 * binding captured by a pending Fill keypress.
	 */
	public boolean labelPricePrompt(int buyPrice, int sellPrice, @Nullable String hotkeyLabel)
	{
		if (!isPricePromptOpen())
		{
			return false;
		}
		Boolean isBuyOffer = isBuyOfferOpen();
		if (isBuyOffer == null)
		{
			return false;
		}
		int price = isBuyOffer ? buyPrice : sellPrice;
		return showSuggestion(suggestionText(PRICE_SUGGESTION_PREFIX, price, hotkeyLabel), price, PRICE_LINE_Y, "Set price", isBuyOffer);
	}

	/**
	 * Same as {@link #labelPricePrompt} for the quantity prompt (suggestion
	 * line "Suggested quantity (E): 5,000" below the untouched native title
	 * "How many do you wish to buy?"). Client-thread-only, like
	 * {@link #labelPricePrompt}.
	 */
	public boolean labelQuantityPrompt(int qty, @Nullable String hotkeyLabel)
	{
		Boolean isBuyOffer = isBuyOfferOpen();
		if (isQuantityPromptOpen() && isBuyOffer != null)
		{
			return showSuggestion(suggestionText(QUANTITY_SUGGESTION_PREFIX, qty, hotkeyLabel), qty, QUANTITY_LINE_Y, "Set quantity", isBuyOffer);
		}
		return false;
	}

	/**
	 * Hides the suggestion line if it's currently showing. Callers are
	 * expected to call this on prompt transitions and whenever neither label
	 * method can display advice. Client-thread-only, like the label methods.
	 */
	public void clearSuggestion()
	{
		Suggestion previous = currentSuggestion;
		currentSuggestion = null;
		Widget title = client.getWidget(CHATBOX_GROUP, CHATBOX_TITLE_CHILD);
		Widget suggestion = previous != null ? previous.line : findSuggestion(suggestionLayer(title));
		if (suggestion != null && !suggestion.isSelfHidden())
		{
			suggestion.setHidden(true);
			suggestion.revalidate();
		}
	}

	/**
	 * Draws the suggestion as one more line in the stack of hint lines the
	 * Flipping Utilities plugin already paints in the same chatbox layer
	 * (same font, colour, left edge and 15px pitch), and makes it clickable
	 * with the same "Set ..." action. The click is a direct user action, so
	 * it is within ADR-0004's hotkey-or-click rule. `lineY` is the layer-
	 * relative top of the free line below that plugin's own lines.
	 */
	private boolean showSuggestion(String text, int value, int lineY, String action, boolean buy)
	{
		Widget title = client.getWidget(CHATBOX_GROUP, CHATBOX_TITLE_CHILD);
		Widget layer = suggestionLayer(title);
		Widget input = client.getWidget(CHATBOX_GROUP, CHATBOX_FULL_INPUT_CHILD);
		Widget offer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		if (layer == null || !visible(input) || !visible(offer))
		{
			return false;
		}
		Widget suggestion = findSuggestion(layer);
		if (suggestion == null)
		{
			suggestion = layer.createChild(-1, WidgetType.TEXT);
			suggestion.setName(SUGGESTION_WIDGET_NAME);
			suggestion.setFontId(SUGGESTION_FONT_ID);
			suggestion.setTextColor(SUGGESTION_TEXT_COLOR);
			suggestion.setXTextAlignment(WidgetTextAlignment.LEFT);
			suggestion.setYTextAlignment(WidgetTextAlignment.TOP);
			suggestion.setWidthMode(WidgetSizeMode.MINUS);
			suggestion.setOriginalWidth(0);
			suggestion.setOriginalHeight(SUGGESTION_HEIGHT);
		}
		suggestion.setOriginalX(SUGGESTION_X);
		suggestion.setOriginalY(lineY);
		suggestion.setText(text);
		suggestion.setHasListener(true);
		suggestion.setAction(1, action);
		final Widget line = suggestion;
		Suggestion previous = currentSuggestion;
		// Keep an in-flight keypress valid across a redraw of the same advice.
		if (previous == null || previous.line != line || previous.value != value || !matchesPrompt(previous))
		{
			if (previous != null && previous.line != line)
			{
				previous.line.setHidden(true);
				previous.line.revalidate();
			}
			Suggestion binding = new Suggestion(line, title, input, offer,
				client.getVarpValue(VARP_CURRENT_GE_ITEM), title.getText(), buy, value);
			currentSuggestion = binding;
			suggestion.setOnOpListener((JavaScriptCallback) ev -> fill(binding));
		}
		suggestion.setOnMouseOverListener((JavaScriptCallback) ev -> line.setTextColor(SUGGESTION_HOVER_COLOR));
		suggestion.setOnMouseLeaveListener((JavaScriptCallback) ev -> line.setTextColor(SUGGESTION_TEXT_COLOR));
		suggestion.setHidden(false);
		suggestion.revalidate();
		return true;
	}

	@Nullable
	private static Widget suggestionLayer(@Nullable Widget title)
	{
		Widget parent = title != null ? title.getParent() : null;
		return parent != null && parent.getType() == WidgetType.LAYER ? parent : null;
	}

	@Nullable
	private static Widget findSuggestion(@Nullable Widget layer)
	{
		if (layer == null)
		{
			return null;
		}
		Widget[] children = layer.getDynamicChildren();
		if (children == null)
		{
			return null;
		}
		for (Widget child : children)
		{
			if (child != null && SUGGESTION_WIDGET_NAME.equals(child.getName()))
			{
				return child;
			}
		}
		return null;
	}

	private static String suggestionText(String prefix, int value, @Nullable String hotkeyLabel)
	{
		String suffix = hotkeyLabel != null && !hotkeyLabel.isEmpty() ? " (" + hotkeyLabel + ")" : "";
		return String.format("%s%s: %,d", prefix, suffix, value);
	}

	/** A queued key press or click can only write into the prompt it was offered for. */
	private void fill(Suggestion suggestion)
	{
		if (currentSuggestion != suggestion || !visible(suggestion.line) || !matchesPrompt(suggestion))
		{
			return;
		}
		// "*" mimics the blinking text-entry cursor the game appends.
		suggestion.input.setText(suggestion.value + "*");
		client.setVarcStrValue(VarClientID.MESLAYERINPUT, String.valueOf(suggestion.value));
	}

	private boolean matchesPrompt(Suggestion suggestion)
	{
		return isNumericPromptOpen() && suggestion.prompt.equals(chatboxTitle())
			&& suggestion.title == client.getWidget(CHATBOX_GROUP, CHATBOX_TITLE_CHILD)
			&& suggestion.input == client.getWidget(CHATBOX_GROUP, CHATBOX_FULL_INPUT_CHILD)
			&& suggestion.offer == client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD)
			&& visible(suggestion.input) && visible(suggestion.offer)
			&& client.getVarpValue(VARP_CURRENT_GE_ITEM) == suggestion.itemId
			&& Boolean.valueOf(suggestion.buy).equals(isBuyOfferOpen());
	}

	private static boolean visible(@Nullable Widget widget)
	{
		return widget != null && !widget.isHidden();
	}

	private boolean isPricePromptOpen()
	{
		return isNumericPromptOpen() && PRICE_PROMPT_TITLE.equals(chatboxTitle());
	}

	private boolean isQuantityPromptOpen()
	{
		return isNumericPromptOpen() && QUANTITY_PROMPT_TITLE.equals(chatboxTitle());
	}

	private boolean isNumericPromptOpen()
	{
		int chatboxState = client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX);
		return (chatboxState == VARC_CHATBOX_STATE_NUMERIC_PROMPT || chatboxState == VARC_CHATBOX_STATE_PRICE_PROMPT)
			&& visible(client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD));
	}

	@Nullable
	private String chatboxTitle()
	{
		Widget title = client.getWidget(CHATBOX_GROUP, CHATBOX_TITLE_CHILD);
		return visible(title) ? title.getText() : null;
	}

	/** True for a buy offer, false for a sell offer, null if the offer type can't be read. */
	@Nullable
	private Boolean isBuyOfferOpen()
	{
		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		Widget offerType = offerContainer != null ? offerContainer.getChild(GE_OFFER_TYPE_CHILD) : null;
		if (offerType == null)
		{
			return null;
		}
		String text = offerType.getText();
		if (BUY_OFFER_LABEL.equals(text))
		{
			return true;
		}
		if (SELL_OFFER_LABEL.equals(text))
		{
			return false;
		}
		return null;
	}
}
