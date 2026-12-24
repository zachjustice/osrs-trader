package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.HeldBuy;
import java.util.List;
import java.awt.BorderLayout;
import java.awt.GridLayout;
import java.awt.Graphics;
import java.util.function.BiConsumer;
import java.util.function.Consumer;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.ButtonGroup;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.JTextField;
import javax.swing.JToggleButton;
import javax.swing.event.DocumentEvent;
import javax.swing.event.DocumentListener;
import net.runelite.client.game.ItemManager;

/**
 * History and Stats share the same search field and period picker. The EDT
 * keeps the latest immutable Character ledger so a local edit never refetches.
 * A drill-in saves the previous list independently of subsequent redraws.
 */
final class PortfolioPage extends JPanel
{
	private static final class ReturnPoint
	{
		final ItemFilter filter;
		final StatsWindow window;
		final HistoryResults.Sort sort;
		final HistoryCard.View view;

		ReturnPoint(PortfolioPage page)
		{
			filter = page.filter;
			window = page.window;
			sort = page.sort;
			view = page.view;
		}
	}

	private final Consumer<StatsWindow> select;
	private final PeriodPicker picker;
	private final JTextField search = new JTextField()
	{
		@Override
		protected void paintComponent(Graphics g)
		{
			super.paintComponent(g);
			if (getText().isEmpty() && !isFocusOwner())
			{
				g.setColor(PanelTheme.DIM);
				g.drawString("Item name or ID", 6, getBaseline(getWidth(), getHeight()));
			}
		}
	};
	private final FilterCue cue = new FilterCue(search);
	private final JButton clear = PanelTheme.button("Clear", "Remove the item filter.");
	private final JButton back = PanelTheme.button("Back", "Return to your previous results.");
	private final JButton widen = PanelTheme.button("All time", "Include all dates for this search.");
	private final JLabel note = new JLabel();
	private final JPanel historyControls = new JPanel(new GridLayout(2, 1, 0, 3));
	private final JToggleButton items = PanelTheme.toggle("Items", "Group trades by item.");
	private final JToggleButton trades = PanelTheme.toggle("Trades", "Show each matched trade.");
	private final JToggleButton recent = PanelTheme.toggle("Recent", "Show the latest sales first.");
	private final JToggleButton highest = PanelTheme.toggle("High net", "Show the largest gains first.");
	private final JToggleButton lowest = PanelTheme.toggle("Low net", "Show the largest losses first.");
	private final HistoryCard history;
	private final StatsCard stats;
	private final JPanel results = new JPanel(new BorderLayout());
	private SidebarPage page = SidebarPage.HISTORY;
	private HistoryCard.View view = HistoryCard.View.ITEMS;
	private HistoryResults.Sort sort = HistoryResults.Sort.RECENT;
	private ItemFilter filter = ItemFilter.ALL;
	private StatsWindow window = StatsWindow.W1;
	@Nullable private ReturnPoint previous;
	@Nullable private StatsLedger ledger;
	private long nowMs;
	private long sessionStartMs;
	private boolean settingText;

