package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.HistorySample.DAY;
import static com.qualityflippingalgorithm.ui.HistorySample.NOW;
import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.showsValue;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.api.CharacterDetection;
import javax.swing.AbstractButton;
import javax.swing.JTextField;
import javax.swing.SwingUtilities;
import org.junit.Test;

public class HistoryTest
{
	@Test
	public void windowsIncludeTheOpeningSaleRegardlessOfBuyTimeAndSortByAggregate()
	{
		StatsLedger ledger = HistorySample.ledger();
		long start = StatsWindow.D30.startMs(NOW, NOW);
		HistoryResults month = ledger.results(start, ItemFilter.typed("  arRow "), HistoryResults.Sort.LOWEST);
		assertEquals(-7800, month.totals.profit);
		assertEquals(471400, month.totals.buyCost);
		assertEquals(4, month.totals.flips);
		assertEquals(12, month.items.get(0).id);
		assertEquals(500, month.items.get(0).units);
		assertEquals(300, month.items.get(1).units);
		assertEquals(-12400, month.sales.get(0).getProfit());
		assertEquals(4000, month.sales.get(3).getProfit());
		HistoryResults week = ledger.results(NOW - 7 * DAY, ItemFilter.ALL, HistoryResults.Sort.HIGHEST);
		assertEquals(120, week.items.get(0).id);
		assertEquals(4000, week.sales.get(0).getProfit());
		assertEquals(2, week.items.get(1).count);
		assertEquals(-8400, week.items.get(1).net);
	}

	@Test
	public void numericSearchNeverFallsBackToNameOrPrefix()
	{
		assertFalse(ItemFilter.typed("1").matches(12, "Potion (1)"));
		assertFalse(ItemFilter.typed("999999999999999999999").matches(12, "999999999999999999999"));
		assertTrue(ItemFilter.typed(" 0012 ").matches(12, "Rune arrow"));
		assertFalse(ItemFilter.typed(" 0012 ").matches(120, "Rune arrowtips"));
	}

	@Test
	public void editDrillRefreshAndReturnRestoreTheList() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = history();
			JTextField search = visible(panel, JTextField.class).get(0);
			search.setText("ARRow");
			button(panel, "Low net").doClick(0);
			assertTrue(showsValue(panel, "+750 gp"));
			button(panel, "2 trades").doClick(0);
			assertFalse(showsValue(panel, "+750 gp"));
			assertTrue(showsValue(panel, "-12,400 gp"));
			panel.showLedger(StatsWindow.W1, HistorySample.ledger(), NOW, NOW);
			assertFalse(showsValue(panel, "+750 gp"));
			visible(panel, AbstractButton.class).stream().filter(b -> b.getText().endsWith("Details"))
				.findFirst().orElseThrow().doClick(0);
			assertTrue(showsValue(panel, "400 × 940 gp"));
			assertTrue(showsValue(panel, "400 × 927 gp"));
			assertTrue(showsValue(panel, "376,000 gp"));
			assertTrue(showsValue(panel, "7,200 gp"));
			button(panel, "1h").doClick(0);
			button(panel, "All time").doClick(0);
			button(panel, "High net").doClick(0);
			button(panel, "Back").doClick(0);
			assertEquals("ARRow", search.getText());
			assertTrue(button(panel, "Low net").isSelected());
			assertTrue(button(panel, "7d").isSelected());
			assertTrue(showsValue(panel, "-8,400 gp"));
			assertTrue(showsValue(panel, "+750 gp"));
			search.setText("1");
			assertFalse(showsValue(panel, "+750 gp"));
			button(panel, "Clear").doClick(0);
			assertTrue(showsValue(panel, "+750 gp"));
		});
	}

	@Test
	public void aNewCharacterCannotRecoverOldResultsOrSearch() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = history();
			panel.openHistory(12, "Rune arrow");
			button(panel, "30d").doClick(0);
			panel.showCharacter(new Gson().fromJson("{\"outcome\":\"assigned\",\"character\":{"
				+ "\"character_id\":\"other\",\"display_label\":\"Zezima\"}}", CharacterDetection.class));
			panel.navigate(SidebarPage.HISTORY);
			assertTrue(visible(panel, JTextField.class).get(0).getText().isEmpty());
			assertTrue(button(panel, "7d").isSelected());
			assertFalse(SidebarFixture.shows(panel, "Back"));
			assertFalse(SidebarFixture.shows(panel, "Rune arrow"));
		});
	}

	static QfaPanel history()
	{
		QfaPanel panel = SidebarFixture.connected();
		panel.showLedger(StatsWindow.W1, HistorySample.ledger(), NOW, NOW);
		button(panel.getWrappedPanel(), "History").doClick(0);
		return panel;
	}
}
