package com.qualityflippingalgorithm.ui;

import java.awt.Dimension;
import java.awt.FontMetrics;
import java.awt.GradientPaint;
import java.awt.Graphics;
import java.awt.Graphics2D;
import java.awt.RenderingHints;
import javax.annotation.Nullable;
import javax.swing.JComponent;

/**
 * The Sidebar's one drawn figure: the spread the flip is trying to capture.
 *
 * A flip is nothing but the gap between two prices, so the panel draws that
 * gap directly instead of leaving the operator to subtract two numbers in
 * their head. The rail's axis spans every price known for the item; the
 * filled bar is the suggested buy-to-sell span, running blue (buy) to
 * orange (sell) so it reads in the same colour language as the rest of the
 * panel and the in-game overlays. Ticks mark what the item is trading at
 * right now on the wiki, and where the operator's own break-even sits.
 *
 * Everything here is derived from values the panel already has -- the rail
 * never fetches or computes anything the check table in `flip explain`
 * cannot account for.
 */
class SpreadRail extends JComponent
{
	private static final int HEIGHT = 46;
	private static final int TRACK_TOP = 9;
	private static final int TRACK_HEIGHT = 9;
	private static final int TICK_TOP = 4;
	private static final int TICK_BOTTOM = 22;
	private static final int LABEL_BASELINE = 31;
	private static final int LEGEND_BASELINE = 43;
	private static final int LEGEND_SWATCH_TOP = 36;
	private static final int LEGEND_SWATCH_HEIGHT = 7;
	private static final int LEGEND_GAP = 12;
	/** Keeps the end handles and their labels off the component's edges. */
	private static final int INSET = 3;

	private boolean hasData;
	private int buy;
	private int sell;
	private double lo;
	private double hi;
	@Nullable
	private Integer instaBuy;
	@Nullable
	private Integer instaSell;
	@Nullable
	private Long breakEven;

	SpreadRail()
	{
		setOpaque(false);
		Dimension size = new Dimension(0, HEIGHT);
		setPreferredSize(size);
		setMinimumSize(size);
		setMaximumSize(new Dimension(Integer.MAX_VALUE, HEIGHT));
	}

	/**
	 * @param breakEven the operator's break-even sell price against their own
	 *                  last buy, or null when there is none to show: they
	 *                  hold none of the item, they have never bought it, or
	 *                  the tax config has not loaded yet. A null break-even
	 *                  draws no gold tick and does not widen the axis.
	 */
	void setSpread(int buy, int sell, @Nullable Integer instaBuy, @Nullable Integer instaSell, @Nullable Long breakEven)
	{
		this.hasData = true;
		this.buy = buy;
		this.sell = sell;
		this.instaBuy = instaBuy;
		this.instaSell = instaSell;
		this.breakEven = breakEven;

		Range range = range(buy, sell, instaBuy, instaSell, breakEven);
		this.lo = range.lo;
		this.hi = range.hi;
		setToolTipText(PanelTheme.tooltip(help()));
		repaint();
	}

	/** The price axis the rail draws: every known price, padded on both sides. */
	static final class Range
	{
		final double lo;
		final double hi;

		private Range(double lo, double hi)
		{
			this.lo = lo;
			this.hi = hi;
		}
	}

	/**
	 * The axis spans the buy, the sell, and each non-null mark. A mark the
	 * rail does not draw must not widen it: a far-off break-even would
	 * squash the bar into a sliver.
	 */
	static Range range(int buy, int sell, @Nullable Integer instaBuy, @Nullable Integer instaSell, @Nullable Long breakEven)
	{
		double min = Math.min(buy, sell);
		double max = Math.max(buy, sell);
		for (Number known : new Number[]{instaBuy, instaSell, breakEven})
		{
			if (known != null)
			{
				min = Math.min(min, known.doubleValue());
				max = Math.max(max, known.doubleValue());
			}
		}
		// A flat domain (every known price identical) would divide by zero;
		// give it a nominal width so the bar still renders as a point.
		double pad = Math.max((max - min) * 0.12d, 1d);
		return new Range(min - pad, max + pad);
	}

	void clear()
	{
		hasData = false;
		setToolTipText(null);
		repaint();
	}

	/**
	 * Names every mark the rail is about to draw, and only those. A tooltip
	 * that mentions a gold line the operator cannot see is worse than no
	 * tooltip, so this is built from the same fields paintComponent reads.
	 */
	private String help()
	{
		StringBuilder help = new StringBuilder();
		help.append("The bar shows the gap you try to capture. ");
		help.append("You buy at the blue end. ");
		help.append("You sell at the orange end. ");
		if (instaSell != null || instaBuy != null)
		{
			help.append("A grey line marks a price the item trades at right now. ");
		}
		if (breakEven != null)
		{
			help.append("The gold line marks your break-even price. ");
			help.append("Sell above the gold line to make a profit. ");
		}
		return help.toString();
	}

