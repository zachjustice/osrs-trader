package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.ShortlistItem;
import java.awt.BorderLayout;
import java.awt.Color;
import java.awt.Component;
import java.awt.Dimension;
import java.util.List;
import java.util.function.Consumer;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.Box;
import javax.swing.BoxLayout;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import net.runelite.client.game.ItemManager;

/** Each button previews one possible buy. Never add costs or profits across the list. */
final class Alternatives extends JPanel
{
	Alternatives(List<ShortlistItem> items, int selected, @Nullable ItemManager manager,
		Consumer<ShortlistItem> open)
	{
		setLayout(new BoxLayout(this, BoxLayout.Y_AXIS));
		setOpaque(false);
		JLabel heading = new JLabel("Compare one buy at a time");
		heading.setFont(PanelTheme.CONTROL);
		heading.setForeground(PanelTheme.DIM);
		heading.setToolTipText(PanelTheme.tooltip("Each buy can use all your available gold. Select one to see its quote."));
		heading.setBorder(PanelTheme.pad(3, PanelTheme.GUTTER_PX, 6, 0));
		add(heading);
		for (ShortlistItem item : items)
		{
			add(option(item, selected == item.getItemId(), manager, open));
			add(Box.createVerticalStrut(5));
		}
	}

	private static JButton option(ShortlistItem item, boolean selected, @Nullable ItemManager manager,
		Consumer<ShortlistItem> open)
	{
		JButton button = PanelTheme.button("", "Show the quote for " + PanelTheme.escape(item.getName()) + ". Prices are in gold per item. Estimated net includes sale tax.");
		button.getAccessibleContext().setAccessibleName(item.getName());
		button.setAlignmentX(Component.LEFT_ALIGNMENT);
		button.setLayout(new BorderLayout());
		button.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(selected ? PanelTheme.GOLD : PanelTheme.EDGE),
			PanelTheme.pad(5, PanelTheme.GUTTER_PX, 5, PanelTheme.GUTTER_PX)));
		button.addActionListener(e -> open.accept(item));
		// Let the button receive clicks even over labels with tooltip listeners.
		JPanel rows = new JPanel()
		{
			@Override public boolean contains(int x, int y) { return false; }
		};
		rows.setLayout(new BoxLayout(rows, BoxLayout.Y_AXIS));
		rows.setOpaque(false);
		ItemTitle title = new ItemTitle();
		title.setAlignmentX(Component.LEFT_ALIGNMENT);
		title.setItem(item.getItemId(), item.getName(), manager);
		rows.add(title);
		StatRow net = metric("Est. net", "This is the estimated profit after sale tax.");
		net.setEstimate(item.getEProfit());
		rows.add(net);
		rows.add(pair("Buy", PanelTheme.exact(item.getBuy()), PanelTheme.BID, "Sell",
			PanelTheme.exact(item.getSell()), PanelTheme.ASK, "Prices are in gold per item."));
		rows.add(pair("Qty", PanelTheme.exact(item.getQty()), PanelTheme.TEXT, "Time",
			duration(item.getSlotHours()), PanelTheme.DIM, "This is the order size and estimated time in a slot."));
		StatRow cost = metric("Cost", "This is the gold to buy the entire order.");
		cost.setAmount((long) item.getBuy() * item.getQty(), PanelTheme.GOLD);
		rows.add(cost);
		button.add(rows);
		button.setMaximumSize(new Dimension(Integer.MAX_VALUE, button.getPreferredSize().height));
		return button;
	}

	static String duration(double hours)
	{
		long minutes = Math.round(hours * 60);
		if (minutes < 1)
		{
			return "<1m";
		}
		return minutes < 60 ? minutes + "m" : minutes / 60 + "h" + (minutes % 60 == 0 ? "" : " " + minutes % 60 + "m");
	}

	private static StatRow metric(String name, String help)
	{
		StatRow row = StatRow.of(name, help);
		row.setBorder(null);
		return row;
	}

	private static JPanel pair(String first, String a, Color left, String second, String b, Color right, String help)
	{
		StatRow one = metric(first, help);
		StatRow two = metric(second, help);
		one.set(a, left);
		two.set(b, right);
		JPanel line = new JPanel();
		line.setAlignmentX(Component.LEFT_ALIGNMENT);
		line.setOpaque(false);
		boolean stack = one.getPreferredSize().width + two.getPreferredSize().width + 14 > PanelTheme.CONTENT_WIDTH;
		line.setLayout(new BoxLayout(line, stack ? BoxLayout.Y_AXIS : BoxLayout.X_AXIS));
		line.add(one);
		if (!stack)
		{
			line.add(Box.createHorizontalStrut(14));
		}
		line.add(two);
		return line;
	}
}
