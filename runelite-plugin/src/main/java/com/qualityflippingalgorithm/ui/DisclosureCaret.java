package com.qualityflippingalgorithm.ui;

import java.awt.Component;
import java.awt.Graphics;
import javax.swing.Icon;
import javax.swing.JToggleButton;

/** The game font has no triangle glyph. Keep the icon visible if the name is elided. */
final class DisclosureCaret implements Icon
{
	@Override public int getIconWidth() { return 8; }
	@Override public int getIconHeight() { return 5; }

	@Override
	public void paintIcon(Component c, Graphics g, int x, int y)
	{
		boolean expanded = ((JToggleButton) c).isSelected();
		int top = expanded ? y + 4 : y;
		int bottom = expanded ? y : y + 4;
		g.setColor(c.getForeground());
		g.fillPolygon(new int[] {x, x + 8, x + 4}, new int[] {top, top, bottom}, 3);
	}
}
