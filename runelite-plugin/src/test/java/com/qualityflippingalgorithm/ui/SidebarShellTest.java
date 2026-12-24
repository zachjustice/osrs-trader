package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.SidebarFixture.DEVICE;
import static com.qualityflippingalgorithm.ui.SidebarFixture.button;
import static com.qualityflippingalgorithm.ui.SidebarFixture.layout;
import static com.qualityflippingalgorithm.ui.SidebarFixture.shows;
import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.auth.PluginIdentity;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.SessionView.Outcome;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.auth.SessionViews;
import java.awt.Container;
import java.util.ArrayList;
import java.util.List;
import javax.swing.AbstractButton;
import javax.swing.JScrollPane;
import javax.swing.JTextField;
import javax.swing.SwingUtilities;
import org.junit.Test;

/** The controls and figures the player can actually reach, including outside the scroll pane. */
public class SidebarShellTest
{
	@Test
	public void navigationAndAccountControlsStayInReachWhenTradeScrolls() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = populated();
			Container root = panel.getWrappedPanel();
			int[] logouts = {0};
			panel.setSessionActions(new ConnectionCardTest.RecordingActions()
			{
				@Override public void logout() { logouts[0]++; }
			});
			assertTrue(shows(root, "Nature rune"));
			assertFalse(shows(root, "Op Alpha"));

			// A short client window forces scrolling even with secondary figures collapsed.
			root.setSize(242, 180);
			layout(root);
			AbstractButton tab = button(root, "Stats");
			int y = SwingUtilities.convertPoint(tab, 0, 0, root).y;
			JScrollPane scroll = visible(root, JScrollPane.class).get(0);
			scroll.getVerticalScrollBar().setValue(100);
			assertTrue(scroll.getViewport().getViewPosition().y > 0);
			assertEquals(y, SwingUtilities.convertPoint(tab, 0, 0, root).y);
			assertTrue(y >= 0 && y + tab.getHeight() <= root.getHeight());

