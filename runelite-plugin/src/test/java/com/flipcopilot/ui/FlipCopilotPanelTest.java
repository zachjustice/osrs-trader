package com.flipcopilot.ui;

import com.flipcopilot.api.ShortlistItem;
import com.google.gson.Gson;
import java.lang.reflect.Field;
import javax.swing.JLabel;
import org.junit.Test;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

public class FlipCopilotPanelTest
{
	@Test
	public void personalOutageSurvivesAViewingItemRerenderAndHasPersonalHelp() throws Exception
	{
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		ShortlistItem item = new Gson().fromJson(
			"{\"item_id\":554,\"name\":\"Fire rune\",\"buy\":100,\"sell\":110,\"qty\":10,\"net_unit\":8}",
			ShortlistItem.class);
		panel.showCandidate(item);
		panel.showPersonalUnreachable();
		panel.showViewingCandidate(item);
		JLabel notice = (JLabel) field(panel, "offlineNotice");
		assertTrue(notice.isVisible());
		assertTrue(notice.getToolTipText().contains("Account server"));
		assertFalse(notice.getToolTipText().contains("flip web"));
		panel.clearPersonalUnreachable();
		assertFalse(notice.isVisible());
	}

	@Test
	public void quoteOutageSurvivesAHealthyRecommendationAndClearsOnQuoteRecovery() throws Exception
	{
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		JLabel notice = (JLabel) field(panel, "offlineNotice");
		panel.showQuoteUnreachable();
		panel.clearPersonalUnreachable();
		assertTrue("a successful recommendations poll cannot clear a Quote outage", notice.isVisible());
		panel.clearQuoteUnreachable();
		assertFalse("the recovered Quote clears its own outage", notice.isVisible());
	}

	@Test
	public void theCharacterNoticeNamesTheAccountAsTextAndHasNoControl() throws Exception
	{
		FlipCopilotPanel panel = new FlipCopilotPanel(() -> { }, window -> { }, tier -> { });
		JLabel notice = (JLabel) field(panel, "characterNotice");
		assertFalse(notice.isVisible());

		panel.showCharacterMismatch("Op <b>Alpha</b>");

		assertTrue(notice.isVisible());
		assertTrue("the name is shown as text, never as markup",
			notice.getText().contains("<i>Op &lt;b&gt;Alpha&lt;/b&gt;</i>"));
		assertTrue(notice.getText().contains(". Log out and connect the Account for this character."));
		assertTrue(notice.getText().contains("This character isn't linked to "));
		panel.showCharacterMismatch(null);
		assertFalse(notice.isVisible());
	}

	private static Object field(Object target, String name) throws Exception
	{
		Field field = target.getClass().getDeclaredField(name);
		field.setAccessible(true);
		return field.get(target);
	}
}
