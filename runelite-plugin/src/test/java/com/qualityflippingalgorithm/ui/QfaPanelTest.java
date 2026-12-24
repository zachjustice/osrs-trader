package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import com.google.gson.Gson;
import java.lang.reflect.Field;
import javax.swing.JLabel;
import javax.swing.SwingUtilities;
import org.junit.Test;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class QfaPanelTest
{
	@Test
	public void personalOutageSurvivesAViewingItemRerenderAndHasPersonalHelp() throws Exception
	{
		QfaPanel panel = new QfaPanel(() -> { }, window -> { }, tier -> { });
		ShortlistItem item = new Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		panel.showCandidate(item);
		panel.showPersonalUnreachable();
		panel.showViewingCandidate(item);
		JLabel notice = (JLabel) field(panel, "offlineNotice");
		assertTrue(notice.isVisible());
		panel.clearPersonalUnreachable();
		assertFalse(notice.isVisible());
	}

	@Test
	public void quoteOutageSurvivesAHealthyRecommendationAndClearsOnQuoteRecovery() throws Exception
	{
		QfaPanel panel = new QfaPanel(() -> { }, window -> { }, tier -> { });
		JLabel notice = (JLabel) field(panel, "offlineNotice");
		panel.showQuoteUnreachable();
		panel.clearPersonalUnreachable();
		assertTrue("a successful recommendations poll cannot clear a Quote outage", notice.isVisible());
		panel.clearQuoteUnreachable();
		assertFalse("the recovered Quote clears its own outage", notice.isVisible());
	}

	@Test
	public void detailsShowTheCappedBreakEvenForAHeldBuy() throws Exception
	{
		// Server rules: 2% tax capped at 5,000,000 gp, so a 2,145,000,000 gp buy
		// is recovered by a 2,150,000,000 gp sale.
		Gson gson = new Gson();
		TaxConfigCache taxConfigCache = new TaxConfigCache();
		taxConfigCache.set(gson.fromJson("{\"tax_rate\":0.02,\"tax_cap_per_item\":5000000,"
			+ "\"tax_min_price\":50,\"exempt_item_ids\":[13190]}", TaxConfig.class));
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = new QfaPanel(() -> { }, () -> { }, window -> { }, tier -> { }, () -> { },
				null, taxConfigCache, itemId -> itemId == 20997 ? 2_145_000_000L : null);
			ItemQuote quote = gson.fromJson("{\"item_id\":20997,\"name\":\"Twisted bow\",\"buy\":299000000,"
				+ "\"sell\":310000000,\"qty\":1,\"net_unit\":5000000,\"e_profit\":5000000,\"score\":1,"
				+ "\"insta_buy\":310500000,\"insta_sell\":298500000,\"full_qty\":1,\"remaining_buy_limit\":8}", ItemQuote.class);

			SidebarFixture.connect(panel);
			panel.showViewingQuote(quote);

			SidebarFixture.button(panel.getWrappedPanel(), "More details").doClick(0);
			assertTrue(SidebarFixture.shows(panel.getWrappedPanel(), "2,150,000,000"));
			SpreadRail rail = SidebarFixture.visible(panel.getWrappedPanel(), SpreadRail.class).get(0);
			assertTrue(rail.getToolTipText().contains("2,150,000,000"));
		});
	}

	private static Object field(Object target, String name) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		return field.get(target);
	}
}
