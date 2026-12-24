package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.FlipStats.Lot;
import com.qualityflippingalgorithm.api.HeldBuy;
import java.awt.Color;
import java.awt.Component;
import java.time.Instant;
import java.time.ZoneId;
import java.time.format.DateTimeFormatter;
import java.util.List;
import java.util.Locale;
import java.util.function.BiConsumer;
import javax.annotation.Nullable;
import javax.swing.Box;
import javax.swing.BoxLayout;
import javax.swing.JButton;
import javax.swing.JPanel;
import javax.swing.JToggleButton;
import net.runelite.client.game.ItemManager;

/** Render only the first page of the local results until the player asks for more. */
final class HistoryCard extends JPanel
{
	enum View { ITEMS, TRADES }

	private static final int PAGE_SIZE = 20;
	private static final DateTimeFormatter DATE = DateTimeFormatter.ofPattern("d MMM uuuu HH:mm", Locale.ENGLISH)
		.withZone(ZoneId.systemDefault());

	private final BiConsumer<Integer, String> open;
	@Nullable private final ItemManager manager;
	private int limit = PAGE_SIZE;
	@Nullable private Lot expanded;

	HistoryCard(BiConsumer<Integer, String> open, @Nullable ItemManager manager)
	{
		this.open = open;
		this.manager = manager;
		setOpaque(false);
		setLayout(new BoxLayout(this, BoxLayout.Y_AXIS));
	}

	void reset()
	{
		limit = PAGE_SIZE;
		expanded = null;
	}

	void display(HistoryResults results, View view, List<HeldBuy> held)
	{
		removeAll();
		if (view == View.ITEMS)
		{
			showItems(results.items);
		}
		else
		{
			for (Lot sale : results.sales.subList(0, Math.min(results.sales.size(), limit)))
			{
				add(trade(sale));
				add(Box.createVerticalStrut(5));
			}
		}
		int count = view == View.ITEMS ? results.items.size() : results.sales.size();
		for (HeldBuy buy : held.subList(0, Math.min(held.size(), limit)))
		{
			add(purchase(buy, view));
			add(Box.createVerticalStrut(5));
		}
		if (count > limit || held.size() > limit)
		{
			JButton more = PanelTheme.button("Show more", "Show the next results.");
			more.addActionListener(e -> {
				limit += PAGE_SIZE;
				display(results, view, held);
			});
			add(more);
		}
		revalidate();
		repaint();
	}

	/** Keep purchases separate from the realized ranking, even for the same item. */
	private JPanel purchase(HeldBuy buy, View view)
	{
		JPanel card = card(buy.itemId(), buy.name());
		card.add(number("Held · " + date(buy.boughtAtMs()),
			"These units remain from this purchase. The date is the buy time on this computer.", buy.remaining()));
		StatRow paid = StatRow.of("Paid each", "This is the average cost of one remaining unit.");
		Long cost = buy.cost();
		if (cost != null)
		{
			paid.set(cost % buy.remaining() == 0 ? PanelTheme.exact(cost / buy.remaining()) + " gp"
				: String.format(Locale.ENGLISH, "%,.2f gp", (double) cost / buy.remaining()), PanelTheme.BID);
		}
		card.add(paid);
		StatRow total = StatRow.of("Held cost", "This is the cost of the unsold units. It does not affect realized profit.");
		total.setAmount(cost, PanelTheme.GOLD);
		card.add(total);
		if (view == View.ITEMS)
		{
			JButton trades = PanelTheme.button("Item history", "Show this item's purchases and sales.");
			trades.addActionListener(e -> open.accept(buy.itemId(), buy.name()));
			card.add(trades);
		}
		return card;
	}

	private void showItems(List<HistoryResults.Item> items)
	{
		for (HistoryResults.Item item : items.subList(0, Math.min(items.size(), limit)))
		{
			JPanel card = card(item.id, item.name);
			card.add(net(item.net));
			card.add(number("Units sold", "This is the number of matched units sold.", item.units));
			JButton trades = PanelTheme.button(PanelTheme.exact(item.count) + (item.count == 1 ? " trade" : " trades"),
				"Show the matched trades for this item.");
			trades.addActionListener(e -> open.accept(item.id, item.name));
			card.add(trades);
			add(card);
			add(Box.createVerticalStrut(5));
		}
	}

	private JPanel trade(Lot sale)
	{
		JPanel card = card(sale.getItemId(), sale.getItemName());
		card.add(net(sale.getProfit()));
		JToggleButton details = PanelTheme.toggle(date(sale.getSellCompletedAtMs()) + "  ·  Details",
			"Show or hide the buy and sale. The date is the sale time on this computer.");
		details.setBorder(PanelTheme.pad(5, 0, 5, 0));
		details.setForeground(PanelTheme.GOLD);
		details.setContentAreaFilled(false);
		card.add(details);
		JPanel legs = column();
		legs.add(leg("Buy", sale.getBuyCompletedAtMs(), sale.getQty(), sale.getBuyPrice(), PanelTheme.BID));
		legs.add(amount("Cost", "This is the exact cost of the matched units.", sale.getBuyCost()));
		legs.add(leg("Sell", sale.getSellCompletedAtMs(), sale.getQty(), sale.getSellPrice(), PanelTheme.ASK));
		legs.add(amount("Tax", "This is the tax on this sale.", sale.getTax()));
		card.add(legs);
		details.setSelected(expanded == sale);
		legs.setVisible(details.isSelected());
		details.addActionListener(e -> {
			expanded = details.isSelected() ? sale : null;
			legs.setVisible(details.isSelected());
			revalidate();
		});
		return card;
	}

	static StatRow leg(String title, @Nullable Long time, long qty, long price, Color color)
	{
		StatRow row = StatRow.of(title + " · " + date(time),
			"The date is local. The value is units times price per unit. The unit price is rounded.");
		row.set(PanelTheme.exact(qty) + " × " + PanelTheme.exact(price) + " gp", color);
		return row;
	}

	static String date(@Nullable Long ms)
	{
		return ms == null ? "—" : DATE.format(Instant.ofEpochMilli(ms));
	}

	JPanel card(int id, String name)
	{
		JPanel card = column();
		card.setOpaque(true);
		card.setBackground(PanelTheme.CARD);
		card.setBorder(PanelTheme.card());
		ItemTitle title = new ItemTitle();
		title.setAlignmentX(Component.LEFT_ALIGNMENT);
		title.setItem(id, name, manager);
		title.describe(" Item " + id + ".");
		card.add(title);
		return card;
	}

	static JPanel column()
	{
		JPanel column = new JPanel();
		column.setAlignmentX(Component.LEFT_ALIGNMENT);
		column.setLayout(new BoxLayout(column, BoxLayout.Y_AXIS));
		column.setOpaque(false);
		return column;
	}

	static StatRow net(long profit)
	{
		StatRow row = new StatRow("Net", "This is the realized gain or loss after tax.", PanelTheme.VALUE_BOLD);
		row.set(PanelTheme.signedGp(profit), PanelTheme.signColor(profit));
		return row;
	}

	static StatRow amount(String label, String help, long value)
	{
		StatRow row = StatRow.of(label, help);
		row.setAmount(value, PanelTheme.GOLD);
		return row;
	}

	static StatRow number(String label, String help, long value)
	{
		StatRow row = StatRow.of(label, help);
		row.setNumber(value, PanelTheme.TEXT);
		return row;
	}
}
