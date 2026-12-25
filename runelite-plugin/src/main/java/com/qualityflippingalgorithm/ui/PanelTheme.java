package com.qualityflippingalgorithm.ui;

import java.awt.Color;
import java.awt.Cursor;
import java.awt.Font;
import java.util.Locale;
import javax.swing.AbstractButton;
import javax.swing.BorderFactory;
import javax.swing.JButton;
import javax.swing.JToggleButton;
import javax.swing.border.Border;
import javax.swing.plaf.basic.BasicButtonUI;
import net.runelite.client.ui.FontManager;
import net.runelite.client.ui.PluginPanel;

/**
 * The Sidebar's shared palette, fonts, and number formatting.
 *
 * Two rules hold the design together and every new widget must follow them:
 *
 * 1. Side is colour. {@link #BID} (cool blue) always means the buy side of a
 *    trade and {@link #ASK} (warm orange) always means the sell side, in the
 *    Sidebar exactly as in the game overlays -- BID/ASK are the same values
 *    SellOfferHighlighter paints in-game, so a price reads the same whether
 *    the operator is looking at the panel or at the Offer Setup screen.
 *    Never colour a buy figure warm or a sell figure cool. The trade card's
 *    "Buy at" row extends this rather than breaking it: it is coloured
 *    {@link #BID} when the trade is estimated profitable, {@link #EVEN} at
 *    breakeven, {@link #LOSS} if unprofitable -- the same blue/gold/red
 *    SellOfferHighlighter already paints in-game against break-even, just
 *    applied to the buy price against the current recommended sell instead
 *    of against the operator's own last buy. A profitable buy is the
 *    overwhelmingly common case, so this rarely reads as anything but "this
 *    is the buy side" in practice.
 * 2. Gold is money the operator is being asked to commit; green/red is money
 *    the model expects them to make or lose. Keep those two apart.
 *
 * Use the game font for names and figures. Use the client sans face for
 * instructions, labels and controls that must stay clear at small sizes.
 */
final class PanelTheme
{
	/** Inset of the shared label and amount columns from the edge of a section. */
	static final int GUTTER_PX = 10;
	// Leave room for both gutters, the card border and RuneLite's viewport padding.
	static final int CONTENT_WIDTH = PluginPanel.PANEL_WIDTH - 2 * (GUTTER_PX + PluginPanel.BORDER_OFFSET + 1);

	/** Swing HTML needs an explicit width inside both gutters and RuneLite's scrollbar. */
	private static final int TEXT_WRAP_PX = 162;

	/** Panel ground, behind the cards. Darker than the cards so they lift. */
	static final Color INK = new Color(0x141416);
	/** Card ground. */
	static final Color CARD = new Color(0x232326);
	/** A card's inset sub-block (the stat table). */
	static final Color RAISED = new Color(0x2B2B2F);
	/** Hairline rules and card borders. */
	static final Color EDGE = new Color(0x3A3A3F);

	/** Coin gold -- prices and quantities the operator is asked to commit. */
	static final Color GOLD = new Color(0xE8B15C);
	/** The low side of the spread: where you buy. Matches the in-game blue. */
	static final Color BID = new Color(0x4E9FD6);
	/** The high side of the spread: where you sell. */
	static final Color ASK = new Color(0xE0703C);
	/** Expected gain. */
	static final Color GAIN = new Color(0x62C97C);
	/** Expected loss, and hard failures. */
	static final Color LOSS = new Color(0xE05A5A);
	/** Break-even, matching SellOfferHighlighter's in-game gold. */
	static final Color EVEN = new Color(0xFFC800);

	/** Primary reading colour for values. */
	static final Color TEXT = new Color(0xE7E8EB);
	/** Labels, eyebrows, and anything the eye should skip. */
	static final Color DIM = new Color(0xB3B3BC);

	static final Font HERO = FontManager.getRunescapeBoldFont().deriveFont(18f);
	static final Font AMOUNT = FontManager.getRunescapeBoldFont().deriveFont(20f);
	static final Font CONTROL = FontManager.getDefaultFont().deriveFont(Font.BOLD, 12f);
	static final Font BODY = FontManager.getDefaultFont().deriveFont(12f);
	static final Font VALUE = FontManager.getRunescapeFont();
	static final Font VALUE_BOLD = FontManager.getRunescapeBoldFont();
	static final Font SMALL = FontManager.getRunescapeSmallFont();
	static final Font LABEL = BODY;

