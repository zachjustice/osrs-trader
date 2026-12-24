package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.connected;
import static com.qualityflippingalgorithm.ui.SidebarFixture.label;
import static com.qualityflippingalgorithm.ui.SidebarFixture.layout;
import static com.qualityflippingalgorithm.ui.SidebarFixture.shows;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.SessionViews;
import java.awt.Container;
import java.awt.event.ActionEvent;
import java.awt.event.KeyEvent;
import java.awt.image.BufferedImage;
import java.util.ArrayList;
import java.util.List;
import javax.swing.AbstractButton;
import javax.swing.JComboBox;
import javax.swing.JLabel;
import javax.swing.KeyStroke;
import javax.swing.SwingUtilities;
import net.runelite.client.util.AsyncBufferedImage;
import org.junit.Test;

public class TradeCardTest
{
	private static final Gson GSON = new Gson();

	@Test
	public void exactFundedOrderFitsTheSidebarBesideALiteralLongItemName() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			String name = "<html>Ancient & ornate dragon armour set (lg)";
			panel.showCandidate(GSON.fromJson("{\"item_id\":1,\"name\":\"" + name + "\","
				+ "\"buy\":2130001,\"sell\":2200000,\"qty\":12347,\"full_qty\":16000,"
				+ "\"net_unit\":25999,\"e_profit\":24321876,\"score\":9123}", ShortlistItem.class));
			panel.setScoreTime(100d);
			Container root = panel.getWrappedPanel();
			root.setSize(242, 600);
			layout(root);