	@Override
	protected void paintComponent(Graphics g)
	{
		if (!hasData)
		{
			return;
		}
		Graphics2D g2 = (Graphics2D) g.create();
		try
		{
			g2.setRenderingHint(RenderingHints.KEY_ANTIALIASING, RenderingHints.VALUE_ANTIALIAS_ON);

			int left = INSET;
			int right = Math.max(left + 1, getWidth() - INSET);
			int span = right - left;

			g2.setColor(PanelTheme.EDGE);
			g2.fillRect(left, TRACK_TOP + (TRACK_HEIGHT / 2) - 1, span, 2);

			paintTick(g2, x(instaSell, left, span), PanelTheme.DIM);
			paintTick(g2, x(instaBuy, left, span), PanelTheme.DIM);
			if (breakEven != null)
			{
				paintTick(g2, x((int) (long) breakEven, left, span), PanelTheme.EVEN);
			}

			int buyX = x(buy, left, span);
			int sellX = x(sell, left, span);
			int barLeft = Math.min(buyX, sellX);
			int barWidth = Math.max(2, Math.abs(sellX - buyX));
			boolean buyIsLeft = buyX <= sellX;
			g2.setPaint(new GradientPaint(
				barLeft, 0, buyIsLeft ? PanelTheme.BID : PanelTheme.ASK,
				barLeft + barWidth, 0, buyIsLeft ? PanelTheme.ASK : PanelTheme.BID));
			g2.fillRoundRect(barLeft, TRACK_TOP, barWidth, TRACK_HEIGHT, 4, 4);

			paintHandle(g2, buyX, PanelTheme.BID);
			paintHandle(g2, sellX, PanelTheme.ASK);

			g2.setFont(PanelTheme.SMALL);
			FontMetrics fm = g2.getFontMetrics();
			String buyText = PanelTheme.exact(buy);
			String sellText = PanelTheme.exact(sell);
			g2.setColor(PanelTheme.BID);
			g2.drawString(buyText, clampLabel(buyX - (fm.stringWidth(buyText) / 2), fm.stringWidth(buyText)), LABEL_BASELINE);
			g2.setColor(PanelTheme.ASK);
			g2.drawString(sellText, clampLabel(sellX - (fm.stringWidth(sellText) / 2), fm.stringWidth(sellText)), LABEL_BASELINE);

			paintLegend(g2, fm, left);
		}
		finally
		{
			g2.dispose();
		}
	}

	/**
	 * Names the two marks that are not self-evident. The blue and orange ends
	 * already carry their own price labels, so they get no legend entry; the
	 * grey and gold lines are the ones that need a word.
	 */
	private void paintLegend(Graphics2D g2, FontMetrics fm, int left)
	{
		int x = left;
		if (instaSell != null || instaBuy != null)
		{
			x = paintLegendItem(g2, fm, x, PanelTheme.DIM, "wiki now");
		}
		if (breakEven != null)
		{
			paintLegendItem(g2, fm, x, PanelTheme.EVEN, "break-even");
		}
	}

	/** @return the x the next legend item starts at. */
	private static int paintLegendItem(Graphics2D g2, FontMetrics fm, int x, java.awt.Color color, String text)
	{
		g2.setColor(color);
		g2.fillRect(x, LEGEND_SWATCH_TOP, 2, LEGEND_SWATCH_HEIGHT);
		g2.setColor(PanelTheme.DIM);
		g2.drawString(text, x + 5, LEGEND_BASELINE);
		return x + 5 + fm.stringWidth(text) + LEGEND_GAP;
	}

	private void paintTick(Graphics2D g2, @Nullable Integer atX, java.awt.Color color)
	{
		if (atX == null)
		{
			return;
		}
		g2.setColor(color);
		g2.fillRect(atX, TICK_TOP, 1, TICK_BOTTOM - TICK_TOP);
	}

	private static void paintHandle(Graphics2D g2, int atX, java.awt.Color color)
	{
		g2.setColor(color);
		g2.fillRect(atX - 1, TICK_TOP, 3, TICK_BOTTOM - TICK_TOP);
		g2.setColor(PanelTheme.CARD);
		g2.fillRect(atX, TICK_TOP + 2, 1, TICK_BOTTOM - TICK_TOP - 4);
	}

	/** Keeps a centred label from spilling past either end of the component. */
	private int clampLabel(int x, int width)
	{
		return Math.max(0, Math.min(x, getWidth() - width));
	}

	private int x(int price, int left, int span)
	{
		double t = (price - lo) / (hi - lo);
		return left + (int) Math.round(Math.max(0d, Math.min(1d, t)) * span);
	}

	@Nullable
	private Integer x(@Nullable Integer price, int left, int span)
	{
		return price == null ? null : x((int) price, left, span);
	}
}
