package com.flipcopilot.ui;

import javax.annotation.Nullable;

/**
 * The round-trip deadlines the server prices a flip under, in the order the
 * picker lists them. A tier is stated as ONE number of minutes covering BOTH
 * legs -- the buy window and the sell window get half each -- so the 240 tier
 * is a two-hour buy window followed by a two-hour sell window, four hours in
 * all.
 *
 * The list is a constant here, not read from the server's
 * {@code available_horizons} ({@code GET /api/preferences}). A tier the
 * server does not have configured comes back as a 422: that drift is meant to
 * be loud, not silently rounded to the nearest tier the server does know.
 * For the same reason a saved default this list lacks is not rounded: the
 * picker falls back to the plugin's own tier (see {@link #ofMinutes}).
 *
 * Swing-free on purpose, like {@link StatsWindow} -- the picker renders enum
 * values directly, so {@link #toString()} returns the label and no cell
 * renderer exists only to relabel.
 */
public enum TradeHorizonTier
{
	M30("30 min", 30),

	M60("1 hour", 60),

	M240("4 hours", 240),

	M480("8 hours", 480);

	/** What the API's `horizon` query parameter carries. */
	private final int minutes;

	private final String label;

	TradeHorizonTier(String label, int minutes)
	{
		this.label = label;
		this.minutes = minutes;
	}

	public String label()
	{
		return label;
	}

	/** The whole round trip, in minutes -- what the server is asked for. */
	public int minutes()
	{
		return minutes;
	}

	/** The tier priced over exactly {@code minutes}, or null when the picker lists none. */
	@Nullable
	public static TradeHorizonTier ofMinutes(int minutes)
	{
		for (TradeHorizonTier tier : values())
		{
			if (tier.minutes == minutes)
			{
				return tier;
			}
		}
		return null;
	}

	public String help()
	{
		return "This is the time for the whole trade: the buy and then the sell. "
			+ "The tool looks for items it thinks can finish in this time. "
			+ "This time is a target, not a promise. "
			+ "A trade can finish sooner, or later, or not at all.";
	}

	@Override
	public String toString()
	{
		// The picker renders enum values directly; this keeps "30 min" out of
		// SCREAMING_CASE without a renderer that only exists to relabel.
		return label;
	}
}
