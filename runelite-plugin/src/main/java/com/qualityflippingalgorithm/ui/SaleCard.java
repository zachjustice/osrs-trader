package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.GeContext.Prompt;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.highlight.BreakEven;
import java.awt.Component;
import java.util.Locale;
import java.util.function.BiConsumer;
import javax.annotation.Nullable;
import javax.swing.BoxLayout;
import javax.swing.JLabel;
import javax.swing.JPanel;
import net.runelite.client.game.ItemManager;

/** A sale uses only evidence of purchases still held, never a proposed buy. */
final class SaleCard extends JPanel
{
	SaleCard(int id, @Nullable String name, @Nullable Integer sell, @Nullable Holding holding,
		@Nullable TaxConfig tax, Prompt prompt, @Nullable ItemManager manager, @Nullable Integer available,
		BiConsumer<Integer, String> history)
	{
		setLayout(new BoxLayout(this, BoxLayout.Y_AXIS));
		setBackground(PanelTheme.CARD);
		setBorder(PanelTheme.card());
		setAlignmentX(Component.LEFT_ALIGNMENT);
		JLabel heading = new JLabel("Sell offer");
		heading.setFont(PanelTheme.CONTROL);
		heading.setForeground(PanelTheme.ASK);
		heading.setToolTipText(PanelTheme.tooltip("Check the sale before you confirm it in the game."));
		add(heading);
		ItemTitle title = new ItemTitle();
		title.setAlignmentX(Component.LEFT_ALIGNMENT);
		title.setItem(id, name, manager);
		title.setBorder(PanelTheme.pad(6, 0, 6, 0));
		add(title);

		Long fee = tax == null || sell == null ? null : BreakEven.taxPerUnit(sell, id, tax);
		Long cost = holding == null ? null : holding.cost;
		StatRow net = new StatRow("Projected net", "This is the gain or loss if you sell all remaining units at this price. "
			+ "It does not include previous sales.", PanelTheme.AMOUNT);
		if (cost != null && fee != null && (available == null || available >= holding.remaining))
		{
			long projected = (sell - fee) * holding.remaining - cost;
			net.set(PanelTheme.signedGp(projected), PanelTheme.signColor(projected));
		}
		add(net);
		StatRow price = line("Sell each", "This is the proposed sale price for one unit.");
		price.setAmount(sell, PanelTheme.ASK);
		price.emphasize(sell != null && prompt == Prompt.PRICE);
		StatRow units = line("Remaining", "These units from recorded purchases have no sale yet.");
		units.setNumber(holding == null ? null : holding.remaining, PanelTheme.TEXT);
		if (available != null && available > 0 && holding != null && available < holding.remaining)
		{
			StatRow quantity = line("Sell quantity", "Only these units remain available under your sale guidance.");
			quantity.setNumber(available, PanelTheme.TEXT);
			quantity.emphasize(prompt == Prompt.QUANTITY);
		}
		else
		{
			units.emphasize(holding != null && holding.remaining > 0 && prompt == Prompt.QUANTITY);
		}
		line("Tax each", "This is the tax on one unit at the proposed price.").setAmount(fee, PanelTheme.TEXT);
		line("Break-even", "Sell at this price or higher to recover the cost after tax.")
			.setAmount(holding == null ? null : holding.breakEven(id, tax), PanelTheme.GOLD);
		StatRow paid = line("Paid each", "This is the average cost of one remaining unit.");
		if (cost != null)
		{
			paid.set(cost % holding.remaining == 0 ? PanelTheme.exact(cost / holding.remaining) + " gp"
				: String.format(Locale.ENGLISH, "%,.2f gp", (double) cost / holding.remaining), PanelTheme.BID);
		}
		if (holding != null && holding.remaining > 0)
		{
			line("Bought", "These purchases still have units left to sell.").setNumber(holding.bought, PanelTheme.TEXT);
			line("Already sold", "These units from the same purchases have sold.")
				.setNumber(holding.bought - holding.remaining, PanelTheme.TEXT);
		}
		if (cost == null || sell == null || fee == null)
		{
			String reason = holding == null ? "Purchase history unavailable."
				: holding.remaining == 0 ? "No recorded units left to sell."
				: cost == null ? "Purchase cost unavailable."
				: sell == null ? "Sale price unavailable." : "Tax unavailable.";
			JLabel note = new JLabel(PanelTheme.wrapped(reason));
			note.setForeground(PanelTheme.EVEN);
			note.setFont(PanelTheme.BODY);
			note.setToolTipText(PanelTheme.tooltip(reason));
			add(note);
		}
		add(HistoryLink.button(id, name, history));
	}

	private StatRow line(String label, String help)
	{
		StatRow row = StatRow.of(label, help);
		add(row);
		return row;
	}
}