			SidebarFixture.checkTitle(root, name, "&lt;html&gt;Ancient &amp; ornate dragon armour set (lg)");
			int right = -1;
			for (String text : List.of("+24,321,876 gp", "2,130,001 gp", "12,347", "26,299,122,347 gp", "2,200,000 gp"))
			{
				JLabel figure = label(root, text);
				assertTrue(text, figure.getPreferredSize().width <= figure.getWidth());
				int edge = SwingUtilities.convertPoint(figure, figure.getWidth(), 0, root).x;
				assertTrue(text, edge > 0 && edge <= root.getWidth());
				if (right >= 0)
				{
					assertEquals("amounts share the same edge", right, edge);
				}
				right = edge;
			}
			assertEquals(PanelTheme.GAIN, label(root, "+24,321,876 gp").getForeground());
			assertEquals(PanelTheme.BID, label(root, "2,130,001 gp").getForeground());
			assertEquals(PanelTheme.ASK, label(root, "2,200,000 gp").getForeground());
			assertEquals(PanelTheme.GOLD, label(root, "26,299,122,347 gp").getForeground());
		});
	}

	@Test
	public void loadingASpriteLeavesRoomForTheItemsSuffix() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			ItemTitle title = new ItemTitle();
			AsyncBufferedImage image = new AsyncBufferedImage(null, 36, 32, BufferedImage.TYPE_INT_ARGB);
			String name = "Staff of light (or) (uncharged)";
			title.setTitle(name, image);
			Container card = new javax.swing.JPanel(new java.awt.BorderLayout());
			card.add(title);
			card.setSize(198, title.getPreferredSize().height);
			layout(card);
			image.loaded();
			SidebarFixture.checkTitle(card, name, name);
			JLabel sprite = visible(card, JLabel.class).stream()
				.filter(label -> label.getIcon() != null).findFirst().orElseThrow();
			assertTrue(sprite.getWidth() >= image.getWidth());
			title.setTitle("Shark", null);
			assertTrue(visible(card, JLabel.class).stream().noneMatch(label -> label.getIcon() != null));
		});
	}

	@Test
	public void aSmallExpectedResultKeepsItsDirectionAndARejectionReadsAsWords() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			for (int sign : new int[]{-1, 0, 1})
			{
				panel.showViewingQuote(GSON.fromJson("{\"item_id\":561,\"name\":\"Nature rune\","
					+ "\"buy\":158,\"sell\":167,\"qty\":1,\"e_profit\":" + (sign * 0.4)
					+ ",\"rejected\":\"volume_concentration\"}", ItemQuote.class));
				String expected = sign == 0 ? "0 gp" : sign < 0 ? "-0.40 gp" : "+0.40 gp";
				assertEquals(sign < 0 ? PanelTheme.LOSS : sign > 0 ? PanelTheme.GAIN : PanelTheme.DIM,
					label(root, expected).getForeground());
			}
			assertTrue(shows(root, "volume concentration"));
			assertFalse(shows(root, "volume_concentration"));
		});
	}

	@Test
	public void aLongShortcutLeavesTheTradeControlsInReach() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			panel.showViewingQuote(quote(561, 377));
			String shortcut = "Ctrl+Alt+Shift+Page Down";
			panel.setSkipHotkey(shortcut);
			panel.setSkipTarget(GSON.fromJson("{\"item_id\":555,\"name\":\"Water rune\"}", ShortlistItem.class));
			Container root = panel.getWrappedPanel();
			root.setSize(242, 600);
			layout(root);
			AbstractButton skip = visible(root, AbstractButton.class).stream()
				.filter(button -> button.getText().startsWith("Skip")).findFirst().orElseThrow();
			assertTrue(skip.getToolTipText().contains(shortcut));
			for (java.awt.Component control : List.of(skip, button(root, "Refresh"), visible(root, JComboBox.class).get(0)))
			{
				int right = SwingUtilities.convertPoint(control, control.getWidth(), 0, root).x;
				assertTrue("the control must fit inside the viewport", right <= root.getWidth());
				assertTrue("the shortcut must not crowd out a control", control.getWidth() >= control.getPreferredSize().width);
			}
		});
	}

	@Test
	public void disclosureIsLocalAndTracksTheSameItemThroughRefresh() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			List<String> actions = new ArrayList<>();
			QfaPanel panel = new QfaPanel(() -> actions.add("skip"), () -> actions.add("refresh"),
				range -> actions.add("range"), tier -> actions.add("tier"), () -> actions.add("open"),
				null, null, itemId -> null);
			SidebarFixture.connect(panel);
			Container root = panel.getWrappedPanel();
			ShortlistItem buy = GSON.fromJson("{\"item_id\":561,\"name\":\"Nature rune\",\"buy\":158,"
				+ "\"sell\":167,\"qty\":1232,\"net_unit\":6,\"e_profit\":6854,\"score\":21400,"
				+ "\"insta_buy\":169,\"last_sell_price\":170,\"remaining_buy_limit\":16768}", ShortlistItem.class);
			panel.showCandidate(buy);
			panel.setSkipTarget(buy);
			AbstractButton toggle = button(root, "More details");
			for (String value : List.of("21,400", "169", "170", "16,768"))
			{
				assertFalse(shows(root, value));
			}
			toggle.doClick(0);
			assertTrue(shows(root, "21,400"));
			assertEquals(PanelTheme.ASK, label(root, "169").getForeground());
			assertEquals(PanelTheme.ASK, label(root, "170").getForeground());
			assertTrue(shows(root, "16,768"));
			assertTrue(shows(root, "+6 gp"));

			panel.showCandidateFromQuote(GSON.fromJson("{\"item_id\":561,\"name\":\"Nature rune\","
				+ "\"buy\":190,\"sell\":180,\"qty\":400,\"net_unit\":-13,\"e_profit\":-5148,"
				+ "\"insta_sell\":177,\"last_buy_price\":3000000000}", ItemQuote.class));
			assertEquals(PanelTheme.LOSS, label(root, "-5,148 gp").getForeground());
			assertEquals(PanelTheme.LOSS, label(root, "190 gp").getForeground());
			assertEquals(PanelTheme.BID, label(root, "177").getForeground());
			assertEquals(PanelTheme.BID, label(root, "3,000,000,000").getForeground());
			assertFalse("missing trades replace old ones", shows(root, "170"));
			assertFalse("missing rate replaces the previous score", shows(root, "21,400"));

			assertTrue(toggle.isFocusable());
			for (boolean release : List.of(false, true))
			{
				KeyStroke key = KeyStroke.getKeyStroke(KeyEvent.VK_SPACE, 0, release);
				toggle.getActionForKeyStroke(key).actionPerformed(new ActionEvent(toggle, 0, ""));
			}
			assertFalse(shows(root, "3,000,000,000"));
			assertTrue(shows(root, "76,000 gp"));
			assertTrue(actions.isEmpty());
			button(root, "Refresh").doClick(0);
			button(root, "Skip").doClick(0);
			assertEquals(List.of("refresh", "skip"), actions);
		});
	}

	@Test
	public void itemAndBindingChangesEachCollapseAndReplacePersonalFigures() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showViewingQuote(quote(1, 372));
			button(root, "More details").doClick(0);
			assertTrue(shows(root, "372"));
			panel.showViewingQuote(quote(2, 416));
			assertFalse(shows(root, "416"));
			button(root, "More details").doClick(0);
			assertFalse(shows(root, "372"));
			assertTrue(shows(root, "416"));

			panel.navigate(SidebarPage.STATS);
			panel.showSession(SessionViews.of(SessionView.Phase.RECONNECT_REQUIRED, SessionView.Outcome.LOGGED_OUT));
			SidebarFixture.connect(panel);
			panel.showViewingQuote(quote(2, 428));
			assertFalse(shows(root, "428"));
			button(root, "More details").doClick(0);
			assertFalse(shows(root, "416"));
			assertTrue(shows(root, "428"));
		});
	}

	@Test
	public void aDifferentItemRetiresDetailsBeforeItsQuoteArrives() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showViewingQuote(quote(1, 372));
			button(root, "More details").doClick(0);
			panel.showViewingQuoteLoading(1);
			panel.showViewingQuote(quote(1, 399));
			assertTrue("same item refresh", shows(root, "399"));

			panel.showViewingQuoteLoading(2);
			assertFalse(shows(root, "399"));
			panel.showViewingQuote(quote(1, 408));
			assertFalse("a different setup was opened", shows(root, "408"));
			button(root, "More details").doClick(0);
			panel.showViewingQuoteUnavailable(2, PersonalQuotes.Failure.REFUSED);
			panel.showViewingQuote(quote(1, 415));
			assertFalse("an immediate refusal also changed items", shows(root, "415"));
		});
	}

	@Test
	public void breakEvenAndAnUnknownResultStayDistinctWhenTheBuyPriceIsKnown() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showViewingQuote(GSON.fromJson("{\"item_id\":1,\"buy\":321,\"qty\":2,"
				+ "\"sell\":327,\"net_unit\":0,\"e_profit\":0}", ItemQuote.class));
			assertEquals(PanelTheme.EVEN, label(root, "321 gp").getForeground());
			assertEquals(PanelTheme.DIM, label(root, "0 gp").getForeground());

			panel.showViewingQuote(GSON.fromJson("{\"item_id\":1,\"buy\":321}", ItemQuote.class));
			assertEquals(PanelTheme.DIM, label(root, "321 gp").getForeground());
			assertFalse(shows(root, "0 gp"));
			assertFalse(shows(root, "642 gp"));
		});
	}

	@Test
	public void anUnpricedRefreshKeepsAvailableEvidenceWithoutInventingAPlan() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showViewingQuote(quote(2, 416));
			button(root, "More details").doClick(0);
			assertFalse(visible(root, SpreadRail.class).isEmpty());
			panel.showViewingQuote(GSON.fromJson("{\"item_id\":2,\"name\":\"Cabbage seed\","
				+ "\"rejected\":\"coverage\",\"insta_buy\":432,\"remaining_buy_limit\":9000}", ItemQuote.class));
			layout(root);
			SidebarFixture.checkTitle(root, "Cabbage seed", "Cabbage seed");
			assertTrue(shows(root, "coverage"));
			assertTrue(shows(root, "432"));
			assertTrue(shows(root, "9,000"));
			assertTrue(visible(root, SpreadRail.class).isEmpty());
			assertFalse(shows(root, "416"));
			assertFalse(shows(root, "301 gp"));
			assertFalse(shows(root, "0 gp"));
		});
	}

	private static ItemQuote quote(int id, int price)
	{
		return GSON.fromJson("{\"item_id\":" + id + ",\"name\":\"Seed\",\"buy\":301,\"sell\":334,"
			+ "\"qty\":123,\"last_buy_price\":" + price + "}", ItemQuote.class);
	}
}