	private PanelTheme()
	{
	}

	/** A card: hairline border plus interior padding, on {@link #CARD}. */
	static Border card()
	{
		return BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(EDGE),
			BorderFactory.createEmptyBorder(8, 8, 8, 8));
	}

	static Border pad(int top, int left, int bottom, int right)
	{
		return BorderFactory.createEmptyBorder(top, left, bottom, right);
	}

	/** The native button fill can hide the theme, especially with the macOS look and feel. */
	private static void styleControl(AbstractButton button, String help)
	{
		button.setUI(new BasicButtonUI());
		button.setFont(CONTROL);
		button.setCursor(Cursor.getPredefinedCursor(Cursor.HAND_CURSOR));
		button.setToolTipText(tooltip(help));
		button.setForeground(TEXT);
		button.setRolloverEnabled(true);
	}

	static JToggleButton toggle(String text, String help)
	{
		JToggleButton button = new JToggleButton(text);
		styleControl(button, help);
		return button;
	}

	static Border buttonBorder(int horizontal)
	{
		return BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(EDGE), pad(6, horizontal, 6, horizontal));
	}

	static JButton button(String text, String help)
	{
		JButton button = new JButton(text);
		styleControl(button, help);
		button.setBackground(RAISED);
		button.setBorder(buttonBorder(6));
		button.getModel().addChangeListener(e -> {
			boolean active = button.getModel().isRollover() || button.getModel().isPressed();
			button.setBackground(active ? EDGE : RAISED);
			button.setForeground(active ? GOLD : TEXT);
		});
		return button;
	}

	/**
	 * Wraps help text as a tooltip. Every explanation in the Sidebar is
	 * written in Simplified Technical English -- one idea to a sentence,
	 * active voice, present tense, common words -- and each sentence starts
	 * its own line so a hover reads as a short list, not a paragraph.
	 */
	static String tooltip(String help)
	{
		return "<html>" + help.trim().replace(". ", ".<br>") + "</html>";
	}

	/** Wrap plain text at the available Sidebar width. */
	static String wrapped(String text)
	{
		return "<html><div style='width:" + TEXT_WRAP_PX + "px'>" + escape(text) + "</div></html>";
	}

	/** Escape dynamic text before including it in Swing HTML. */
	static String escape(String text)
	{
		return text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;").replace("\"", "&quot;");
	}

	/** Use the same digits and separators as the English game client, independent of the JVM locale. */
	static String exact(long value)
	{
		return String.format(Locale.ENGLISH, "%,d", value);
	}

	/** Show the sign on gains and losses. Zero is a result in its own right. */
	static String signedGp(long value)
	{
		return (value > 0 ? "+" : "") + exact(value) + " gp";
	}

	/** Keep the direction of fractional expected gains and losses that would read as zero. */
	static String estimatedGp(double value)
	{
		if (value == 0 || Math.abs(value) >= 1)
		{
			return signedGp(Math.round(value));
		}
		if (Math.abs(value) < 0.01)
		{
			return value > 0 ? "+<0.01 gp" : "-<0.01 gp";
		}
		return String.format(Locale.ENGLISH, "%+.2f gp", value);
	}

	/** Use one decimal below 10% and whole percentage points above it. */
	static String percent(double ratio)
	{
		double pct = ratio * 100d;
		String sign = pct > 0 ? "+" : "";
		return sign + String.format(Locale.ENGLISH, Math.abs(pct) < 10 ? "%.1f%%" : "%.0f%%", pct);
	}

	/** Green above zero, red below, dim at exactly zero. */
	static Color signColor(double value)
	{
		if (value > 0)
		{
			return GAIN;
		}
		return value < 0 ? LOSS : DIM;
	}

	/** "just now" / "2m ago" / "1h ago" for a unix-seconds timestamp. */
	static String age(double epochSeconds)
	{
		long secs = Math.max(0, (System.currentTimeMillis() / 1000L) - (long) epochSeconds);
		if (secs < 45)
		{
			return "just now";
		}
		if (secs < 3600)
		{
			return (secs / 60) + "m ago";
		}
		return (secs / 3600) + "h ago";
	}
}
