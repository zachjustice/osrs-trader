package com.qualityflippingalgorithm.ui;

import java.awt.BorderLayout;
import javax.annotation.Nullable;
import javax.swing.JLabel;
import javax.swing.JPanel;

/** Realized totals of the current filter. */
final class StatsCard extends JPanel
{
	private final StatRow profit = new StatRow("Realized profit",
		"This is the gold you made or lost after tax. Only matched sales in this period count.", PanelTheme.AMOUNT);
	private final StatRow matched = new StatRow("Matched flips",
		"The server matches each sale to the oldest buys first. Each match counts once. "
			+ "A sale without a matching buy does not count.", PanelTheme.VALUE_BOLD);
	private final StatRow roi = new StatRow("ROI",
		"This is your return on investment. Divide the realized profit by the cost of the matched buys. "
			+ "You need a buy cost above zero to calculate this value.", PanelTheme.VALUE_BOLD);
	private final JLabel note = new JLabel();

	StatsCard()
	{
		super(new BorderLayout());
		setBackground(PanelTheme.CARD);

		JPanel summary = new JPanel(new BorderLayout());
		summary.setOpaque(false);
		summary.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 10, PanelTheme.GUTTER_PX));
		profit.setBorder(PanelTheme.pad(10, 0, 10, 0));
		summary.add(profit, BorderLayout.NORTH);
		summary.add(matched, BorderLayout.CENTER);
		summary.add(roi, BorderLayout.SOUTH);
		add(summary, BorderLayout.CENTER);
		note.setFont(PanelTheme.BODY);
		note.setForeground(PanelTheme.DIM);
		note.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 10, PanelTheme.GUTTER_PX));
		add(note, BorderLayout.SOUTH);
		setStatsPending();
	}

	void setStatsPending()
	{
		clearFigures("Reading your flip log.");
	}

	void setStatsUnavailable()
	{
		clearFigures("Flip log unavailable.");
	}

	private void clearFigures(String reason)
	{
		profit.setPending();
		matched.setPending();
		roi.setPending();
		setNote(reason);
	}

	void showStats(@Nullable StatsView view)
	{
		if (view == null)
		{
			setStatsPending();
			return;
		}
		if (view.isEmpty())
		{
			profit.set("—", PanelTheme.DIM);
			matched.set("0", PanelTheme.DIM);
			roi.set("—", PanelTheme.DIM);
			setNote("No flip finished in this range.");
			return;
		}

		profit.set(PanelTheme.signedGp(view.profit), PanelTheme.signColor(view.profit));
		matched.set(PanelTheme.exact(view.flips));
		Double rate = view.roi();
		roi.setPercent(rate);
		setNote(rate == null ? "No buy cost to calculate ROI." : null);
	}

	private void setNote(@Nullable String text)
	{
		note.setText(text);
		note.setToolTipText(text == null ? null : PanelTheme.tooltip(text));
		note.setVisible(text != null);
	}
}
