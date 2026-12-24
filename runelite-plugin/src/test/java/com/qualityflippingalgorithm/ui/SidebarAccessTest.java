package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.AccessGuide.Remedy.FIX_PAYMENT;
import static com.qualityflippingalgorithm.ui.AccessGuide.Remedy.MANAGE;
import static com.qualityflippingalgorithm.ui.AccessGuide.Remedy.UPGRADE;
import static com.qualityflippingalgorithm.ui.ConnectionCardTest.access;
import static com.qualityflippingalgorithm.ui.ConnectionCardTest.notice;
import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.connected;
import static com.qualityflippingalgorithm.ui.SidebarFixture.label;
import static com.qualityflippingalgorithm.ui.SidebarFixture.shows;
import static com.qualityflippingalgorithm.ui.SidebarFixture.showsValue;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.api.CharacterAccess;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.SellGuidance;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.SessionViews;
import com.qualityflippingalgorithm.ui.AccessGuide.Remedy;
import java.awt.Container;
import java.time.LocalDate;
import java.time.LocalTime;
import java.time.ZoneId;
import java.time.format.DateTimeFormatter;
import java.time.format.FormatStyle;
import java.util.ArrayList;
import java.util.List;
import javax.swing.AbstractButton;
import javax.swing.JLabel;
import javax.swing.SwingUtilities;
import org.junit.Test;

/** Access changes can replace Trade, leave advice beside a notice or limit it to sales. */
public class SidebarAccessTest
{
	private static final LocalTime MORNING = LocalTime.of(10, 37);
	private static final LocalTime EVENING = LocalTime.of(20, 49);

	private static long localDeadline(int day, LocalTime time)
	{
		return LocalDate.of(2031, 6, day).atTime(time).atZone(ZoneId.systemDefault()).toInstant().toEpochMilli();
	}

	@Test
	public void inactiveRemediesFollowAssignmentCapacityAndPaymentChanges() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			for (String reason : List.of("no_capacity", "cooldown"))
			{
				panel.showAccessGuide(AccessGuide.inactive(access("inactive", reason, localDeadline(17, MORNING), null, 3)));
				assertTrue(shows(root, "17"));
				checkRemedies(panel, UPGRADE, MANAGE);

				panel.showAccessGuide(AccessGuide.inactive(access("inactive", reason, localDeadline(23, MORNING), null, 7)));
				assertTrue(shows(root, "23"));
				assertFalse(shows(root, "17"));
				checkRemedies(panel, MANAGE);
			}
			panel.showAccessGuide(AccessGuide.inactive(access("inactive", "unassigned", null, null, 3)));
			assertFalse(shows(root, "23"));
			checkRemedies(panel, MANAGE);

