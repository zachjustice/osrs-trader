package com.qualityflippingalgorithm.ui;

import java.awt.BorderLayout;
import java.util.List;
import java.util.function.BiConsumer;
import javax.swing.JButton;
import javax.swing.JToggleButton;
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

	private final JPanel analysis = new JPanel(new BorderLayout(0, 5));
	private final JPanel metrics = HistoryCard.column();
	private final JPanel contributions = HistoryCard.column();
	private final PerformanceChart chart = new PerformanceChart();
	private final JToggleButton profitMode = PanelTheme.toggle("P&L", "Show realized gains and losses.");
	private final JToggleButton volumeMode = PanelTheme.toggle("Units sold", "Show matched sales volume.");
	private final BiConsumer<Integer, String> open;

	StatsCard(BiConsumer<Integer, String> open, Runnable matchingTrades)
	{
		super(new BorderLayout());
		setBackground(PanelTheme.CARD);
		this.open = open;

		JPanel summary = new JPanel(new BorderLayout());
		summary.setOpaque(false);
		summary.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 10, PanelTheme.GUTTER_PX));
		profit.setBorder(PanelTheme.pad(10, 0, 10, 0));
		summary.add(profit, BorderLayout.NORTH);
		summary.add(matched, BorderLayout.CENTER);
		summary.add(roi, BorderLayout.SOUTH);
		add(summary, BorderLayout.NORTH);
		analysis.setOpaque(false);
		analysis.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 8, PanelTheme.GUTTER_PX));
		JPanel plot = new JPanel(new BorderLayout());
		plot.setOpaque(false);
		plot.add(PortfolioPage.choices(profitMode, volumeMode), BorderLayout.NORTH);
		profitMode.setSelected(true);
		profitMode.addActionListener(e -> chart.showVolume(false));
		volumeMode.addActionListener(e -> chart.showVolume(true));
		plot.add(chart, BorderLayout.CENTER);
		JButton matching = PanelTheme.button("Matching trades", "Open History with the same filters.");
		matching.addActionListener(e -> matchingTrades.run());
		plot.add(matching, BorderLayout.SOUTH);
		analysis.add(metrics, BorderLayout.NORTH);
		analysis.add(plot, BorderLayout.CENTER);
		analysis.add(contributions, BorderLayout.SOUTH);
		add(analysis, BorderLayout.CENTER);
		note.setFont(PanelTheme.BODY);
		note.setForeground(PanelTheme.DIM);
		note.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 10, PanelTheme.GUTTER_PX));
		add(note, BorderLayout.SOUTH);
		showStats(null);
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
		analysis.setVisible(false);
		metrics.removeAll();
		contributions.removeAll();
		chart.display(List.of());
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

	void reset()
	{
		profitMode.setSelected(true);
		chart.showVolume(false);
	}

	void display(HistoryResults selected, long start, long now, StatsWindow window)
	{
		showStats(selected.totals);
		if (selected.sales.isEmpty())
		{
			return;
		}
		PerformanceSeries series = new PerformanceSeries(selected.sales, start, now, window);
		metrics.add(HistoryCard.amount("Matched cost", "This is the cost of units sold.", selected.totals.buyCost));
		metrics.add(HistoryCard.amount("Tax", "This is the tax paid on matched sales.", series.tax));
		StatRow outcomes = StatRow.of("Wins / losses", "These are profitable and losing matches. Even trades count in neither.");
		outcomes.set(PanelTheme.exact(series.wins) + " / " + PanelTheme.exact(series.losses));
		metrics.add(outcomes);
		metrics.add(HistoryCard.number("Units sold", "Only units matched to purchases count.", series.units));
		chart.display(series.intervals);
		contributions(selected.items, 0);
		analysis.setVisible(true);
	}

	private void contributions(List<HistoryResults.Item> items, int from)
	{
		int end = Math.min(items.size(), from + 20);
		for (HistoryResults.Item item : items.subList(from, end))
		{
			JPanel row = HistoryCard.column();
			JButton button = PanelTheme.button(item.name, "Open matching trades for "
				+ PanelTheme.escape(item.name) + " (" + item.id + ").");
			button.putClientProperty("html.disable", Boolean.TRUE);
			button.setBorder(PanelTheme.pad(4, 0, 0, 0));
			button.setContentAreaFilled(false);
			button.setFont(PanelTheme.VALUE_BOLD);
			button.setForeground(PanelTheme.GOLD);
			button.addActionListener(e -> open.accept(item.id, item.name));
			row.add(button);
			row.add(HistoryCard.net(item.net));
			contributions.add(row);
		}
		if (end < items.size())
		{
			JButton more = PanelTheme.button("Show more", "Show more item totals.");
			more.addActionListener(e -> {
				contributions.remove(more);
				contributions(items, end);
				revalidate();
				repaint();
			});
			contributions.add(more);
		}
	}

	private void setNote(@Nullable String text)
	{
		note.setText(text);
		note.setToolTipText(text == null ? null : PanelTheme.tooltip(text));
		note.setVisible(text != null);
	}
}
