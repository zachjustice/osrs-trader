package com.flipcopilot.fill;

import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.gameval.VarClientID;
import net.runelite.api.widgets.Widget;
import net.runelite.api.widgets.WidgetTextAlignment;
import net.runelite.client.callback.ClientThread;

/**
 * Fills the GE offer-setup screen's price/quantity chatbox prompt with a
 * suggested value. Fill only -- it never presses Enter or clicks Confirm,
 * so the user still commits the value themselves, same as
 * plans/runelite-plugin.md Commit 7 asks for.
 *
 * The mechanism (write the digits into the chatbox's full-input widget text
 * *and* into VarClientID.MESLAYERINPUT) is exactly what the game itself does
 * as the player types, decompiled from the installed Flipping Utilities
 * plugin's own quick-fill buttons
 * (~/.runelite/plugins/flipping-utilities*.jar:
 * GameUiChangesHandler.lambda$onVarClientIntChanged$2 selects
 * OfferEditor.showQuantityWidgets/showInstaSellPrices/showInstaBuyPrices by
 * matching the chatbox title exactly as done here, and each of those wire a
 * click to OfferEditor.lambda$showQuantityWidgets$4 /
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
 */
@Singleton
public class OfferFiller
{
	// GE "Set up offer" screen (465, 26): offer-type label, read to decide
	// whether the current candidate's buy or sell price applies. Same ids
	// SellOfferHighlighter already uses (live-verified there).
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	private static final int GE_OFFER_TEXT_CHILD = 27;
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

	private static final String PRICE_PROMPT_TITLE = "Set a price for each item:";
	// Shared by buy AND sell quantity prompts -- see class doc comment.
	private static final String QUANTITY_PROMPT_TITLE = "How many do you wish to buy?";

	// setPromptTitle() overwrites CHATBOX_TITLE_CHILD with one of these
	// prefixes for a shortlisted item -- isPricePromptOpen()/
	// isQuantityPromptOpen() must recognize our own overwritten text too,
	// not just the native title, or the very next tick after the first
	// label write would see neither PRICE_PROMPT_TITLE nor
	// QUANTITY_PROMPT_TITLE and conclude the prompt had closed (breaking
	// both the fill hotkey and the every-tick relabel refresh). Safe to
	// prefix-match: the game itself resets this title fresh from its own
	// clientscript every time the (shared, reused-elsewhere-in-game, e.g.
	// bank/shop) numeric prompt newly opens, so a stale suggestion string
	// never survives into an unrelated prompt.
	private static final String PRICE_SUGGESTION_PREFIX = "Suggested price";
	private static final String QUANTITY_SUGGESTION_PREFIX = "Suggested quantity";

	private final Client client;
	private final ClientThread clientThread;

	@Inject
	public OfferFiller(Client client, ClientThread clientThread)
	{
		this.client = client;
		this.clientThread = clientThread;
	}

	/**
	 * Fills the open price prompt with `buyPrice` or `sellPrice`, matching
	 * whichever offer type the setup screen is currently showing. No-op if
	 * the price prompt isn't open. Safe to call from any thread.
	 */
	public void fillPrice(int buyPrice, int sellPrice)
	{
		clientThread.invokeLater(() -> {
			if (!isPricePromptOpen())
			{
				return;
			}
			Boolean isBuyOffer = isBuyOfferOpen();
			if (isBuyOffer == null)
			{
				return;
			}
			fillChatboxInput(isBuyOffer ? buyPrice : sellPrice);
		});
	}

	/** Fills the open quantity prompt with `qty`. No-op if it isn't open. Safe to call from any thread. */
	public void fillQuantity(int qty)
	{
		clientThread.invokeLater(() -> {
			if (isQuantityPromptOpen())
			{
				fillChatboxInput(qty);
			}
		});
	}

	/**
	 * Overwrites the open price prompt's title -- normally the game's own
	 * "Set a price for each item:" -- with a left-aligned suggestion line
	 * ("Suggested price (E): 155"), using whichever of buyPrice/sellPrice
	 * matches the offer type currently open. `hotkeyLabel` is the configured
	 * fill hotkey's display text (e.g. "E"), or null/blank to omit the
	 * parenthetical when no hotkey is configured. No-op if the price prompt
	 * isn't open. Client-thread-only (no ClientThread hop), like
	 * SellOfferHighlighter's per-tick recoloring -- callers are expected to
	 * reassert this every GameTick so it stays current while the prompt
	 * sits open.
	 */
	public void labelPricePrompt(int buyPrice, int sellPrice, @Nullable String hotkeyLabel)
	{
		if (!isPricePromptOpen())
		{
			return;
		}
		Boolean isBuyOffer = isBuyOfferOpen();
		if (isBuyOffer == null)
		{
			return;
		}
		setPromptTitle(suggestionText(PRICE_SUGGESTION_PREFIX, isBuyOffer ? buyPrice : sellPrice, hotkeyLabel));
	}

	/**
	 * Same as {@link #labelPricePrompt} for the quantity prompt (native
	 * title "How many do you wish to buy?" -> "Suggested quantity (E):
	 * 5,000"). Client-thread-only, like {@link #labelPricePrompt}.
	 */
	public void labelQuantityPrompt(int qty, @Nullable String hotkeyLabel)
	{
		if (isQuantityPromptOpen())
		{
			setPromptTitle(suggestionText(QUANTITY_SUGGESTION_PREFIX, qty, hotkeyLabel));
		}
	}

	private void setPromptTitle(String text)
	{
		Widget title = client.getWidget(CHATBOX_GROUP, CHATBOX_TITLE_CHILD);
		if (title == null)
		{
			return;
		}
		title.setText(text);
		title.setXTextAlignment(WidgetTextAlignment.LEFT);
	}

	private static String suggestionText(String prefix, int value, @Nullable String hotkeyLabel)
	{
		String suffix = hotkeyLabel != null && !hotkeyLabel.isEmpty() ? " (" + hotkeyLabel + ")" : "";
		return String.format("%s%s: %,d", prefix, suffix, value);
	}

	private void fillChatboxInput(int value)
	{
		Widget input = client.getWidget(CHATBOX_GROUP, CHATBOX_FULL_INPUT_CHILD);
		if (input == null)
		{
			return;
		}
		// "*" mimics the blinking text-entry cursor the game itself appends
		// while the player is typing.
		input.setText(value + "*");
		client.setVarcStrValue(VarClientID.MESLAYERINPUT, String.valueOf(value));
	}

	private boolean isPricePromptOpen()
	{
		return isNumericPromptOpen() && matchesTitle(chatboxTitle(), PRICE_PROMPT_TITLE, PRICE_SUGGESTION_PREFIX);
	}

	private boolean isQuantityPromptOpen()
	{
		return isNumericPromptOpen() && matchesTitle(chatboxTitle(), QUANTITY_PROMPT_TITLE, QUANTITY_SUGGESTION_PREFIX);
	}

	private static boolean matchesTitle(@Nullable String title, String nativeTitle, String suggestionPrefix)
	{
		return nativeTitle.equals(title) || (title != null && title.startsWith(suggestionPrefix));
	}

	private boolean isNumericPromptOpen()
	{
		return client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) == VARC_CHATBOX_STATE_NUMERIC_PROMPT
			&& client.getWidget(GE_GROUP, GE_OFFER_TEXT_CHILD) != null;
	}

	@Nullable
	private String chatboxTitle()
	{
		Widget title = client.getWidget(CHATBOX_GROUP, CHATBOX_TITLE_CHILD);
		return title != null ? title.getText() : null;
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
