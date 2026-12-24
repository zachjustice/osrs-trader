package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import com.google.gson.Gson;
import java.awt.Container;
import java.util.ArrayList;
import java.util.List;
import javax.swing.AbstractButton;
import javax.swing.JComboBox;
import javax.swing.JLabel;
import javax.swing.JScrollPane;
import javax.swing.SwingUtilities;
import org.junit.Test;

import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.connected;
import static com.qualityflippingalgorithm.ui.SidebarFixture.labels;
import static com.qualityflippingalgorithm.ui.SidebarFixture.shows;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertTrue;

public class QfaPanelTest
{
	@Test
	public void collectionFollowsTheCompletedSlotAndRetiresOnCollection() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			TaxConfigCache taxes = new TaxConfigCache();
			taxes.set(new TaxConfig(0.02, 5_000_000, 50, List.of()));
			QfaPanel panel = new QfaPanel(() -> {}, () -> {}, range -> {}, tier -> {}, () -> {}, null, taxes, id -> null);
			SidebarFixture.connect(panel);
			panel.showCandidate(fireRune());
			panel.setOffers(OfferFixtures.active(), true);
			panel.showAllSlotsFilled();
			assertEquals(3, visible(panel, ItemTitle.class).size());
			assertTrue(shows(panel, "378 / 1,000"));
			assertFalse(shows(panel, "1,000 gp"));
			visible(panel, javax.swing.JToggleButton.class).get(1).doClick(0);
			assertTrue(shows(panel, "927 gp"));
			assertTrue(shows(panel, "181,800 gp"));
			panel.setOffers(OfferFixtures.collectedSoon(), true);
			assertTrue(shows(panel, "927 gp"));
			assertTrue(shows(panel, "545,400 gp"));
			assertTrue(shows(panel, "1,232 items"));
			panel.setOffers(OfferFixtures.collectedSoon().subList(0, 2), false);
			panel.showCandidate(fireRune());
			assertTrue(shows(panel, "1,000 gp"));
			assertTrue(shows(panel, "545,400 gp"));
			assertFalse(shows(panel, "1,232 items"));
			assertFalse(shows(panel, "378 / 1,000"));
			panel.showCharacter(null);
			SidebarFixture.connect(panel);
			assertFalse(shows(panel, "545,400 gp"));
		});
	}

	@Test
	public void noAnswerNoQualifyingBuyAndNoFreeSlotsAreDistinctAndKeepTheControls() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			List<String> actions = new ArrayList<>();
			QfaPanel panel = new QfaPanel(() -> actions.add("skip"), () -> actions.add("refresh"),
				range -> {}, tier -> actions.add(tier.name()), () -> {}, null, null, id -> null);
			SidebarFixture.connect(panel);
			Container root = panel.getWrappedPanel();
			root.setSize(242, 600);
			panel.showRecommendationsPending();
			List<String> pending = labels(root);
			panel.showPersonalUnreachable();
			button(root, "Refresh").doClick(0);
			panel.clearPersonalUnreachable();
			assertEquals("still waiting for the first answer", pending, labels(root));

			panel.showCandidate(fireRune());
			assertTrue(shows(root, "1,000 gp"));
			panel.showNoCandidates();
			assertFalse(shows(root, "1,000 gp"));
			List<String> empty = labels(root);
			assertNotEquals(pending, empty);
			// A mounted hierarchy invalidates BoxLayout's cached sizes when the message changes.
			root.addNotify();
			try
			{
				int emptyY = refreshY(root);
				panel.showAllSlotsFilled();
				assertNotEquals(empty, labels(root));
				assertNotEquals(pending, labels(root));
				assertTrue("a one-line capacity state collapses the card", refreshY(root) < emptyY);
			}
			finally
			{
				root.removeNotify();
			}

			visible(root, JComboBox.class).get(0).setSelectedItem(TradeHorizonTier.M60);
			panel.showCandidate(fireRune());
			assertTrue(shows(root, "1,000 gp"));
			assertEquals(List.of("refresh", "M60"), actions);
		});
	}

	@Test
	public void failedReadsKeepTheLastTradeUntilEverySourceRecovers() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			ShortlistItem item = fireRune();
			panel.showCandidate(item);
			List<JLabel> fresh = visible(root, JLabel.class);
			panel.setStale(true);
			List<JLabel> healthy = visible(root, JLabel.class);
			JLabel stale = healthy.stream().filter(label -> !fresh.contains(label)).findFirst().orElseThrow();
			panel.showPersonalUnreachable();
			JLabel warning = visible(root, JLabel.class).stream().filter(label -> !healthy.contains(label))
				.findFirst().orElseThrow();
			assertTrue(shows(root, "1,000 gp"));
			assertNotNull(warning.getToolTipText());

			panel.showViewingCandidate(item);
			assertTrue(visible(root, JLabel.class).contains(warning));
			panel.showPortfolioUnreachable();
			panel.showQuoteUnreachable();
			panel.clearPersonalUnreachable();
			panel.clearPortfolioUnreachable();
			assertTrue("a healthy poll and ledger cannot clear a quote outage", visible(root, JLabel.class).contains(warning));
			panel.clearQuoteUnreachable();
			assertFalse(visible(root, JLabel.class).contains(warning));
			assertTrue("server recovery cannot make an old score fresh", visible(root, JLabel.class).contains(stale));
			panel.setStale(false);
			assertFalse(visible(root, JLabel.class).contains(stale));
		});
	}

	@Test
	public void pricesCanAgeWhileScrolledButTheirWarningBelongsOnlyToTrade() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showCandidate(fireRune());
			button(root, "More details").doClick(0);
			root.setSize(242, 240);
			root.addNotify();
			try
			{
				root.validate();
				SidebarFixture.layout(root);
				JScrollPane scroll = visible(root, JScrollPane.class).get(0);
				scroll.getVerticalScrollBar().setValue(scroll.getVerticalScrollBar().getMaximum());
				assertTrue(scroll.getViewport().getViewPosition().y > 0);
				List<JLabel> before = visible(root, JLabel.class);
				panel.setStale(true);
				root.validate();
				SidebarFixture.layout(root);
				JLabel warning = visible(root, JLabel.class).stream().filter(label -> !before.contains(label))
					.findFirst().orElseThrow();
				int y = SwingUtilities.convertPoint(warning, 0, 0, root).y;
				assertTrue("warning stays above the viewport", y >= 0 && y + warning.getHeight() <= scroll.getY());
				button(root, "Stats").doClick(0);
				assertFalse(visible(root, JLabel.class).contains(warning));
				button(root, "Trade").doClick(0);
				assertTrue(visible(root, JLabel.class).contains(warning));
			}
			finally
			{
				root.removeNotify();
			}
		});
	}

	@Test
	public void anOutageDuringLoadingKeepsTheSelectedItemAndItsSubsequentRefusal() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showCandidate(fireRune());
			panel.showViewingQuoteLoading(2297);
			panel.showPortfolioUnreachable();
			assertTrue(shows(root, "#2297"));
			assertFalse(shows(root, "Fire rune"));

			List<String> loading = labels(root);
			panel.showViewingQuoteUnavailable(2297, PersonalQuotes.Failure.REFUSED);
			List<String> refused = labels(root);
			assertNotEquals("a terminal refusal ends loading", loading, refused);
			panel.showViewingQuoteUnavailable(2297, PersonalQuotes.Failure.UNREACHABLE);
			List<String> retrying = labels(root);
			assertNotEquals("the price check has failed", loading, retrying);
			assertNotEquals("a failed request is distinct from a refusal", refused, retrying);
			panel.showViewingQuoteUnavailable(2297, PersonalQuotes.Failure.NOT_ASKABLE);
			assertNotEquals("missing inputs do not call for a retry", retrying, labels(root));
			assertNotEquals("missing inputs differ from a refusal", refused, labels(root));
			panel.clearPortfolioUnreachable();
			assertTrue(shows(root, "#2297"));
			assertFalse(shows(root, "1,000 gp"));
		});
	}

	@Test
	public void anUnavailableQuoteSurvivesItsOwnOutageUntilTheNewPriceArrives() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showCandidate(fireRune());
			panel.showViewingQuoteUnavailable(3, PersonalQuotes.Failure.UNREACHABLE);
			List<String> unavailable = labels(root);
			panel.showQuoteUnreachable();
			assertTrue(shows(root, "#3"));
			assertFalse(shows(root, "100 gp"));
			panel.clearQuoteUnreachable();
			assertTrue(shows(root, "#3"));
			assertEquals("recovery alone has no fresh figures", unavailable, labels(root));

			panel.showViewingQuote(new Gson().fromJson("{\"item_id\":3,\"buy\":137,\"sell\":148,\"qty\":23}", ItemQuote.class));
			assertTrue(shows(root, "3,151 gp"));
			assertFalse(shows(root, "1,000 gp"));
		});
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

	private static int refreshY(Container root)
	{
		root.validate();
		SidebarFixture.layout(root);
		AbstractButton refresh = button(root, "Refresh");
		return SwingUtilities.convertPoint(refresh, 0, 0, root).y;
	}

	private static ShortlistItem fireRune()
	{
		return new Gson().fromJson("{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,"
			+ "\"qty\":10,\"net_unit\":8}", ShortlistItem.class);
	}
}
