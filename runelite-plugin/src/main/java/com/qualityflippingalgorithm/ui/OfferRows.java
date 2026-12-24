package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import com.qualityflippingalgorithm.highlight.BreakEven;
import com.qualityflippingalgorithm.offers.CapturedOffer;
import java.awt.BorderLayout;
import java.util.List;
import java.util.function.BiConsumer;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.BoxLayout;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.JToggleButton;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.client.game.ItemManager;

/**
 * Show completed Offers above the list of buys. At capacity, show all
 * occupied Slots in game order. Disclosures belong to a Slot and its item,
 * so progress in one Slot cannot change a different row.
 */
final class OfferRows extends JPanel
{
	@Nullable private final ItemManager manager;
	@Nullable private final TaxConfigCache taxes;
	private final BiConsumer<Integer, String> history;
	private List<CapturedOffer> displayed = List.of();
	@Nullable private TaxConfig config;
	private int expandedSlot = -1;
	private int expandedItem = -1;

	OfferRows(@Nullable ItemManager manager, @Nullable TaxConfigCache taxes, BiConsumer<Integer, String> history)
	{
		this.manager = manager;
		this.history = history;
		this.taxes = taxes;
		setOpaque(false);
		setLayout(new BoxLayout(this, BoxLayout.Y_AXIS));
	}

	void display(List<CapturedOffer> rows)
	{
		TaxConfig next = taxes == null ? null : taxes.get();
		if (rows.equals(displayed) && config == next)
		{
			return;
		}
		config = next;
		displayed = rows;
		if (rows.stream().noneMatch(this::expanded))
		{
			expandedSlot = expandedItem = -1;
		}
		render();
	}

	static boolean complete(CapturedOffer offer)
	{
		return offer.getState() == GrandExchangeOfferState.BOUGHT || offer.getState() == GrandExchangeOfferState.SOLD;
	}

	private boolean expanded(CapturedOffer offer)
	{
		return offer.slot == expandedSlot && offer.getItemId() == expandedItem;
	}

	private void render()
	{
		removeAll();
		for (CapturedOffer offer : displayed)
		{
			add(row(offer));
		}
		revalidate();
		repaint();
	}

	private JPanel row(CapturedOffer offer)
	{
		GrandExchangeOfferState state = offer.getState();
		boolean buy = state == GrandExchangeOfferState.BUYING || state == GrandExchangeOfferState.BOUGHT
			|| state == GrandExchangeOfferState.CANCELLED_BUY;
		boolean cancelled = state == GrandExchangeOfferState.CANCELLED_BUY || state == GrandExchangeOfferState.CANCELLED_SELL;
		JPanel row = new JPanel(new BorderLayout(0, 2));
		row.setBackground(PanelTheme.CARD);
		row.setBorder(BorderFactory.createCompoundBorder(BorderFactory.createLineBorder(PanelTheme.EDGE),
			PanelTheme.pad(4, PanelTheme.GUTTER_PX, 4, PanelTheme.GUTTER_PX)));
		ItemTitle title = new ItemTitle();
		title.setItem(offer.getItemId(), offer.itemName, manager);
		row.add(title, BorderLayout.NORTH);

		JToggleButton toggle = PanelTheme.toggle("Slot " + (offer.slot + 1) + (buy ? "   Buy" : "   Sell"),
			"Show the Offer price and details for this Slot.");
		toggle.setIcon(new DisclosureCaret());
		toggle.setSelected(expanded(offer));
		toggle.setForeground(buy ? PanelTheme.BID : PanelTheme.ASK);
		toggle.setBorder(PanelTheme.pad(2, 0, 2, 0));
		toggle.setContentAreaFilled(false);
		toggle.addActionListener(e -> {
			expandedSlot = toggle.isSelected() ? offer.slot : -1;
			expandedItem = toggle.isSelected() ? offer.getItemId() : -1;
			render();
		});

		JLabel progress = new JLabel(PanelTheme.exact(offer.getQuantitySold()) + " / "
			+ PanelTheme.exact(offer.getTotalQuantity()), JLabel.RIGHT);
		progress.setToolTipText(PanelTheme.tooltip("These are the units filled and the total units in the Offer."));
		progress.setForeground(PanelTheme.TEXT);
		progress.setFont(PanelTheme.VALUE);
		JPanel line = new JPanel(new BorderLayout());
		line.setOpaque(false);
		line.add(toggle, toggle.getPreferredSize().width + progress.getPreferredSize().width > PanelTheme.CONTENT_WIDTH
			? BorderLayout.NORTH : BorderLayout.WEST);
		line.add(progress, BorderLayout.CENTER);
		row.add(line, BorderLayout.CENTER);

		JPanel amounts = new JPanel();
		amounts.setLayout(new BoxLayout(amounts, BoxLayout.Y_AXIS));
		amounts.setOpaque(false);
		if (complete(offer))
		{
			// RuneLite reports cumulative progress, including any earlier collections.
			StatRow collect = StatRow.of(buy ? "Total filled" : "Total proceeds",
				"The Offer is complete. This total includes earlier collections. Check what remains in the game.");
			if (buy)
			{
				collect.set(PanelTheme.exact(offer.getQuantitySold()) + " items", PanelTheme.GOLD);
			}
			else
			{
				collect.setAmount(proceeds(offer), PanelTheme.GOLD);
			}
			amounts.add(collect);
			JLabel reminder = new JLabel("Collect in game");
			reminder.setFont(PanelTheme.CONTROL);
			reminder.setForeground(PanelTheme.GOLD);
			reminder.setToolTipText(PanelTheme.tooltip("Check the remaining items or gold in this Slot."));
			amounts.add(reminder);
		}
		else if (cancelled)
		{
			JLabel stopped = new JLabel("Cancelled");
			stopped.setFont(PanelTheme.BODY);
			stopped.setForeground(PanelTheme.DIM);
			stopped.setToolTipText(PanelTheme.tooltip("The unfilled part of this Offer stopped."));
			amounts.add(stopped);
		}
		if (expanded(offer))
		{
			StatRow price = StatRow.of("Price each", "This is the price you entered in the Offer.");
			price.setAmount(offer.getPrice(), buy ? PanelTheme.BID : PanelTheme.ASK);
			amounts.add(price);
			if (!buy && !complete(offer) && offer.getQuantitySold() > 0)
			{
				StatRow earned = StatRow.of("Proceeds", "This is the gold from the filled units after tax.");
				earned.setAmount(proceeds(offer), PanelTheme.GOLD);
				amounts.add(earned);
			}
			amounts.add(HistoryLink.button(offer.getItemId(), offer.itemName, history));
		}
		row.add(amounts, BorderLayout.SOUTH);
		return row;
	}

	/** Mirror the ledger's per-unit tax on rounded fill price, preserving actual gross gold. */
	@Nullable
	private Long proceeds(CapturedOffer offer)
	{
		long units = offer.getQuantitySold();
		long gross = offer.getSpent();
		if (units <= 0 || gross <= 0 || config == null)
		{
			return null;
		}
		return gross - units * BreakEven.taxPerUnit(Math.round((double) gross / units), offer.getItemId(), config);
	}
}
