package com.qualityflippingalgorithm.ui;

import java.util.function.BiConsumer;
import javax.swing.JButton;

/** Every Trade source supplies its own identity, independent of the selected buy. */
final class HistoryLink
{
	private HistoryLink()
	{
	}

	static JButton button(int id, String name, BiConsumer<Integer, String> navigate)
	{
		JButton link = PanelTheme.button("Item history", "Show your trades for this exact item.");
		link.setFocusable(false);
		link.setBorder(PanelTheme.pad(5, 6, 5, 6));
		link.addActionListener(event -> navigate.accept(id, name == null || name.isBlank() ? "Item" : name));
		return link;
	}
}
