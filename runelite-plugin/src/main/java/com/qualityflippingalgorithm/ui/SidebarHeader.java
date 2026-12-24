package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.auth.SessionView;
import java.awt.BorderLayout;
import java.awt.Component;
import java.awt.Cursor;
import java.awt.Graphics;
import java.awt.GridLayout;
import java.util.function.Consumer;
import javax.swing.BorderFactory;
import javax.swing.Icon;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.JToggleButton;
import javax.swing.SwingConstants;
import javax.swing.plaf.basic.BasicButtonUI;

/** The Character and page controls sit outside RuneLite's scrolling content. */
final class SidebarHeader extends JPanel
{
	private final JToggleButton character = control("", "Open your Account and device details.");
	private final JToggleButton trade = control("Trade", "Show the current item or the advice for this character.");
	private final JToggleButton stats = control("Stats", "Show the results of your finished flips.");
	private final JButton warning = PanelTheme.button("", "Open your connection details.");

	SidebarHeader(Consumer<SidebarPage> navigate)
	{
		super(new BorderLayout());
		setBackground(PanelTheme.INK);
		JLabel brand = new JLabel("QFA");
		brand.setFont(PanelTheme.CONTROL);
		brand.setForeground(PanelTheme.GOLD);
		brand.setToolTipText(PanelTheme.tooltip("Quality Flipping Algorithm helps you plan trades."));

		character.putClientProperty("html.disable", Boolean.TRUE);
		character.setFont(PanelTheme.VALUE_BOLD);
		character.setHorizontalAlignment(SwingConstants.RIGHT);
		character.setHorizontalTextPosition(SwingConstants.LEFT);
		character.setIcon(new Caret());
		character.setBorder(PanelTheme.pad(7, 4, 7, 0));
		character.addActionListener(e -> navigate.accept(character.isSelected() ? SidebarPage.ACCOUNT : SidebarPage.TRADE));
		JPanel identity = new JPanel(new BorderLayout());
		identity.setOpaque(false);
		identity.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 0, PanelTheme.GUTTER_PX));
		identity.add(brand, BorderLayout.WEST);
		identity.add(character, BorderLayout.CENTER);

		trade.addActionListener(e -> navigate.accept(SidebarPage.TRADE));
		stats.addActionListener(e -> navigate.accept(SidebarPage.STATS));
		JPanel tabs = new JPanel(new GridLayout(1, 2));
		tabs.setOpaque(false);
		tabs.add(trade);
		tabs.add(stats);
		warning.addActionListener(e -> navigate.accept(SidebarPage.ACCOUNT));

		add(identity, BorderLayout.NORTH);
		add(tabs, BorderLayout.CENTER);
		add(warning, BorderLayout.SOUTH);
		setVisible(false);
	}

	void clear()
	{
		character.setText("");
		character.setToolTipText(null);
		setVisible(false);
	}

	void display(SidebarPage page, String name, SessionView session)
	{
		character.setText(name);
		character.setToolTipText(PanelTheme.tooltip(PanelTheme.escape(name) + ". "
			+ (page == SidebarPage.ACCOUNT ? "Return to Trade." : "Open your Account and device details.")));
		character.setSelected(page == SidebarPage.ACCOUNT);
		selectTab(trade, page == SidebarPage.TRADE);
		selectTab(stats, page == SidebarPage.STATS);

		// An in-place renewal keeps the last good figures. Make the interruption
		// and its recovery controls visible even while the player scrolls.
		warning.setVisible(page != SidebarPage.ACCOUNT
			&& (session.renewing() || session.outcome() == SessionView.Outcome.STORAGE_FAILED));
		if (session.renewing())
		{
			warning.setText(session.phase() == SessionView.Phase.RESUMING ? "Reconnecting" : "Offline · Check connection");
			warning.setToolTipText(PanelTheme.tooltip("These numbers may be old. Open your connection details."));
		}
		else
		{
			warning.setText("Connection not saved");
			warning.setToolTipText(PanelTheme.tooltip("Your connection ends when RuneLite closes. Open your connection details."));
		}
		setVisible(true);
	}

	private static JToggleButton control(String title, String help)
	{
		JToggleButton button = new JToggleButton(title);
		button.setUI(new BasicButtonUI());
		button.setContentAreaFilled(false);
		button.setFont(PanelTheme.CONTROL);
		button.setCursor(Cursor.getPredefinedCursor(Cursor.HAND_CURSOR));
		button.setToolTipText(PanelTheme.tooltip(help));
		button.setRolloverEnabled(true);
		button.setForeground(PanelTheme.TEXT);
		button.getModel().addChangeListener(e -> button.setForeground(button.isSelected()
			|| button.getModel().isRollover() ? PanelTheme.GOLD : PanelTheme.TEXT));
		return button;
	}

	private static void selectTab(JToggleButton button, boolean active)
	{
		button.setSelected(active);
		button.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createMatteBorder(0, 0, 2, 0, active ? PanelTheme.GOLD : PanelTheme.EDGE),
			PanelTheme.pad(8, 0, 8, 0)));
	}

	/** The game font has no triangle glyph. Keep the icon visible if the name is elided. */
	private static final class Caret implements Icon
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
}
