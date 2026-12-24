package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.highlight.BreakEven;
import java.awt.BorderLayout;
import java.awt.Component;
import java.awt.event.FocusAdapter;
import java.awt.event.FocusEvent;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.BoxLayout;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.JToggleButton;
import javax.swing.SwingConstants;

/**
 * Local disclosure for the current Trade. Refresh replaces the figures even
 * when closed. The caller resets it at the item or Character boundary.
 */
final class TradeDetails extends JPanel
{
	private final JToggleButton toggle = PanelTheme.toggle("More details",
		"Show or hide the estimates, market prices and your last trades.");
	void setHistory(javax.swing.JButton link)
	{
		BorderLayout layout = (BorderLayout) actions.getLayout();
		Component old = layout.getLayoutComponent(BorderLayout.EAST);
		if (old != null)
		{
			actions.remove(old);
		}
		actions.add(link, BorderLayout.EAST);
		actions.revalidate();
	}

	private final JPanel actions = new JPanel(new BorderLayout());
	private final JPanel figures = new JPanel();
	private final JPanel estimate = new JPanel();
	private final StatRow target = detail("Sell each", "This is the proposed price per item before sale tax.");
	private final StatRow bought = detail("Est. bought", "This is the expected quantity if the market reaches your buy price.");
	private final StatRow sold = detail("Est. sold", "This is how many of those units you can expect to sell in time.");
	private final StatRow full = detail("Net if all sell", "This is the net if you buy and sell the full order.");
	private final StatRow tax = detail("Tax each", "This is the sale tax on one item at the proposed price.");
	private final StatRow duration = detail("Time", "This is the expected time the buy and sale use a slot.");
	private final StatRow limit = detail("Buy limit left",
		"This is how many units you can still buy in the four-hour window.");
	private final StatRow profitEach = detail("Net each",
		"This is the profit on one unit after the sale tax.");
	private final StatRow roi = detail("ROI",
		"This is the profit as a part of the buy price. A return of 4% means 4 gp for each 100 gp you spend.");
	private final StatRow slotRate = detail("gp / slot-hr",
		"This is the gold one Grand Exchange slot can make in one hour.");
	private final SpreadRail spread = new SpreadRail();
	private final StatRow instaSell = detail("Insta sell",
		"This is the price you get if you sell the item now.");
	private final StatRow instaBuy = detail("Insta buy",
		"This is the price you pay if you buy the item now.");
	private final StatRow lastBuy = detail("Last buy",
		"This is the price you paid the last time you bought this item.");
	private final StatRow lastSell = detail("Last sell",
		"This is the price you got the last time you sold this item.");
	private final StatRow breakEven = detail("Break-even",
		"Sell at this price to cover the buy price and the sale tax. "
			+ "If you still hold this item, the tool uses the price you paid. "
			+ "Otherwise it uses the buy price on this card.");