	PortfolioPage(Consumer<StatsWindow> select, BiConsumer<Integer, String> open,
		Runnable showHistory, @Nullable ItemManager manager)
	{
		super(new BorderLayout(0, 5));
		this.select = select;
		history = new HistoryCard(open, manager);
		stats = new StatsCard(open, () -> {
			choose(HistoryCard.View.TRADES, sort);
			showHistory.run();
		});
		picker = new PeriodPicker(this::pick);
		setOpaque(false);
		JPanel controls = new JPanel(new BorderLayout(0, 4));
		controls.setOpaque(false);
		controls.add(picker, BorderLayout.NORTH);
		controls.add(searchBar(), BorderLayout.CENTER);
		historyControls.setOpaque(false);
		historyControls.add(choices(items, trades));
		historyControls.add(choices(recent, highest, lowest));
		items.addActionListener(e -> choose(HistoryCard.View.ITEMS, sort));
		trades.addActionListener(e -> choose(HistoryCard.View.TRADES, sort));
		recent.addActionListener(e -> choose(view, HistoryResults.Sort.RECENT));
		highest.addActionListener(e -> choose(view, HistoryResults.Sort.HIGHEST));
		lowest.addActionListener(e -> choose(view, HistoryResults.Sort.LOWEST));
		controls.add(historyControls, BorderLayout.SOUTH);
		add(controls, BorderLayout.NORTH);

		note.setForeground(PanelTheme.DIM);
		note.setFont(PanelTheme.BODY);
		note.setBorder(PanelTheme.pad(6, 8, 6, 8));
		results.setOpaque(false);
		results.add(note, BorderLayout.NORTH);
		results.add(history, BorderLayout.CENTER);
		widen.addActionListener(e -> pick(StatsWindow.ALL));
		results.add(widen, BorderLayout.SOUTH);
		back.addActionListener(e -> restore());
		showStats(window, null);
		display(SidebarPage.HISTORY);
	}

	static JPanel choices(JToggleButton... options)
	{
		JPanel row = new JPanel(new GridLayout(1, options.length, 2, 0));
		row.setOpaque(false);
		ButtonGroup group = new ButtonGroup();
		for (JToggleButton option : options)
		{
			option.setBorder(PanelTheme.pad(5, 0, 5, 0));
			option.setOpaque(true);
			option.setBackground(PanelTheme.CARD);
			option.getModel().addChangeListener(e -> {
				option.setForeground(option.isSelected() ? PanelTheme.GOLD : PanelTheme.TEXT);
				option.setBackground(option.isSelected() || option.getModel().isRollover()
					? PanelTheme.EDGE : PanelTheme.CARD);
			});
			group.add(option);
			row.add(option);
		}
		return row;
	}

	private JPanel searchBar()
	{
		JPanel bar = new JPanel(new BorderLayout(4, 0));
		bar.setOpaque(false);
		bar.add(back, BorderLayout.WEST);
		search.setFont(PanelTheme.BODY);
		search.setForeground(PanelTheme.TEXT);
		search.setBackground(PanelTheme.CARD);
		search.setCaretColor(PanelTheme.GOLD);
		search.setBorder(BorderFactory.createCompoundBorder(BorderFactory.createLineBorder(PanelTheme.EDGE),
			PanelTheme.pad(4, 5, 4, 5)));
		search.setToolTipText(PanelTheme.tooltip("Type part of an item name or an exact item ID."));
		search.getAccessibleContext().setAccessibleName("Item name or ID");
		search.getDocument().addDocumentListener(new DocumentListener()
		{
			@Override public void insertUpdate(DocumentEvent e) { edited(); }
			@Override public void removeUpdate(DocumentEvent e) { edited(); }
			@Override public void changedUpdate(DocumentEvent e) { edited(); }
		});
		bar.add(search, BorderLayout.CENTER);
		clear.addActionListener(e -> search.setText(""));
		bar.add(clear, BorderLayout.EAST);
		return bar;
	}

	private void edited()
	{
		if (!settingText)
		{
			cue.cancel();
			filter = ItemFilter.typed(search.getText());
			choose(view, sort);
		}
	}

	private void setFilter(ItemFilter next)
	{
		cue.cancel();
		filter = next;
		settingText = true;
		try
		{
			search.setText(filter.text);
			search.setCaretPosition(0);
		}
		finally
		{
			settingText = false;
		}
	}

	void openHistory(int id, String name)
	{
		if (previous == null || page == SidebarPage.HISTORY)
		{
			previous = new ReturnPoint(this);
		}
		setFilter(ItemFilter.exact(id, name));
		choose(HistoryCard.View.TRADES, sort);
		if (page == SidebarPage.TRADE)
		{
			cue.start(System.nanoTime());
		}
	}

