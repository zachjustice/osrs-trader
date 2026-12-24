package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.HeldHistorySample.*;
import static com.qualityflippingalgorithm.ui.HistorySample.DAY;
import static com.qualityflippingalgorithm.ui.HistorySample.NOW;
import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.showsValue;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.*;

import javax.swing.JTextField;
import javax.swing.SwingUtilities;
import org.junit.Test;

public class HeldHistoryTest
{
	@Test
	public void purchaseDateControlsHeldUnitsWhileSaleDateControlsRealizedResults()
	{
		StatsLedger snapshot = ledger(PARTIAL);
		assertEquals(1, snapshot.heldSince(NOW - 7 * DAY, ItemFilter.typed(" shaRK ")).size());
		assertTrue(snapshot.heldSince(NOW - 7 * DAY + 1, ItemFilter.ALL).isEmpty());
		assertTrue(snapshot.heldSince(0, ItemFilter.typed("38")).isEmpty());
		HistoryResults results = snapshot.results(NOW - DAY, ItemFilter.typed("385"), HistoryResults.Sort.RECENT);
		assertEquals(200, results.items.get(0).units);
		assertEquals(188000, results.totals.buyCost);
		assertEquals(-6200, results.totals.profit);
	}

	@Test
	public void heldOnlyPurchasesCanBeFoundAndSalesReplaceTheRemainder() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = SidebarFixture.connected();
			panel.showLedger(StatsWindow.W1, ledger(OPEN), NOW, NOW);
			panel.navigate(SidebarPage.HISTORY);
			assertTrue(showsValue(panel, "564,000 gp"));
			button(panel, "Item history").doClick(0);
			String query = visible(panel, JTextField.class).get(0).getText();
			assertTrue(query.contains("385"));
			button(panel, "1h").doClick(0);
			assertFalse(showsValue(panel, "564,000 gp"));
			button(panel, "All time").doClick(0);
			panel.showLedger(StatsWindow.ALL, ledger(PARTIAL), NOW, NOW);
			assertTrue(showsValue(panel, "-6,200 gp"));
			assertTrue(showsValue(panel, "400"));
			assertTrue(showsValue(panel, "940 gp"));
			assertTrue(showsValue(panel, "376,000 gp"));
			assertFalse(showsValue(panel, "564,000 gp"));
			panel.showLedger(StatsWindow.ALL, ledger(SOLD), NOW, NOW);
			assertFalse(showsValue(panel, "376,000 gp"));
			assertTrue(showsValue(panel, "+16,000 gp"));
			assertEquals(query, visible(panel, JTextField.class).get(0).getText());
			assertTrue(button(panel, "All").isSelected());
		});
	}
}
