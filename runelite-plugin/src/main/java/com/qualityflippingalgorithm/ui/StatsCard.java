package com.qualityflippingalgorithm.ui;

import java.awt.BorderLayout;
import java.awt.Cursor;
import java.awt.GridBagConstraints;
import java.awt.GridBagLayout;
import java.util.EnumMap;
import java.util.List;
import java.util.Map;
import java.util.function.Consumer;
import javax.annotation.Nullable;
import javax.swing.ButtonGroup;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.JToggleButton;
import javax.swing.plaf.basic.BasicButtonUI;

/**
 * The Stats tab renders one slice of the current Character's ledger. Only a
 * click reports a new period. Restoring a preference or redrawing the results
 * selects the matching control without sending another action.
 */
final class StatsCard extends JPanel
{
	private final Map<StatsWindow, JToggleButton> periods = new EnumMap<>(StatsWindow.class);
	private final StatRow profit = new StatRow("Realized profit",
		"This is the gold you made or lost after tax. Only matched sales in this period count.", PanelTheme.AMOUNT);
	private final StatRow matched = new StatRow("Matched flips",
		"The server matches each sale to the oldest buys first. Each match counts once. "
			+ "A sale without a matching buy does not count.", PanelTheme.VALUE_BOLD);
	private final StatRow roi = new StatRow("ROI",
		"This is your return on investment. Divide the realized profit by the cost of the matched buys. "
			+ "You need a buy cost above zero to calculate this value.", PanelTheme.VALUE_BOLD);
	private final JLabel note = new JLabel();

	StatsCard(Consumer<StatsWindow> onWindowChanged)
	{
		super(new BorderLayout());
		setBackground(PanelTheme.CARD);
		add(periodPicker(onWindowChanged), BorderLayout.NORTH);
		setStatsRange(StatsWindow.SESSION);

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

	void setStatsRange(StatsWindow window)
	{
		periods.get(window).setSelected(true);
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

	void showStats(StatsWindow window, @Nullable StatsView view)
	{
		setStatsRange(window);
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
		if (rate == null)
		{
			roi.set("—", PanelTheme.DIM);
			setNote("No buy cost to calculate ROI.");
		}
		else
		{
			roi.set(PanelTheme.percent(rate), PanelTheme.signColor(rate));
			setNote(null);
		}
	}

	private void setNote(@Nullable String text)
	{
		note.setText(text);
		note.setToolTipText(text == null ? null : PanelTheme.tooltip(text));
		note.setVisible(text != null);
	}

	private JPanel periodPicker(Consumer<StatsWindow> onWindowChanged)
	{
		JPanel picker = new JPanel(new GridBagLayout());
		picker.setBackground(PanelTheme.RAISED);
		GridBagConstraints cell = new GridBagConstraints();
		cell.fill = GridBagConstraints.HORIZONTAL;
		cell.weightx = 1;
		ButtonGroup group = new ButtonGroup();
		for (StatsWindow window : List.of(StatsWindow.SESSION, StatsWindow.H1, StatsWindow.H12,
			StatsWindow.H24, StatsWindow.W1, StatsWindow.ALL))
		{
			JToggleButton button = new JToggleButton(window.label());
			periods.put(window, button);
			button.setUI(new BasicButtonUI());
			button.setBorder(PanelTheme.pad(7, 0, 7, 0));
			button.setFont(PanelTheme.CONTROL);
			button.setCursor(Cursor.getPredefinedCursor(Cursor.HAND_CURSOR));
			button.setToolTipText(PanelTheme.tooltip(window.help()));
			button.setForeground(PanelTheme.TEXT);
			button.setBackground(PanelTheme.RAISED);
			button.setOpaque(true);
			button.setRolloverEnabled(true);
			button.getModel().addChangeListener(e -> {
				boolean selected = button.isSelected();
				button.setForeground(selected ? PanelTheme.INK : PanelTheme.TEXT);
				button.setBackground(selected ? PanelTheme.GOLD
					: button.getModel().isRollover() ? PanelTheme.EDGE : PanelTheme.RAISED);
			});
			button.addActionListener(e -> onWindowChanged.accept(window));
			group.add(button);
			picker.add(button, cell);
		}
		return picker;
	}
}
