package com.qualityflippingalgorithm.ui;

/**
 * The time ranges the Stats card can show, in the order the picker lists
 * them. Each one resolves to a lower bound on a flip's sell-completion time;
 * there is never an upper bound, so "now" is always included.
 *
 * Swing-free on purpose, like {@link TradeView} -- the range arithmetic is
 * the part worth testing, and it should not need a panel to exercise.
 */
public enum StatsWindow
{
	ALL("All", "This is every flip in your log.", 0L),

	SESSION("Session", "This is every flip since you logged in. "
		+ "The count starts again at your next login.", 0L),

	H1("1hr", "This is every flip in the last hour.", 3_600_000L),

	H12("12hr", "This is every flip in the last 12 hours.", 12L * 3_600_000L),

	H24("24hr", "This is every flip in the last 24 hours.", 24L * 3_600_000L),

	W1("1 week", "This is every flip in the last 7 days.", 7L * 24L * 3_600_000L);

	private final String label;
	private final String help;

	/** Length of a rolling range, in ms. Zero for the two anchored ranges. */
	private final long durationMs;

	StatsWindow(String label, String help, long durationMs)
	{
		this.label = label;
		this.help = help;
		this.durationMs = durationMs;
	}

	public String label()
	{
		return label;
	}

	public String help()
	{
		return help;
	}

	/**
	 * The earliest sell-completion time this range counts, inclusive.
	 *
	 * @param nowMs          wall clock, so a rolling range moves as time
	 *                       passes without any new data arriving.
	 * @param sessionStartMs when the current login began.
	 */
	public long startMs(long nowMs, long sessionStartMs)
	{
		switch (this)
		{
			case ALL:
				return Long.MIN_VALUE;
			case SESSION:
				return sessionStartMs;
			default:
				return nowMs - durationMs;
		}
	}

	@Override
	public String toString()
	{
		// The picker renders enum values directly; this keeps "1 week" out of
		// SCREAMING_CASE without a renderer that only exists to relabel.
		return label;
	}
}