			panel.showAccessGuide(AccessGuide.inactive(access("inactive", "no_capacity", null,
				notice("payment_pending", null), 3)));
			checkRemedies(panel, MANAGE);
			panel.showAccessGuide(AccessGuide.inactive(access("inactive", "no_capacity", null,
				notice("payment_failed", null), 3)));
			checkRemedies(panel, FIX_PAYMENT, MANAGE);
			panel.showAccessGuide(AccessGuide.inactive(access("inactive", "cooldown", localDeadline(17, MORNING),
				notice("renewal_grace", localDeadline(23, EVENING)), 3)));
			assertTrue("reassignment day", shows(root, "17"));
			assertTrue("payment day", shows(root, "23"));
			assertTrue(shows(root, EVENING.format(DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT))));
			checkRemedies(panel, FIX_PAYMENT, MANAGE);
		});
	}

	@Test
	public void aFailedPortfolioReadCannotReplaceTheAllowanceResetOrItsAction() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showAccessGuide(AccessGuide.exhausted(localDeadline(23, MORNING), null));
			panel.showPortfolioUnreachable();
			assertTrue("reset day", shows(root, "23"));
			assertTrue(shows(root, "10:37"));
			checkRemedies(panel, UPGRADE);
			panel.clearPortfolioUnreachable();
			assertTrue(shows(root, "10:37"));
			checkRemedies(panel, UPGRADE);

			panel.showAccessGuide(AccessGuide.exhausted(localDeadline(23, EVENING), CharacterAccess.PAYMENT_PENDING));
			assertTrue(shows(root, "20:49"));
			assertFalse(shows(root, "10:37"));
			checkRemedies(panel);
			panel.showAccessGuide(AccessGuide.exhausted(localDeadline(23, EVENING), CharacterAccess.PAYMENT_FAILED));
			assertTrue(shows(root, "20:49"));
			checkRemedies(panel, FIX_PAYMENT);
		});
	}

	@Test
	public void billingGraceKeepsAdviceAndARemedyUntilThePaymentIsPending() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			DateTimeFormatter clock = DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT);
			panel.showBillingNotice(AccessGuide.notice(access("paid", null, null,
				notice("renewal_grace", localDeadline(23, MORNING)), 3)));
			panel.showViewingQuote(new Gson().fromJson("{\"item_id\":555,\"name\":\"Water rune\","
				+ "\"buy\":4,\"qty\":12500,\"sell\":7}", ItemQuote.class));
			assertTrue("payment day", shows(root, "23"));
			assertTrue(shows(root, MORNING.format(clock)));
			assertTrue(showsValue(root, "7 gp"));
			checkRemedies(panel, FIX_PAYMENT);

			panel.showBillingNotice(AccessGuide.notice(access("paid", null, null,
				notice("renewal_grace", localDeadline(23, EVENING)), 3)));
			assertTrue(shows(root, EVENING.format(clock)));
			assertFalse(shows(root, MORNING.format(clock)));

			panel.showBillingNotice(AccessGuide.notice(access("paid", null, null, notice("payment_pending", null), 3)));
			assertFalse(shows(root, EVENING.format(clock)));
			checkRemedies(panel);
			List<JLabel> pending = visible(root, JLabel.class);
			panel.showBillingNotice(null);
			assertTrue("payment confirmation clears the notice", pending.size() > visible(root, JLabel.class).size());
			assertTrue(showsValue(root, "12,500"));
		});
	}

	@Test
	public void sellGuidanceSeparatesReadyUnitsFromBuysStillFillingAndUnknownPrices() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			String name = "<html>Ancient & ornate dragon armour set (lg)";
			panel.showSellGuidance(List.of(sale(name, 12347, 2, 2130001), sale("Nature rune", 0, 3, 167),
				sale("Cabbage seed", 854, 0, null)));
			root.setSize(242, 600);
			SidebarFixture.layout(root);
			List<SellGuidanceRow> rows = visible(root, SellGuidanceRow.class);
			Container held = rows.get(0);
			Container waiting = rows.get(1);
			Container unpriced = rows.get(2);
			SidebarFixture.checkTitle(held, name, "&lt;html&gt;Ancient &amp; ornate dragon armour set (lg)");
			JLabel price = label(held, "2,130,001 gp");
			assertEquals(PanelTheme.ASK, price.getForeground());
			assertTrue(price.getPreferredSize().width <= price.getWidth());
			assertTrue(showsValue(held, "12,347"));
			assertTrue(showsValue(waiting, "Nature rune"));
			assertTrue("three buys are still filling", shows(waiting, "3"));
			assertTrue(showsValue(waiting, "167 gp"));
			assertFalse("a pending buy has no quantity to sell", showsValue(waiting, "0"));
			assertTrue(showsValue(unpriced, "854"));
			assertTrue(showsValue(unpriced, "—"));
			assertFalse("an unknown price is not free", showsValue(unpriced, "0 gp"));

			panel.showSellGuidance(List.of(sale("Nature rune", 150, 0, 169)));
			assertTrue(showsValue(root, "169 gp"));
			assertFalse(showsValue(root, "2,130,001 gp"));
			assertFalse(showsValue(root, "854"));
		});
	}

	@Test
	public void losingAdviceAccessRetiresDetailsEvenIfTheSameItemReturns() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			ItemQuote quote = new Gson().fromJson("{\"item_id\":385,\"name\":\"Shark\",\"buy\":940,"
				+ "\"sell\":990,\"qty\":145,\"last_buy_price\":953}", ItemQuote.class);
			panel.showViewingQuote(quote);
			button(root, "More details").doClick(0);
			assertTrue(showsValue(root, "953"));
			panel.showAccessGuide(AccessGuide.inactive(access("inactive", "unassigned", null, null, 3)));
			assertFalse(shows(root, "Shark"));
			panel.showViewingQuote(quote);
			assertFalse("access starts with details closed", showsValue(root, "953"));
			assertTrue(showsValue(root, "940 gp"));
		});
	}

	@Test
	public void leavingTheAccountRetiresHiddenSellGuidanceAndItsOutage() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			Container root = panel.getWrappedPanel();
			panel.showSellGuidance(List.of(sale("Water rune", 256, 0, 9)));
			List<JLabel> healthy = visible(root, JLabel.class);
			panel.showPersonalUnreachable();
			JLabel warning = visible(root, JLabel.class).stream().filter(label -> !healthy.contains(label))
				.findFirst().orElseThrow();
			assertTrue(showsValue(root, "9 gp"));
			button(root, "Stats").doClick(0);
			assertTrue(visible(root, JLabel.class).contains(warning));

			panel.showSession(SessionViews.of(SessionView.Phase.RECONNECT_REQUIRED, SessionView.Outcome.LOGGED_OUT));
			SidebarFixture.connect(panel);
			button(root, "Trade").doClick(0);
			assertFalse(shows(root, "Water rune"));
			assertFalse(visible(root, JLabel.class).contains(warning));
		});
	}

	private static void checkRemedies(QfaPanel panel, Remedy... expected)
	{
		List<Remedy> shown = new ArrayList<>();
		List<Remedy> pressed = new ArrayList<>();
		panel.setRemedyAction(pressed::add);
		for (AbstractButton button : visible(panel.getWrappedPanel(), AbstractButton.class))
		{
			for (Remedy remedy : Remedy.values())
			{
				if (remedy.label.equals(button.getText()))
				{
					shown.add(remedy);
					button.doClick(0);
				}
			}
		}
		assertEquals(List.of(expected), shown);
		assertEquals("each action must match its label", shown, pressed);
	}

	private static SellGuidance sale(String name, long units, int activeBuys, Integer price)
	{
		return new Gson().fromJson("{\"name\":\"" + name + "\",\"units\":" + units
			+ ",\"active_buy_offers\":" + activeBuys + ",\"sell\":" + price + "}", SellGuidance.class);
	}
}
