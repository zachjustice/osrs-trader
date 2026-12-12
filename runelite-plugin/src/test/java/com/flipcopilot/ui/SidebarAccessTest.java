package com.flipcopilot.ui;

import static com.flipcopilot.ui.ConnectionCardTest.access;
import static com.flipcopilot.ui.ConnectionCardTest.notice;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.api.CharacterAccess;
import java.lang.reflect.Field;
import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.SwingUtilities;
import org.junit.Test;

/**
 * The Sidebar's message card and billing notice for every access and billing
 * state: each shows its own title and message, and each remedy button opens
 * the remedy it names. Upgrading is never the only way out, a pending payment
 * never offers a second one, and grace keeps advice beside its deadline.
 */
public class SidebarAccessTest
{
	private static final long DEADLINE = 1_802_592_000_000L;

	@Test
	public void everyInactiveStateShowsItsMessageAndRemedies() throws Exception
	{
		String date = AccessGuide.DATE.format(Instant.ofEpochMilli(DEADLINE));
		String time = AccessGuide.TIME.format(Instant.ofEpochMilli(DEADLINE));
		Object[][] cases = {
			{access("inactive", "no_capacity", null, null, 3), "Upgrade to use this character",
				"All 3 character slots are in use.", List.of("Upgrade", "Manage characters")},
			{access("inactive", "no_capacity", DEADLINE, null, 5), "Upgrade to use this character",
				"All 5 character slots are in use. A slot can be reassigned on " + date, List.of("Upgrade", "Manage characters")},
			{access("inactive", "cooldown", DEADLINE, null, 3), "Slot in cooldown",
				"This slot can be reassigned on " + date, List.of("Upgrade", "Manage characters")},
			{access("inactive", "unassigned", null, null, 3), "Assign this character",
				"A character slot is open. Assign this character to it on the website. Making it your Primary character does not assign it.",
				List.of("Manage characters")},
			{access("inactive", "no_capacity", null, notice("payment_pending", null), 3), "Character slot unavailable",
				"All 3 character slots are in use. Stripe is confirming an Account payment.", List.of("Manage characters")},
			{access("inactive", "no_capacity", null, notice("payment_failed", null), 3), "Upgrade to use this character",
				"All 3 character slots are in use. Your last Account payment did not go through.", List.of("Fix payment", "Manage characters")},
			{access("inactive", "cooldown", DEADLINE, notice("renewal_grace", DEADLINE), 3), "Slot in cooldown",
				"This slot can be reassigned on " + date + ". Fix your payment by " + time, List.of("Fix payment", "Manage characters")},
			{access("inactive", "no_capacity", null, null, 7), "Manage this character",
				"All 7 character slots are in use.", List.of("Manage characters")},
			{access("inactive", "cooldown", DEADLINE, null, 7), "Slot in cooldown",
				"This slot can be reassigned on " + date, List.of("Manage characters")},
		};
		for (Object[] c : cases)
		{
			CharacterAccess access = (CharacterAccess) c[0];
			FlipCopilotPanel panel = panel();
			List<AccessGuide.Remedy> pressed = new ArrayList<>();
			panel.setRemedyAction(pressed::add);
			SwingUtilities.invokeAndWait(() -> panel.showAccessGuide(AccessGuide.inactive(access)));
			String label = access.reason() + "/" + access.notice();
			assertEquals(label, c[1], text(panel, "messageTitle"));
			assertTrue(label + ": " + text(panel, "messageBody"), text(panel, "messageBody").contains((String) c[2]));
			assertEquals(label, c[3], remedyLabels(panel));
			for (JButton button : visibleRemedies(panel))
			{
				SwingUtilities.invokeAndWait(button::doClick);
			}
			List<String> names = new ArrayList<>();
			pressed.forEach(remedy -> names.add(remedy.label));
			assertEquals(label + ": each button opens the remedy it names", c[3], names);
		}
	}

	@Test
	public void spentAllowanceOffersUpgradeUnlessAPaymentIsPendingOrFailed() throws Exception
	{
		long reset = 1_787_359_402_000L;
		Object[][] cases = {
			{null, "Upgrade to see more", List.of("Upgrade")},
			{CharacterAccess.PAYMENT_PENDING, "Payment pending", List.of()},
			{CharacterAccess.PAYMENT_FAILED, "Upgrade to see more", List.of("Fix payment")},
		};
		for (Object[] c : cases)
		{
			FlipCopilotPanel panel = panel();
			SwingUtilities.invokeAndWait(() -> panel.showAccessGuide(AccessGuide.exhausted(reset, (String) c[0])));
			assertEquals(c[1], text(panel, "messageTitle"));
			assertTrue(text(panel, "messageBody"),
				text(panel, "messageBody").contains(AccessGuide.RESET_TIME.format(Instant.ofEpochMilli(reset))));
			assertEquals(c[2], remedyLabels(panel));
		}
	}

	@Test
	public void aBillingNoticeSitsBesideAdviceWithItsRemedy() throws Exception
	{
		FlipCopilotPanel panel = panel();
		List<AccessGuide.Remedy> pressed = new ArrayList<>();
		panel.setRemedyAction(pressed::add);
		JPanel notice = (JPanel) field(panel, "billingNotice");
		JButton button = (JButton) field(panel, "billingNoticeButton");

		SwingUtilities.invokeAndWait(() -> {
			panel.showBillingNotice(AccessGuide.notice(access("paid", null, null, notice("renewal_grace", DEADLINE), 3)));
			panel.showNoCandidates();
		});
		assertTrue("the notice stays beside the advice card", notice.isVisible());
		assertTrue(text(panel, "billingNoticeText"),
			text(panel, "billingNoticeText").contains(AccessGuide.TIME.format(Instant.ofEpochMilli(DEADLINE))));
		assertEquals("Fix payment", button.getText());
		SwingUtilities.invokeAndWait(button::doClick);
		assertEquals(List.of(AccessGuide.Remedy.FIX_PAYMENT), pressed);

		SwingUtilities.invokeAndWait(() ->
			panel.showBillingNotice(AccessGuide.notice(access("paid", null, null, notice("payment_pending", null), 3))));
		assertTrue(notice.isVisible());
		assertFalse("a pending payment offers nothing to pay twice", button.isVisible());

		SwingUtilities.invokeAndWait(() -> panel.showBillingNotice(AccessGuide.notice(access("paid", null, null, null, 3))));
		assertFalse("no notice without billing state", notice.isVisible());
	}

	private static FlipCopilotPanel panel() throws Exception
	{
		FlipCopilotPanel[] out = new FlipCopilotPanel[1];
		SwingUtilities.invokeAndWait(() -> out[0] = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { }));
		return out[0];
	}

	private static List<JButton> visibleRemedies(FlipCopilotPanel panel) throws Exception
	{
		List<JButton> out = new ArrayList<>();
		for (JButton button : (JButton[]) field(panel, "remedyButtons"))
		{
			if (button.isVisible())
			{
				out.add(button);
			}
		}
		return out;
	}

	private static List<String> remedyLabels(FlipCopilotPanel panel) throws Exception
	{
		List<String> out = new ArrayList<>();
		visibleRemedies(panel).forEach(button -> out.add(button.getText()));
		return out;
	}

	private static String text(FlipCopilotPanel panel, String name) throws Exception
	{
		return ((JLabel) field(panel, name)).getText().replaceAll("<[^>]*>", "");
	}

	private static Object field(Object target, String name) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		return field.get(target);
	}
}
