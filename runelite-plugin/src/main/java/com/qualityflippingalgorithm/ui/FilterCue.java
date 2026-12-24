package com.qualityflippingalgorithm.ui;

import java.awt.Color;
import javax.swing.BorderFactory;
import javax.swing.JTextField;
import javax.swing.Timer;

/** EDT-only. An exact jump calls attention to the filter without taking keyboard focus. */
final class FilterCue
{
	private final JTextField field;
	private final Timer timer = new Timer(40, event -> advance(System.nanoTime()));
	private long start;

	FilterCue(JTextField field)
	{
		this.field = field;
	}

	void start(long now)
	{
		start = now;
		timer.restart();
		advance(now);
	}

	void cancel()
	{
		timer.stop();
		paint(0);
	}

	void advance(long now)
	{
		if (!timer.isRunning())
		{
			return;
		}
		double elapsed = (now - start) / 1_000_000.0;
		if (elapsed >= 1800)
		{
			cancel();
			return;
		}
		paint(Math.min(1, (1800 - elapsed) / 1500));
	}

	private void paint(double strength)
	{
		field.setBackground(tint(PanelTheme.CARD, strength * 0.27));
		field.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(tint(PanelTheme.EDGE, strength)), PanelTheme.pad(4, 5, 4, 5)));
	}

	private static Color tint(Color base, double t)
	{
		Color gold = PanelTheme.GOLD;
		return new Color((int) Math.round(base.getRed() * (1 - t) + gold.getRed() * t),
			(int) Math.round(base.getGreen() * (1 - t) + gold.getGreen() * t),
			(int) Math.round(base.getBlue() * (1 - t) + gold.getBlue() * t));
	}
}
