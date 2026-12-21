package com.qualityflippingalgorithm.ui;

import java.awt.BorderLayout;
import java.awt.Color;
import java.awt.Component;
import java.awt.Dimension;
import java.awt.Font;
import javax.swing.JLabel;
import javax.swing.JPanel;

/**
 * One label-and-value line: label left in the small sans face, value right
 * in the game's pixel face. Every figure in the Sidebar that is not the hero
 * line is one of these, so the right-hand column stays a single readable
 * strip of numbers down the whole panel.
 */
class StatRow extends JPanel
{
	private final JLabel value;

	/**
	 * @param help what this row means, in plain prose. It becomes the tooltip
	 *             on the label, on the value, and on the gap between them, so
	 *             a hover anywhere along the row explains the row.
	 */
	StatRow(String label, String help, Font valueFont)
	{
		super(new BorderLayout(4, 0));
		setOpaque(false);
		setAlignmentX(Component.LEFT_ALIGNMENT);

		JLabel name = new JLabel(label);
		name.setFont(PanelTheme.LABEL);
		name.setForeground(PanelTheme.DIM);

		value = new JLabel("—", JLabel.RIGHT);
		value.setFont(valueFont);
		value.setForeground(PanelTheme.TEXT);

		String tooltip = PanelTheme.tooltip(help);
		setToolTipText(tooltip);
		name.setToolTipText(tooltip);
		value.setToolTipText(tooltip);

		add(name, BorderLayout.WEST);
		add(value, BorderLayout.EAST);
	}

	static StatRow of(String label, String help)
	{
		return new StatRow(label, help, PanelTheme.VALUE);
	}

	void set(String text, Color color)
	{
		value.setText(text);
		value.setForeground(color);
	}

	void set(String text)
	{
		set(text, PanelTheme.TEXT);
	}

	/** Marks a row whose data source is not connected yet. */
	void setPending()
	{
		set("TBD", PanelTheme.TBD);
	}

	@Override
	public Dimension getMaximumSize()
	{
		return new Dimension(Integer.MAX_VALUE, getPreferredSize().height);
	}
}
