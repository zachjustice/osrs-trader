package com.qualityflippingalgorithm.ui;

import java.awt.BorderLayout;
import java.awt.Component;
import java.awt.FontMetrics;
import javax.annotation.Nullable;
import javax.swing.BoxLayout;
import javax.swing.JLabel;
import javax.swing.JPanel;
import net.runelite.client.game.ItemManager;
import net.runelite.client.util.AsyncBufferedImage;

/** Keep distinguishing suffixes visible alongside the optional item sprite. */
final class ItemTitle extends JPanel
{
	static final int NO_ITEM = -1;
	private static final int GAP = 6;
	private int itemId = NO_ITEM;
	private final JLabel sprite = new JLabel();
	private final JPanel lines = new JPanel();
	private String name = "";

	ItemTitle()
	{
		super(new BorderLayout(GAP, 0));
		setOpaque(false);
		sprite.setVisible(false);
		add(sprite, BorderLayout.WEST);
		lines.setLayout(new BoxLayout(lines, BoxLayout.Y_AXIS));
		lines.setOpaque(false);
		add(lines, BorderLayout.CENTER);
	}

	int itemId()
	{
		return itemId;
	}

	void clear()
	{
		itemId = NO_ITEM;
		setTitle("", null);
	}

	void setItem(int id, @Nullable String label, @Nullable ItemManager manager)
	{
		String title = label == null || label.isBlank() ? "Item #" + id : label;
		if (itemId != id || !name.equals(title))
		{
			itemId = id;
			setTitle(title, manager == null ? null : manager.getImage(id));
		}
	}

	void setTitle(String title, @Nullable AsyncBufferedImage image)
	{
		name = title;
		getAccessibleContext().setAccessibleName(title);
		lines.removeAll();
		sprite.setIcon(null);
		sprite.setVisible(image != null);
		int width = PanelTheme.CONTENT_WIDTH;
		if (image != null)
		{
			image.addTo(sprite);
			width -= image.getWidth() + GAP;
		}
		FontMetrics metrics = getFontMetrics(PanelTheme.HERO);
		String line = "";
		for (String word : title.split(" "))
		{
			String next = line.isEmpty() ? word : line + " " + word;
			if (!line.isEmpty() && metrics.stringWidth(next) > width)
			{
				addLine(line);
				next = word;
			}
			line = next;
		}
		if (!line.isEmpty())
		{
			addLine(line);
		}
		describe("");
		revalidate();
		repaint();
	}

	private void addLine(String text)
	{
		JLabel line = new JLabel();
		line.putClientProperty("html.disable", Boolean.TRUE);
		line.setText(text);
		line.setFont(PanelTheme.HERO);
		line.setForeground(PanelTheme.TEXT);
		lines.add(line);
	}

	void describe(String help)
	{
		String tooltip = name.isEmpty() ? null : PanelTheme.tooltip(PanelTheme.escape(name) + "." + help);
		setToolTipText(tooltip);
		sprite.setToolTipText(tooltip);
		for (Component line : lines.getComponents())
		{
			((JLabel) line).setToolTipText(tooltip);
		}
	}
}
