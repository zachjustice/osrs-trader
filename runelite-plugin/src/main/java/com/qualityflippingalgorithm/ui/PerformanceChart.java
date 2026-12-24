package com.qualityflippingalgorithm.ui;

import java.awt.Dimension;
import java.awt.Graphics;
import java.awt.event.MouseAdapter;
import java.awt.event.MouseEvent;
import java.time.Instant;
import java.time.ZoneId;
import java.time.format.DateTimeFormatter;
import java.util.List;
import java.util.Locale;
import javax.swing.JPanel;

/** Dated intervals with a shared zero line. Hovering reads the exact unscaled amount. */
final class PerformanceChart extends JPanel
{
	private static final int LEFT = 14;
	private static final int TOP = 8;
	private static final int HEIGHT = 72;
	private List<PerformanceSeries.Interval> intervals = List.of();
	private boolean volume;
	private int inspected = -1;

	PerformanceChart()
	{
		setBackground(PanelTheme.CARD);
		setPreferredSize(new Dimension(0, HEIGHT + 32));
		setFont(PanelTheme.BODY);
		setToolTipText(PanelTheme.tooltip("Move over an interval to see its exact value."));
		MouseAdapter mouse = new MouseAdapter()
		{
			@Override public void mouseMoved(MouseEvent event)
			{
				inspected = indexAt(event.getX());
				repaint();
			}

			@Override public void mouseExited(MouseEvent event)
			{
				inspected = -1;
				repaint();
			}
		};
		addMouseMotionListener(mouse);
		addMouseListener(mouse);
	}

	void display(List<PerformanceSeries.Interval> data)
	{
		intervals = data;
		inspected = -1;
		repaint();
	}

	void showVolume(boolean next)
	{
		volume = next;
		repaint();
	}

	private int indexAt(int x)
	{
		if (x < LEFT || x >= getWidth() || intervals.isEmpty())
		{
			return -1;
		}
		return ((x - LEFT + 1) * intervals.size() - 1) / (getWidth() - LEFT);
	}

	@Override
	public String getToolTipText(MouseEvent event)
	{
		int index = indexAt(event.getX());
		if (index < 0)
		{
			return super.getToolTipText(event);
		}
		PerformanceSeries.Interval interval = intervals.get(index);
		String amount = volume ? PanelTheme.exact(interval.units) + " units" : PanelTheme.signedGp(interval.net);
		return PanelTheme.tooltip("From " + HistoryCard.date(interval.from) + ". Through "
			+ HistoryCard.date(interval.through) + ". " + amount);
	}

	private long value(PerformanceSeries.Interval interval)
	{
		return volume ? interval.units : interval.net;
	}

	@Override
	protected void paintComponent(Graphics g)
	{
		super.paintComponent(g);
		if (intervals.isEmpty() || getWidth() <= LEFT)
		{
			return;
		}
		long high = 0;
		long low = 0;
		for (PerformanceSeries.Interval interval : intervals)
		{
			high = Math.max(high, value(interval));
			low = Math.min(low, value(interval));
		}
		double scale = HEIGHT / Math.max(1, (double) high - low);
		int zero = TOP + (int) Math.round(high * scale);
		int width = getWidth() - LEFT;
		int count = intervals.size();
		for (int i = 0; i < count; i++)
		{
			int x = LEFT + i * width / count;
			int span = (i + 1) * width / count - i * width / count;
			if (i == inspected)
			{
				g.setColor(PanelTheme.EDGE);
				g.fillRect(x, TOP, span, HEIGHT);
			}
			long number = value(intervals.get(i));
			if (number != 0)
			{
				int h = Math.max(2, (int) Math.round(Math.abs(number * scale)));
				g.setColor(volume ? PanelTheme.BID : PanelTheme.signColor(number));
				g.fillRect(x + 2, number > 0 ? zero - h : zero, Math.max(1, span - 4), h);
			}
		}
		g.setColor(PanelTheme.DIM);
		g.drawLine(LEFT, zero, getWidth() - 1, zero);
		g.drawString("0", 0, zero + 4);
		long start = intervals.get(0).from;
		long end = intervals.get(count - 1).through;
		DateTimeFormatter format = DateTimeFormatter.ofPattern(
			end - start < 86_400_000L ? "d MMM HH:mm" : "d MMM uuuu", Locale.ENGLISH)
			.withZone(ZoneId.systemDefault());
		String right = format.format(Instant.ofEpochMilli(end));
		g.drawString(format.format(Instant.ofEpochMilli(start)), 0, HEIGHT + 27);
		g.drawString(right, getWidth() - g.getFontMetrics().stringWidth(right), HEIGHT + 27);
	}
}