			button(root, "Zezima").doClick(0);
			assertTrue(shows(root, "Op Alpha"));
			assertTrue(shows(root, "6f1c1a3e"));
			button(root, ConnectionCard.Action.LOG_OUT.label).doClick(0);
			assertEquals(1, logouts[0]);
			button(root, "Trade").doClick(0);
			assertTrue(shows(root, "Nature rune"));
		});
	}

	@Test
	public void sameNameWithADifferentIdClearsBothPagesAndNotices() throws Exception
	{
		CharacterDetection other = new Gson().fromJson("{\"outcome\":\"assigned\",\"character\":{"
			+ "\"character_id\":\"another-character\",\"display_label\":\"Zezima\"}}", CharacterDetection.class);
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = populated();
			Container root = panel.getWrappedPanel();
			panel.showUnresolvedEvidence(137);
			assertTrue(shows(root, "137"));
			button(root, "Stats").doClick(0);
			assertTrue(shows(root, "7,321"));
			SidebarFixture.connect(panel);
			assertTrue("a repeat detection keeps the selected page and figures", shows(root, "7,321"));

			panel.showCharacter(other);
			button(root, "Trade").doClick(0);
			assertFalse(shows(root, "Nature rune"));
			assertFalse(shows(root, "137"));
			button(root, "Stats").doClick(0);
			assertFalse(shows(root, "7,321"));
		});
	}

	@Test
	public void sameBindingRenewsInPlaceButAPauseOrDeviceChangeRetiresPersonalData() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			for (SessionView replacement : List.of(
				SessionViews.bound(Phase.PAUSED, "Op Alpha", PluginIdentity.AccountStatus.PENDING, DEVICE, null),
				SessionViews.bound(Phase.CONNECTED, "Other", PluginIdentity.AccountStatus.ACTIVE, "device-b", null),
				SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.LOGGED_OUT)))
			{
				QfaPanel panel = populated();
				Container root = panel.getWrappedPanel();
				panel.showSession(SessionViews.renewing(Phase.RESUMING, Outcome.NONE));
				assertTrue(shows(root, "Nature rune"));
				panel.showSession(SessionViews.renewing(Phase.UNREACHABLE, Outcome.NONE));
				assertTrue(shows(root, "Nature rune"));
				button(root, "Zezima").doClick(0);
				button(root, ConnectionCard.Action.CHECK_AGAIN.label);
				panel.showSession(replacement);
				assertFalse(shows(root, "Zezima"));
				SidebarFixture.connect(panel);
				button(root, "Trade").doClick(0);
				assertFalse(shows(root, "Nature rune"));
				button(root, "Stats").doClick(0);
				assertFalse(shows(root, "7,321"));
			}
		});
	}

	@Test
	public void pendingConfirmationReplacesPersonalPagesAndUsesTheServerPath() throws Exception
	{
		CharacterDetection confirmation = ConnectionCardTest.detection("character-detection-response-confirmation.json");
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = populated();
			Container root = panel.getWrappedPanel();
			List<String> opened = new ArrayList<>();
			panel.setSessionActions(new ConnectionCardTest.RecordingActions()
			{
				@Override public void openWebsite(String path) { opened.add(path); }
			});
			panel.showCharacter(confirmation);
			assertFalse(shows(root, "Nature rune"));
			assertFalse(shows(root, "Zezima"));
			button(root, ConnectionCard.Action.CONFIRM_CHARACTER.label).doClick(0);
			assertEquals(List.of(confirmation.websitePath()), opened);

			SidebarFixture.connect(panel);
			assertFalse(shows(root, "Nature rune"));
			button(root, "Stats").doClick(0);
			assertFalse(shows(root, "7,321"));
		});
	}

	@Test
	public void approvalLinkAndActionsAreLimitedToTheirOwnPhase() throws Exception
	{
		String url = "https://flip.example/api/auth/authorize?response_type=code";
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = new QfaPanel(() -> {}, range -> {}, tier -> {});
			Container root = panel.getWrappedPanel();
			List<String> requests = new ArrayList<>();
			panel.setSessionActions(new ConnectionCardTest.RecordingActions()
			{
				@Override public void connect() { requests.add("connect"); }
				@Override public void cancel() { requests.add("cancel"); }
				@Override public void keepDevice() { requests.add("keep"); }
			});
			panel.showSession(SessionViews.noOrigin());
			assertTrue(visible(root, AbstractButton.class).stream()
				.noneMatch(button -> button.getText() != null && !button.getText().isEmpty()));
			panel.showSession(SessionViews.of(Phase.DISCONNECTED, Outcome.NONE));
			button(root, ConnectionCard.Action.CONNECT.label).doClick(0);
			panel.showSession(SessionViews.awaiting(url));
			JTextField field = visible(root, JTextField.class).get(0);
			assertEquals(url, field.getText());
			assertFalse(field.isEditable());
			button(root, ConnectionCard.Action.CANCEL.label).doClick(0);
			panel.showSession(SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.CANCELLED));
			assertTrue(field.getText().isEmpty());
			assertTrue(visible(root, JTextField.class).isEmpty());
			button(root, ConnectionCard.Action.RECONNECT.label).doClick(0);
			panel.showSession(SessionViews.bound(Phase.DEVICE_CHANGED, "Op Alpha",
				PluginIdentity.AccountStatus.ACTIVE, DEVICE, "previous"));
			button(root, ConnectionCard.Action.KEEP_DEVICE.label).doClick(0);
			assertEquals(List.of("connect", "cancel", "connect", "keep"), requests);
		});
	}

	private static QfaPanel populated()
	{
		QfaPanel panel = new QfaPanel(() -> {}, range -> {}, tier -> {});
		SidebarFixture.connect(panel);
		panel.showCandidate(new Gson().fromJson("{\"item_id\":561,\"name\":\"Nature rune\","
			+ "\"buy\":158,\"sell\":167,\"qty\":1232,\"net_unit\":7.2}", ShortlistItem.class));
		panel.showStats(StatsWindow.H1, new StatsView(7321, 7, 130000));
		return panel;
	}
}
