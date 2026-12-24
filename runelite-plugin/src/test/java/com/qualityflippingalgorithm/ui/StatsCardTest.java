package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.layout;
import static com.qualityflippingalgorithm.ui.SidebarFixture.shows;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static com.qualityflippingalgorithm.ui.StatsLedgerTest.ledger;
import static com.qualityflippingalgorithm.ui.StatsLedgerTest.lot;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.api.ShortlistItem;
import java.awt.Component;
import java.awt.Container;
import java.awt.Rectangle;
import java.util.ArrayList;
import java.util.List;
import java.util.stream.Collectors;
import javax.swing.AbstractButton;
import javax.swing.JLabel;
import javax.swing.SwingUtilities;
import org.junit.Test;

public class StatsCardTest
{
	private static final long HOUR = 3_600_000L;
	private static final long NOW = 200 * HOUR;
	private static final long LOGIN = NOW - 2 * HOUR;

	@Test
	public void eachPeriodUsesTheSameLedgerAndLeavesTheTradeAlone() throws Exception
	{
		StatsLedger history = ledger(String.join(",",
			lot(LOGIN, -480, 8_000),
			lot(NOW - 12 * HOUR, 480, 2_000),
			lot(NOW - 24 * HOUR, 1_500, 20_000),
			lot(NOW - 168 * HOUR, 500, 20_000),
			lot(NOW - 169 * HOUR, -2_600, 10_000)));

		SwingUtilities.invokeAndWait(() -> {
			List<StatsWindow> picks = new ArrayList<>();
			QfaPanel panel = new QfaPanel(() -> fail("Skipped"), () -> fail("Refreshed"),
				picks::add, tier -> fail("Changed trade horizon"), () -> fail("Requested recommendations"),
				null, null, item -> null);
			SidebarFixture.connect(panel);
			panel.showCandidate(new Gson().fromJson("{\"item_id\":561,\"name\":\"Nature rune\","
				+ "\"buy\":158,\"sell\":167,\"qty\":1232,\"net_unit\":7.2}", ShortlistItem.class));
			panel.setStatsRange(StatsWindow.W1);
			Container root = panel.getWrappedPanel();
			button(root, "Stats").doClick(0);
			assertSelected(panel, "7d");
			assertEquals(6, visible(panel, AbstractButton.class).size());

			pick(panel, picks, history, "Session", "-480 gp", "1", "-6.0%");
			pick(panel, picks, history, "1h", "—", "0", "—");
			pick(panel, picks, history, "12h", "0 gp", "2", "0.0%");
			pick(panel, picks, history, "24h", "+1,500 gp", "3", "+5.0%");
			pick(panel, picks, history, "7d", "+2,000 gp", "4", "+4.0%");
			pick(panel, picks, history, "All", "-600 gp", "5", "-1.0%");

			button(root, "Trade").doClick(0);
			assertTrue(shows(root, "Nature rune"));
			assertTrue(shows(root, "1,232"));
			button(root, "Stats").doClick(0);
			assertSelected(panel, "All");
			assertEquals(List.of("-600 gp", "5", "-1.0%"), figures(panel));
			assertTrue("A redraw must not save a new preference", picks.isEmpty());
		});
	}

	@Test
	public void aMatchedSaleWithoutACostStillShowsProfitButHasNoReturn() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = openStats();
			panel.showStats(StatsWindow.SESSION, ledger(lot(LOGIN, 125, 0)).slice(LOGIN));
			assertEquals(List.of("+125 gp", "1", "—"), figures(panel));
		});
	}

	@Test
	public void pendingThenEmptyThenLargeTotalsFitAtPreviewWidth() throws Exception
	{
		StatsLedger history = ledger(lot(LOGIN, 12_345_678_901_234_567L, 123_456_789_012_345_670L));
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = openStats();
			panel.getWrappedPanel().setSize(242, 600);
			assertFitsSidebar(panel);
			panel.showStats(StatsWindow.H1, history.slice(NOW - HOUR));
			assertSelected(panel, "1h");
			assertFitsSidebar(panel);
			panel.showStats(StatsWindow.ALL, history.slice(Long.MIN_VALUE));
			assertEquals(List.of("+12,345,678,901,234,567 gp", "1", "+10%"), figures(panel));
			assertFitsSidebar(panel);
		});
	}

	private static QfaPanel openStats()
	{
		QfaPanel panel = new QfaPanel(() -> {}, range -> fail("Saved a range on redraw"), tier -> {});
		SidebarFixture.connect(panel);
		button(panel.getWrappedPanel(), "Stats").doClick(0);
		return panel;
	}

	private static void pick(QfaPanel panel, List<StatsWindow> picks, StatsLedger history,
		String period, String profit, String matched, String roi)
	{
		button(panel, period).doClick(0);
		assertEquals("One selection per click", 1, picks.size());
		StatsWindow range = picks.remove(0);
		panel.showStats(range, history.slice(range.startMs(NOW, LOGIN)));
		assertSelected(panel, period);
		assertEquals(period, List.of(profit, matched, roi), figures(panel));
	}

	private static void assertSelected(QfaPanel panel, String period)
	{
		assertEquals(List.of(period), visible(panel, AbstractButton.class).stream()
			.filter(AbstractButton::isSelected).map(AbstractButton::getText).collect(Collectors.toList()));
	}

	private static List<String> figures(QfaPanel panel)
	{
		return visible(panel, JLabel.class).stream().filter(label -> label.getHorizontalAlignment() == JLabel.RIGHT)
			.map(JLabel::getText).collect(Collectors.toList());
	}

	private static void assertFitsSidebar(QfaPanel panel)
	{
		Container root = panel.getWrappedPanel();
		layout(root);
		for (JLabel label : visible(panel, JLabel.class))
		{
			assertFits(root, label, label.getText());
		}
		for (AbstractButton control : visible(panel, AbstractButton.class))
		{
			assertFits(root, control, control.getText());
		}
	}

	private static void assertFits(Container root, Component child, String text)
	{
		Rectangle bounds = SwingUtilities.convertRectangle(child.getParent(), child.getBounds(), root);
		assertTrue(text + " outside the Sidebar", root.getBounds().contains(bounds));
		assertTrue(text + " clipped horizontally", bounds.width >= child.getPreferredSize().width);
		assertTrue(text + " clipped vertically", bounds.height >= child.getPreferredSize().height);
	}
}
