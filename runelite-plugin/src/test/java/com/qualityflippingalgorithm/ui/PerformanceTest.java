package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.HistorySample.DAY;
import static com.qualityflippingalgorithm.ui.HistorySample.NOW;
import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.showsValue;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import java.awt.event.MouseEvent;
import javax.swing.JTextField;
import javax.swing.SwingUtilities;
import org.junit.Test;

public class PerformanceTest
{
	@Test
	public void chartPartitionsBySaleTimeAndCountsUnitsIndependentlyOfProfit()
	{
		long start = NOW - 7 * DAY;
		HistoryResults week = HistorySample.ledger().results(start, ItemFilter.ALL, HistoryResults.Sort.LOWEST);
		PerformanceSeries series = new PerformanceSeries(week.sales, start, NOW, StatsWindow.W1);
		assertEquals(4000, series.intervals.get(0).net);
		assertEquals(100, series.intervals.get(0).units);
		assertEquals(0, series.intervals.get(1).units);
		assertEquals(-12400, series.intervals.get(4).net);
		assertEquals(400, series.intervals.get(4).units);
		assertEquals(750, series.intervals.get(6).net);
		assertEquals(250, series.intervals.get(6).units);
		assertEquals(-7650, series.intervals.stream().mapToLong(bucket -> bucket.net).sum());
		assertEquals(750, series.units);
		assertEquals(9200, series.tax);
		assertEquals(2, series.wins);
		assertEquals(1, series.losses);
		assertEquals(-7650.0 / 471000.0, week.totals.roi(), 1e-12);
	}

	@Test
	public void simultaneousSalesAtTheEndOfAnEmptySessionKeepBreakEvenSeparate()
	{
		StatsLedger ledger = StatsLedgerTest.ledger(StatsLedgerTest.lot(NOW, 125, 0) + ","
			+ StatsLedgerTest.lot(NOW, 0, 0));
		HistoryResults result = ledger.results(NOW, ItemFilter.ALL, HistoryResults.Sort.RECENT);
		assertNull(result.totals.roi());
		PerformanceSeries series = new PerformanceSeries(result.sales, NOW, NOW, StatsWindow.SESSION);
		assertEquals(1, series.wins);
		assertEquals(0, series.losses);
		assertEquals(125, series.intervals.get(0).net);
		assertEquals(2, result.totals.flips);
	}

	@Test
	public void inspectBothMeasuresAndTraceAFilteredTotalBackToItsTrades() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = HistoryTest.history();
			JTextField search = visible(panel, JTextField.class).get(0);
			search.setText("RUNE");
			button(panel.getWrappedPanel(), "Stats").doClick(0);
			assertTrue(showsValue(panel, "-7,650 gp"));
			assertTrue(showsValue(panel, "471,000 gp"));
			assertTrue(showsValue(panel, "9,200 gp"));
			assertTrue(showsValue(panel, "2 / 1"));
			assertTrue(showsValue(panel, "-1.6%"));
			assertTrue(showsValue(panel, "750"));
			panel.getWrappedPanel().setSize(242, 600);
			SidebarFixture.layout(panel.getWrappedPanel());
			PerformanceChart chart = visible(panel, PerformanceChart.class).get(0);
			MouseEvent inspect = new MouseEvent(chart, MouseEvent.MOUSE_MOVED, NOW, 0,
				chart.getWidth() * 2 / 3, 30, 0, false);
			assertTrue(chart.getToolTipText(inspect).contains("-12,400 gp"));
			button(panel, "Units sold").doClick(0);
			assertTrue(chart.getToolTipText(inspect).contains("400 units"));

			button(panel, "30d").doClick(0);
			search.setText("arrowtips");
			assertTrue(showsValue(panel, "+600 gp"));
			button(panel, "Matching trades").doClick(0);
			assertEquals("arrowtips", search.getText());
			assertTrue(button(panel, "30d").isSelected());
			assertTrue(showsValue(panel, "-150 gp"));
			assertTrue(showsValue(panel, "+750 gp"));
			assertFalse(showsValue(panel, "+10 gp"));
			assertFalse(showsValue(panel, "+4,000 gp"));

			button(panel.getWrappedPanel(), "Stats").doClick(0);
			button(panel, "Clear").doClick(0);
			button(panel, "Rune arrow").doClick(0);
			assertTrue(showsValue(panel, "+4,000 gp"));
			assertFalse(showsValue(panel, "+750 gp"));
			button(panel.getWrappedPanel(), "Stats").doClick(0);
			button(panel, "1h").doClick(0);
			assertTrue(visible(panel, PerformanceChart.class).isEmpty());
			assertFalse(showsValue(panel, "-8,400 gp"));
		});
	}
}