	TradeDetails()
	{
		super(new BorderLayout());
		setOpaque(false);
		setBorder(BorderFactory.createMatteBorder(1, 0, 0, 0, PanelTheme.EDGE));
		toggle.setContentAreaFilled(false);
		toggle.setHorizontalAlignment(SwingConstants.LEFT);
		toggle.setHorizontalTextPosition(SwingConstants.LEFT);
		toggle.setIcon(new DisclosureCaret());
		toggle.setForeground(PanelTheme.GOLD);
		toggle.getModel().addChangeListener(e -> toggle.setForeground(toggle.getModel().isRollover()
			? PanelTheme.TEXT : PanelTheme.GOLD));
		toggle.addFocusListener(new FocusAdapter()
		{
			@Override public void focusGained(FocusEvent event) { focusBorder(true); }
			@Override public void focusLost(FocusEvent event) { focusBorder(false); }
		});
		focusBorder(false);
		toggle.addItemListener(e -> {
			figures.setVisible(toggle.isSelected());
			toggle.setText(toggle.isSelected() ? "Hide details" : "More details");
		});

		figures.setLayout(new BoxLayout(figures, BoxLayout.Y_AXIS));
		figures.setOpaque(false);
		figures.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 6, PanelTheme.GUTTER_PX));
		estimate.setLayout(new BoxLayout(estimate, BoxLayout.Y_AXIS));
		estimate.setAlignmentX(Component.LEFT_ALIGNMENT);
		estimate.setOpaque(false);
		for (StatRow row : new StatRow[]{target, bought, sold, full, tax, duration})
		{
			estimate.add(row);
		}
		estimate.setVisible(false);
		figures.add(estimate);
		figures.add(limit);
		figures.add(profitEach);
		figures.add(roi);
		figures.add(slotRate);
		spread.setAlignmentX(Component.LEFT_ALIGNMENT);
		figures.add(spread);
		figures.add(heading("Wiki prices", "The OSRS wiki reports the latest sales of this item."));
		figures.add(instaSell);
		figures.add(instaBuy);
		figures.add(heading("Your trades", "These are your latest offers for this item."));
		figures.add(lastBuy);
		figures.add(lastSell);
		figures.add(breakEven);
		figures.setVisible(false);
		actions.setOpaque(false);
		actions.add(toggle, BorderLayout.CENTER);
		add(actions, BorderLayout.NORTH);
		add(figures, BorderLayout.CENTER);
	}

	private void focusBorder(boolean focused)
	{
		toggle.setBorder(BorderFactory.createCompoundBorder(
			focused ? BorderFactory.createLineBorder(PanelTheme.GOLD) : PanelTheme.pad(1, 1, 1, 1),
			PanelTheme.pad(7, PanelTheme.GUTTER_PX - 1, 7, PanelTheme.GUTTER_PX - 1)));
	}

	private static StatRow detail(String title, String help)
	{
		StatRow row = StatRow.of(title, help);
		row.setBorder(PanelTheme.pad(1, 0, 1, 0));
		return row;
	}

	private static JLabel heading(String title, String help)
	{
		JLabel heading = new JLabel(title);
		heading.setFont(PanelTheme.CONTROL);
		heading.setForeground(PanelTheme.TEXT);
		heading.setToolTipText(PanelTheme.tooltip(help));
		heading.setBorder(PanelTheme.pad(4, 0, 0, 0));
		return heading;
	}

	void showEstimate(ShortlistItem item, @Nullable TaxConfig config, boolean includeTarget)
	{
		target.setVisible(includeTarget);
		target.setAmount(item.getSell(), PanelTheme.ASK);
		bought.setNumber(Math.round(item.getExpectedBought()), PanelTheme.TEXT);
		sold.setNumber(Math.round(item.getExpectedSold()), PanelTheme.TEXT);
		full.setEstimate(item.getQty() * item.getNetUnit());
		tax.setAmount(config == null ? null : BreakEven.taxPerUnit(item.getSell(), item.getItemId(), config), PanelTheme.TEXT);
		duration.set(Alternatives.duration(item.getSlotHours()));
		estimate.setVisible(true);
	}

	void clearEstimate()
	{
		estimate.setVisible(false);
	}

	void collapse()
	{
		toggle.setSelected(false);
	}

	void clear()
	{
		collapse();
		spread.clear();
		for (StatRow row : new StatRow[]{limit, profitEach, roi, slotRate, instaSell, instaBuy, lastBuy, lastSell, breakEven})
		{
			row.set("—", PanelTheme.DIM);
		}
	}

	void display(TradeView view, @Nullable Long breakEvenPrice)
	{
		limit.set(PanelTheme.exact(view.remainingBuyLimit));
		profitEach.setVisible(view.hasSummary() || view.netUnit != null);
		roi.setVisible(profitEach.isVisible());
		slotRate.setVisible(view.hasSummary() || view.score != null);
		profitEach.setEstimate(view.netUnit);
		roi.setPercent(view.roi());
		slotRate.setNumber(view.score == null ? null : Math.round(view.score), PanelTheme.TEXT);
		if (view.buy != null && view.sell != null)
		{
			spread.setSpread(view.buy, view.sell, view.instaBuy, view.instaSell, breakEvenPrice);
		}
		else
		{
			spread.clear();
		}
		instaBuy.setNumber(view.instaBuy, PanelTheme.ASK);
		instaSell.setNumber(view.instaSell, PanelTheme.BID);
		lastBuy.setNumber(view.lastBuyPrice, PanelTheme.BID);
		lastSell.setNumber(view.lastSellPrice, PanelTheme.ASK);
		// A known basis with tax rules still loading shows a dash.
		breakEven.setVisible(view.breakEvenBasis != null);
		breakEven.setNumber(breakEvenPrice, PanelTheme.EVEN);
	}
}
