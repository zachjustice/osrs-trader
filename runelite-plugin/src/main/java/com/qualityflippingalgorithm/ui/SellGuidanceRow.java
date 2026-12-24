package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.SellGuidance;
import java.awt.BorderLayout;
import java.awt.Component;
import java.util.function.BiConsumer;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.BoxLayout;
import javax.swing.JLabel;
import javax.swing.JPanel;
import net.runelite.client.game.ItemManager;

/** A counted buy can have both units ready to sell and a buy offer still filling. */
final class SellGuidanceRow extends JPanel
{
	SellGuidanceRow(SellGuidance item, @Nullable ItemManager manager, boolean unverified,
		BiConsumer<Integer, String> history)
	{
		super(new BorderLayout(0, 3));
		setOpaque(false);
		setAlignmentX(Component.LEFT_ALIGNMENT);
		setBorder(BorderFactory.createCompoundBorder(PanelTheme.pad(9, 0, 0, 0),
			BorderFactory.createMatteBorder(1, 0, 0, 0, PanelTheme.EDGE)));

		ItemTitle title = new ItemTitle();
		title.setItem(item.itemId(), item.name(), manager);
		title.setBorder(PanelTheme.pad(7, 0, 0, 0));
		title.describe(" " + AccessGuide.COUNTED_BUY_HELP);
		add(title, BorderLayout.NORTH);

		JPanel figures = new JPanel();
		figures.setLayout(new BoxLayout(figures, BoxLayout.Y_AXIS));
		figures.setOpaque(false);
		if (unverified)
		{
			JLabel warning = new JLabel("Price update failed.");
			warning.setFont(PanelTheme.BODY);
			warning.setForeground(PanelTheme.EVEN);
			warning.setAlignmentX(Component.LEFT_ALIGNMENT);
			warning.setToolTipText(PanelTheme.tooltip("Check these figures before you sell. They may be old."));
			figures.add(warning);
		}
		if (item.units() > 0)
		{
			StatRow units = new StatRow("Units to sell", "These units are not in an open sell offer.", PanelTheme.HERO);
			units.set(PanelTheme.exact(item.units()));
			figures.add(units);
		}
		if (item.units() > 0 || item.sell() != null)
		{
			Integer sell = item.sell();
			String help = sell == null ? "The server has no sell price for this item."
				: "This is the suggested sell price for one unit.";
			StatRow price = new StatRow("Sell each", help, PanelTheme.HERO);
			price.setAmount(sell, PanelTheme.ASK);
			figures.add(price);
		}
		figures.add(HistoryLink.button(item.itemId(), item.name(), history));
		add(figures, BorderLayout.CENTER);

		if (item.activeBuyOffers() > 0)
		{
			String action = item.units() > 0 ? "Sell more" : "Sell";
			JLabel waiting = new JLabel(action + (item.activeBuyOffers() == 1 ? " when the buy fills."
				: " as the " + PanelTheme.exact(item.activeBuyOffers()) + " buys fill."));
			waiting.setFont(PanelTheme.BODY);
			waiting.setForeground(PanelTheme.DIM);
			waiting.setToolTipText(PanelTheme.tooltip("Wait for the open buy offers to fill before you sell those units."));
			add(waiting, BorderLayout.SOUTH);
		}
	}
}