	private void restore()
	{
		ReturnPoint saved = previous;
		previous = null;
		setFilter(saved.filter);
		choose(saved.view, saved.sort);
		if (window != saved.window)
		{
			pick(saved.window);
		}
	}

	private void choose(HistoryCard.View next, HistoryResults.Sort order)
	{
		view = next;
		sort = order;
		history.reset();
		refresh();
	}

	private void pick(StatsWindow range)
	{
		history.reset();
		setStatsRange(range);
		select.accept(range);
	}

	void setStatsRange(StatsWindow range)
	{
		window = range;
		picker.select(window);
		refresh();
	}

	void display(SidebarPage next)
	{
		if (next != SidebarPage.HISTORY)
		{
			cue.cancel();
		}
		page = next;
		if (page != SidebarPage.HISTORY && page != SidebarPage.STATS)
		{
			return;
		}
		historyControls.setVisible(page == SidebarPage.HISTORY);
		remove(stats);
		remove(results);
		add(page == SidebarPage.HISTORY ? results : stats, BorderLayout.CENTER);
		refresh();
	}

	void reset()
	{
		previous = null;
		stats.reset();
		setFilter(ItemFilter.ALL);
		showStats(StatsWindow.W1, null);
		choose(HistoryCard.View.ITEMS, HistoryResults.Sort.RECENT);
	}

	void showLedger(StatsWindow range, StatsLedger snapshot, long now, long sessionStart)
	{
		ledger = snapshot;
		nowMs = now;
		sessionStartMs = sessionStart;
		setStatsRange(range);
	}

	void showStats(StatsWindow range, @Nullable StatsView summary)
	{
		ledger = null;
		history.reset();
		history.removeAll();
		stats.showStats(summary);
		message("Reading trade history.", false);
		setStatsRange(range);
	}

	void unavailable(StatsWindow range)
	{
		showStats(range, null);
		stats.setStatsUnavailable();
		message("History unavailable.", false);
	}

	private void refresh()
	{
		clear.setVisible(!filter.text.isEmpty());
		back.setVisible(previous != null && page == SidebarPage.HISTORY);
		(view == HistoryCard.View.ITEMS ? items : trades).setSelected(true);
		(sort == HistoryResults.Sort.RECENT ? recent : sort == HistoryResults.Sort.HIGHEST ? highest : lowest)
			.setSelected(true);
		if (ledger != null && (page == SidebarPage.HISTORY || page == SidebarPage.STATS))
		{
			long start = window.startMs(nowMs, sessionStartMs);
			HistoryResults selected = ledger.results(start, filter, sort);
			if (page == SidebarPage.STATS)
			{
				stats.display(selected, start, nowMs, window);
			}
			else
			{
				List<HeldBuy> held = ledger.heldSince(start, filter);
				history.display(selected, view, held);
				if (ledger.heldBuys() == null)
				{
					message("Held purchases unavailable.", false);
				}
				else if (!selected.sales.isEmpty() || !held.isEmpty())
				{
					message(null, false);
				}
				else if (ledger.slice(Long.MIN_VALUE).isEmpty() && ledger.heldBuys().isEmpty())
				{
					message("No trades recorded yet.", false);
				}
				else if (ledger.results(Long.MIN_VALUE, filter, sort).sales.isEmpty()
					&& ledger.heldSince(Long.MIN_VALUE, filter).isEmpty())
				{
					message("No matching item. Clear the search to see all items.", false);
				}
				else
				{
					message("No trades in this period.", true);
				}
			}
		}
		revalidate();
		repaint();
	}

	private void message(@Nullable String text, boolean offerAll)
	{
		note.setVisible(text != null);
		note.setText(text == null ? null : PanelTheme.wrapped(text));
		note.setToolTipText(text == null ? null : PanelTheme.tooltip(text));
		widen.setVisible(offerAll);
	}
}
