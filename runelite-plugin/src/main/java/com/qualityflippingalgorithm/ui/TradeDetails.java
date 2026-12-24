package com.qualityflippingalgorithm.ui;

import java.awt.BorderLayout;
import java.awt.Color;
import java.awt.Component;
import java.awt.Cursor;
import java.awt.event.FocusAdapter;
import java.awt.event.FocusEvent;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.BoxLayout;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.JToggleButton;
import javax.swing.SwingConstants;
import javax.swing.plaf.basic.BasicButtonUI;

/**
 * Local disclosure for the current Trade. Refresh replaces the figures even
 * when closed. The caller resets it at the item or Character boundary.
 */
final class TradeDetails extends JPanel
{
	private final JToggleButton toggle = new JToggleButton("More details");
	private final JPanel figures = new JPanel();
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
		toggle.setUI(new BasicButtonUI());
		toggle.setContentAreaFilled(false);
		toggle.setCursor(Cursor.getPredefinedCursor(Cursor.HAND_CURSOR));
		toggle.setHorizontalAlignment(SwingConstants.LEFT);
		toggle.setHorizontalTextPosition(SwingConstants.LEFT);
		toggle.setIcon(new DisclosureCaret());
		toggle.setForeground(PanelTheme.GOLD);
		toggle.setFont(PanelTheme.CONTROL);
		toggle.setToolTipText(PanelTheme.tooltip("Show or hide the estimates, market prices and your last trades."));
		toggle.setRolloverEnabled(true);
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
		add(toggle, BorderLayout.NORTH);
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
		if (view.netUnit != null && view.buy != null && view.buy > 0)
		{
			roi.set(PanelTheme.percent(view.netUnit / view.buy), PanelTheme.signColor(view.netUnit));
		}
		else
		{
			roi.set("—", PanelTheme.DIM);
		}
		setPrice(slotRate, view.score == null ? null : Math.round(view.score), PanelTheme.TEXT);
		if (view.buy != null && view.sell != null)
		{
			spread.setSpread(view.buy, view.sell, view.instaBuy, view.instaSell, breakEvenPrice);
		}
		else
		{
			spread.clear();
		}
		setPrice(instaBuy, view.instaBuy, PanelTheme.ASK);
		setPrice(instaSell, view.instaSell, PanelTheme.BID);
		setPrice(lastBuy, view.lastBuyPrice, PanelTheme.BID);
		setPrice(lastSell, view.lastSellPrice, PanelTheme.ASK);
		// A known basis with tax rules still loading shows a dash.
		breakEven.setVisible(view.breakEvenBasis != null);
		setPrice(breakEven, breakEvenPrice, PanelTheme.EVEN);
	}

	private static void setPrice(StatRow row, @Nullable Number price, Color known)
	{
		row.set(price == null ? "—" : PanelTheme.exact(price.longValue()), price == null ? PanelTheme.DIM : known);
	}
}
