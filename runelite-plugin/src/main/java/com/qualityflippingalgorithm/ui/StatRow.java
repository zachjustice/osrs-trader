package com.qualityflippingalgorithm.ui;

import java.awt.BorderLayout;
import java.awt.Color;
import java.awt.Component;
import java.awt.Dimension;
import java.awt.Font;
import javax.annotation.Nullable;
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
	private final JLabel name;
	private final JLabel value;
	private final Font valueFont;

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

		this.valueFont = valueFont;
		setBorder(PanelTheme.pad(3, 0, 3, 0));
		name = new JLabel(label);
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
		add(value, BorderLayout.CENTER);
	}

	static StatRow of(String label, String help)
	{
		return new StatRow(label, help, PanelTheme.VALUE);
	}

	/** A native prompt draws attention to exactly one value without changing its side colour. */
	void emphasize(boolean active)
	{
		setOpaque(active);
		setBackground(PanelTheme.EDGE);
		name.setForeground(active ? PanelTheme.GOLD : PanelTheme.DIM);
		name.setFont(active ? PanelTheme.CONTROL : PanelTheme.LABEL);
		value.setFont(active ? PanelTheme.VALUE_BOLD : valueFont);
	}

	void set(String text, Color color)
	{
		value.setText(text);
		value.setForeground(color);
		value.setFont(valueFont);
		// Never ellipsize an amount or let a large order cover its label.
		if (value.getPreferredSize().width > PanelTheme.CONTENT_WIDTH)
		{
			value.setFont(PanelTheme.VALUE);
		}
		boolean stack = name.getPreferredSize().width + 4 + value.getPreferredSize().width > PanelTheme.CONTENT_WIDTH;
		String placement = stack ? BorderLayout.NORTH : BorderLayout.WEST;
		if (!placement.equals(((BorderLayout) getLayout()).getConstraints(name)))
		{
			add(name, placement);
		}
	}

	void set(String text)
	{
		set(text, PanelTheme.TEXT);
	}

	void setAmount(@Nullable Number price, Color known)
	{
		setExact(price, known, " gp");
	}

	void setNumber(@Nullable Number number, Color known)
	{
		setExact(number, known, "");
	}

	private void setExact(@Nullable Number value, Color known, String unit)
	{
		set(value == null ? "—" : PanelTheme.exact(value.longValue()) + unit, value == null ? PanelTheme.DIM : known);
	}

	void setPercent(@Nullable Double ratio)
	{
		set(ratio == null ? "—" : PanelTheme.percent(ratio), ratio == null ? PanelTheme.DIM : PanelTheme.signColor(ratio));
	}

	void setEstimate(@Nullable Double value)
	{
		if (value == null)
		{
			set("—", PanelTheme.DIM);
			return;
		}
		set(PanelTheme.estimatedGp(value), PanelTheme.signColor(value));
	}

	/** A long name may elide on screen. Keep its full, literal text available on hover. */
	void setIdentity(String text)
	{
		value.putClientProperty("html.disable", Boolean.TRUE);
		value.setText(text);
		value.setToolTipText(PanelTheme.tooltip(PanelTheme.escape(text)));
	}

	/** The first response is still pending. */
	void setPending()
	{
		set("—", PanelTheme.DIM);
	}

	@Override
	public Dimension getMaximumSize()
	{
		return new Dimension(Integer.MAX_VALUE, getPreferredSize().height);
	}
}
