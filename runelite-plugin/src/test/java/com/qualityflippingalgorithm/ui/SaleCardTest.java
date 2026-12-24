package com.qualityflippingalgorithm.ui;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.GeContext.Prompt;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.HeldBuy;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import java.awt.Container;
import java.util.List;
import javax.swing.SwingUtilities;
import org.junit.Test;

import static com.qualityflippingalgorithm.ui.SidebarFixture.shows;
import static org.junit.Assert.*;

public class SaleCardTest
{
	private static final TaxConfig TAX = new TaxConfig(0.02, 5_000_000, 50, List.of());

	private static List<HeldBuy> buys(String json)
	{
		return new Gson().fromJson("{\"held_buys\":[" + json + "]}", FlipStats.class).getHeldBuys();
	}

	@Test
	public void partialSaleProjectsOnlyRemainingUnitsAndClearsOldFigures() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			TaxConfigCache cache = new TaxConfigCache();
			cache.set(TAX);
			QfaPanel panel = new QfaPanel(() -> {}, () -> {}, window -> {}, tier -> {}, () -> {}, null, cache, id -> 500L);
			SidebarFixture.connect(panel);
			Container root = panel.getWrappedPanel();
			List<HeldBuy> purchases = buys("{\"item_id\":561,\"bought\":600,\"remaining\":400,\"cost\":376000},"
				+ "{\"item_id\":56,\"bought\":5,\"remaining\":3}");
			panel.showSale(561, "Nature rune", 927, purchases, Prompt.NONE);
			for (String value : List.of("600", "200", "400", "940 gp", "18 gp", "959 gp", "-12,400 gp"))
			{
				assertTrue(value, shows(root, value));
			}
			panel.showSale(56, "Other", 927, purchases, Prompt.NONE);
			assertTrue(shows(root, "3"));
			assertFalse(shows(root, "959 gp"));
			assertFalse(shows(root, "-12,400 gp"));
			assertFalse(shows(root, "500 gp"));
			panel.showSale(561, "Nature rune", null, List.of(), Prompt.NONE);
			assertTrue(shows(root, "0"));
			assertFalse(shows(root, "927 gp"));
			panel.showSale(561, "Nature rune", null, null, Prompt.NONE);
			assertFalse(shows(root, "0"));
		});
	}

	@Test
	public void fractionalAverageNeedsAnotherGoldToBreakEven()
	{
		Holding holding = Holding.of(buys("{\"item_id\":1,\"bought\":2,\"remaining\":1,\"cost\":940},"
			+ "{\"item_id\":1,\"bought\":2,\"remaining\":2,\"cost\":1881}"), 1);
		assertEquals(Long.valueOf(960), holding.breakEven(1, TAX));
		assertNull(holding.breakEven(1, null));
	}
}
