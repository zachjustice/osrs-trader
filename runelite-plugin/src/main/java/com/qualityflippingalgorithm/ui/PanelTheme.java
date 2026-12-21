package com.qualityflippingalgorithm.ui;

import java.awt.Color;
import java.awt.Font;
import java.awt.font.TextAttribute;
import java.util.Collections;
import javax.swing.BorderFactory;
import javax.swing.border.Border;
import net.runelite.client.ui.FontManager;
import net.runelite.client.util.QuantityFormatter;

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
 * Fonts pair deliberately: the game's own pixel face carries every name and
 * number (it is the vernacular of the subject, and it is what the numbers
 * look like on the other side of the screen), while a small sans face is
 * used ONLY for the uppercase section eyebrows and row labels, where the
 * pixel face turns to mush at this size.
 */
final class PanelTheme
{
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
	static final Color TEXT = new Color(0xDEDEE2);
	/** Labels, eyebrows, and anything the eye should skip. */
	static final Color DIM = new Color(0x85858C);
	/** Placeholder values that are not wired to data yet. */
	static final Color TBD = new Color(0x5E5E66);

	static final Font HERO = FontManager.getRunescapeBoldFont().deriveFont(16f);
	static final Font VALUE = FontManager.getRunescapeFont();
	static final Font VALUE_BOLD = FontManager.getRunescapeBoldFont();
	static final Font SMALL = FontManager.getRunescapeSmallFont();
	static final Font LABEL = tracked(FontManager.getDefaultFont().deriveFont(Font.BOLD, 10f), 0.08f);
	static final Font EYEBROW = tracked(FontManager.getDefaultFont().deriveFont(Font.BOLD, 9f), 0.16f);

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

	@SuppressWarnings("unchecked")
	private static Font tracked(Font font, float tracking)
	{
		return font.deriveFont(Collections.singletonMap(TextAttribute.TRACKING, tracking));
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

	/** "1,232" -- exact, for prices the operator will type into a prompt. */
	static String exact(long value)
	{
		return String.format("%,d", value);
	}

	/**
	 * "8,640" up to five figures, then "194.6K" -- totals stay exact while a
	 * hand could still read them, and collapse once they cannot.
	 */
	static String compact(long value)
	{
		long magnitude = Math.abs(value);
		if (magnitude < 10_000)
		{
			return exact(value);
		}
		String sign = value < 0 ? "-" : "";
		return sign + QuantityFormatter.quantityToRSDecimalStack((int) Math.min(magnitude, Integer.MAX_VALUE), true);
	}

	/** "+4.4%" / "-1.2%", or "0%" when the ratio is missing. */
	static String percent(double ratio)
	{
		double pct = ratio * 100d;
		String sign = pct > 0 ? "+" : "";
		return sign + String.format(Math.abs(pct) < 10 ? "%.1f%%" : "%.0f%%", pct);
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
