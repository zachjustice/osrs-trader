package com.qualityflippingalgorithm.ui;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.api.CharacterAccess;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.auth.PluginIdentity.AccountStatus;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.SessionView.Outcome;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.auth.SessionViews;
import com.qualityflippingalgorithm.ui.ConnectionCard.Action;
import com.qualityflippingalgorithm.ui.ConnectionCard.Content;
import com.google.gson.Gson;
import java.awt.Container;
import java.awt.Rectangle;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.time.Instant;
import java.util.List;
import javax.swing.JLabel;
import javax.swing.SwingUtilities;
import org.junit.Test;

/** What the Sidebar's session card says and offers in each state. */
public class ConnectionCardTest
{
	private static final String DEVICE = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";
	private static final String OLD_DEVICE = "0b9e5d1c-3f2a-4c7d-8e61-5a4b3c2d1e0f";

	@Test
	public void beforeTheSessionHasAnOriginTheCardHasNoActions()
	{
		Content content = ConnectionCard.describe(SessionViews.noOrigin());
		assertTrue(content.visible);
		assertTrue("Connect cannot work without an origin", content.actions.isEmpty());
	}

	@Test
	public void disconnectedOffersConnect()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.DISCONNECTED, Outcome.NONE));
		assertEquals(List.of(Action.CONNECT), content.actions);
		assertNull(content.account);
	}

	@Test
	public void pendingApprovalOffersCancelAndTheCopyableUrl()
	{
		Content content = ConnectionCard.describe(SessionViews.awaiting("https://flip.example/api/auth/authorize?x=1"));
		assertEquals(List.of(Action.CANCEL), content.actions);
		assertEquals("https://flip.example/api/auth/authorize?x=1", content.copyableUrl);
		assertFalse("the URL is in its own field, not the text", content.body.contains("authorize"));
		assertEquals(List.of(Action.CANCEL),
			ConnectionCard.describe(SessionViews.of(Phase.FINISHING, Outcome.NONE)).actions);
	}

	@Test
	public void pendingApprovalWithoutAUrlStillOffersCancel()
	{
		Content content = ConnectionCard.describe(SessionViews.awaiting(null));
		assertNull(content.copyableUrl);
		assertEquals(List.of(Action.CANCEL), content.actions);
	}

	@Test
	public void resumingNeedsNoBrowserAndOffersNoAction()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.RESUMING, Outcome.NONE));
		assertEquals(List.of(), content.actions);
		assertNull(content.copyableUrl);
	}

	@Test
	public void anUnreachableSavedConnectionOffersCheckAgainBeforeTheBrowser()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.UNREACHABLE, Outcome.NONE));
		assertEquals(List.of(Action.CHECK_AGAIN, Action.LOG_OUT), content.actions);
	}

	@Test
	public void aProtocolFailureOffersRecheckAndLogout()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.UNREACHABLE, Outcome.PROTOCOL_FAILED));
		assertEquals(List.of(Action.CHECK_AGAIN, Action.LOG_OUT), content.actions);
	}

	@Test
	public void anIncompatibleServerOffersRecheckAndLogout()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.UNREACHABLE, Outcome.INCOMPATIBLE_SERVER));
		assertEquals(List.of(Action.CHECK_AGAIN, Action.LOG_OUT), content.actions);
	}

	@Test
	public void aRefusedRenewalKeepsTheAccountOnScreenAndOffersReconnect()
	{
		Content content = ConnectionCard.describe(SessionViews.renewing(Phase.UNREACHABLE, Outcome.AUTHENTICATION_FAILED));
		assertEquals("Op", content.account);
		assertEquals(List.of(Action.CHECK_AGAIN, Action.RECONNECT, Action.LOG_OUT), content.actions);
	}

	@Test
	public void anInterruptedRecoveryRefusalIsToldApartFromATemporaryFailure()
	{
		Content refused = ConnectionCard.describe(SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.RECOVERY_INTERRUPTED));
		assertEquals(List.of(Action.RECONNECT, Action.START_OVER), refused.actions);

		String problem = "The saved connection could not be read or written.";
		Content storage = ConnectionCard.describe(SessionViews.storageFailed(Phase.UNREACHABLE, problem));
		assertTrue(storage.body, storage.body.startsWith(problem) && storage.body.contains("kept"));
		assertEquals("a failed write keeps the connection to check again",
			List.of(Action.CHECK_AGAIN, Action.LOG_OUT), storage.actions);
	}

	@Test
	public void aStorageFailureSaysWhatToDo()
	{
		String problem = "The connections folder is not private to you. Delete it, then reconnect.";
		Content reconnect = ConnectionCard.describe(SessionViews.storageFailed(Phase.RECONNECT_REQUIRED, problem));
		assertTrue(reconnect.body, reconnect.body.endsWith(problem));
		assertEquals(List.of(Action.RECONNECT, Action.START_OVER), reconnect.actions);
		Content connected = ConnectionCard.describe(SessionViews.storageFailed(Phase.CONNECTED, problem));
		assertEquals(List.of(Action.LOG_OUT), connected.actions);
		Content unexplained = ConnectionCard.describe(SessionViews.storageFailed(Phase.RECONNECT_REQUIRED, null));
		assertFalse(unexplained.body, unexplained.body.contains("null"));
	}

	@Test
	public void connectedShowsTheAccountAndLinkedDevice()
	{
		Content content = ConnectionCard.describe(
			SessionViews.bound(Phase.CONNECTED, "Op Alpha", AccountStatus.ACTIVE, DEVICE, null));
		assertEquals("Op Alpha", content.account);
		assertEquals("6f1c1a3e", content.device);
		assertEquals(List.of(Action.LOG_OUT), content.actions);
		assertEquals("Your Account", ConnectionCard.describe(
			SessionViews.bound(Phase.CONNECTED, "", AccountStatus.ACTIVE, DEVICE, null)).account);
	}

	@Test
	public void aDeviceChangeOffersAnExplicitChoice()
	{
		Content content = ConnectionCard.describe(
			SessionViews.bound(Phase.DEVICE_CHANGED, "Op", AccountStatus.ACTIVE, DEVICE, OLD_DEVICE));
		assertEquals(List.of(Action.USE_NEW_DEVICE, Action.KEEP_DEVICE, Action.LOG_OUT), content.actions);
		assertTrue(content.body.contains("0b9e5d1c"));
		assertEquals("6f1c1a3e", content.device);
	}

	@Test
	public void pausedSaysWhyAndOffersCheckAgain()
	{
		String pending = ConnectionCard.describe(
			SessionViews.bound(Phase.PAUSED, "Op", AccountStatus.PENDING, DEVICE, null)).body;
		String disabled = ConnectionCard.describe(
			SessionViews.bound(Phase.PAUSED, "Op", AccountStatus.DISABLED, DEVICE, null)).body;
		String refused = ConnectionCard.describe(
			SessionViews.bound(Phase.PAUSED, "Op", AccountStatus.ACTIVE, DEVICE, null)).body;
		assertNotEquals(pending, disabled);
		assertNotEquals(disabled, refused);
		assertEquals(List.of(Action.CHECK_AGAIN, Action.RECONNECT, Action.LOG_OUT), ConnectionCard.describe(
			SessionViews.bound(Phase.PAUSED, "Op", AccountStatus.PENDING, DEVICE, null)).actions);
	}

	@Test
	public void reconnectRequiredOffersOneBrowserApproval()
	{
		for (Outcome outcome : new Outcome[] {Outcome.NONE, Outcome.EXPIRED, Outcome.SIGNED_OUT, Outcome.DEVICE_KEPT})
		{
			Content content = ConnectionCard.describe(SessionViews.of(Phase.RECONNECT_REQUIRED, outcome));
			assertEquals(List.of(Action.RECONNECT, Action.START_OVER), content.actions);
		}
	}

	@Test
	public void loggedOutOffersReconnectAndAnUnconfirmedLogoutPointsToTheWebsite()
	{
		Content done = ConnectionCard.describe(SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.LOGGED_OUT));
		assertEquals(List.of(Action.RECONNECT, Action.START_OVER), done.actions);
		Content unconfirmed = ConnectionCard.describe(
			SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.LOGOUT_UNCONFIRMED));
		assertTrue(unconfirmed.body, unconfirmed.body.contains("on this computer"));
		assertTrue(unconfirmed.body, unconfirmed.body.contains("did not confirm"));
		assertTrue(unconfirmed.body, unconfirmed.body.contains("Revoke this Linked device under Devices on the website"));
		assertNotEquals(done.body, unconfirmed.body);
	}

	@Test
	public void recoveryGuidanceAndItsTooltipClearTogetherWhenResolved() throws Exception
	{
		CharacterDetection assigned = detection("character-detection-response.json");
		SwingUtilities.invokeAndWait(() -> {
			ConnectionCard card = new ConnectionCard();
			String problem = "Read denied <home> & private directory";
			card.show(SessionViews.storageFailed(Phase.UNREACHABLE, problem));
			JLabel body = SidebarFixture.visible(card, JLabel.class).stream()
				.filter(label -> label.getAccessibleContext().getAccessibleName() != null
					&& label.getAccessibleContext().getAccessibleName().startsWith(problem))
				.findFirst().orElseThrow(() -> new AssertionError("the storage problem is literal text"));
			List<SessionView> snapshots = List.of(
				SessionViews.noOrigin(),
				SessionViews.awaiting(null), SessionViews.awaiting("https://flip.example/approve"),
				SessionViews.of(Phase.FINISHING, Outcome.NONE), SessionViews.of(Phase.RESUMING, Outcome.NONE),
				SessionViews.of(Phase.UNREACHABLE, Outcome.NONE),
				SessionViews.of(Phase.UNREACHABLE, Outcome.PROTOCOL_FAILED),
				SessionViews.of(Phase.UNREACHABLE, Outcome.INCOMPATIBLE_SERVER),
				SessionViews.of(Phase.UNREACHABLE, Outcome.AUTHENTICATION_FAILED),
				SessionViews.storageFailed(Phase.UNREACHABLE, problem),
				SessionViews.storageFailed(Phase.CONNECTED, "Write denied"),
				SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null),
				SessionViews.bound(Phase.DEVICE_CHANGED, "Op", AccountStatus.ACTIVE, DEVICE, OLD_DEVICE),
				SessionViews.bound(Phase.PAUSED, "Op", AccountStatus.PENDING, DEVICE, null),
				SessionViews.bound(Phase.PAUSED, "Op", AccountStatus.DISABLED, DEVICE, null),
				SessionViews.of(Phase.STOPPED, Outcome.NONE),
				SessionViews.of(Phase.DISCONNECTED, Outcome.LOGOUT_UNCONFIRMED),
				SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.SIGNED_OUT));
			for (SessionView view : snapshots)
			{
				card.show(view);
				assertTrue(view.toString(), SidebarFixture.visible(card, JLabel.class).contains(body));
				String explanation = body.getAccessibleContext().getAccessibleName();
				assertFalse(view.toString(), explanation.isBlank());
				JLabel tip = new JLabel(body.getToolTipText());
				assertEquals(view.toString(), explanation, tip.getAccessibleContext().getAccessibleName());
			}

			card.show(SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null));
			card.showCharacter(assigned);
			card.showAccess(access("paid", null, null, null, 3));
			assertFalse("no remaining account notice", body.isVisible());
			assertNull("no previous explanation on hover", body.getToolTipText());
		});
	}

	@Test
	public void aConnectedCardNamesTheAccountTheDeviceAndTheAssignedCharacter() throws Exception
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		Content content = ConnectionCard.describe(connected, detection("character-detection-response.json"));
		assertEquals("Op", content.account);
		assertEquals("6f1c1a3e", content.device);
		assertEquals("Zezima", content.character);
		assertTrue(content.body, content.body != null && content.body.contains("0 out of 100"));

		ConnectionCard card = new ConnectionCard();
		card.show(connected);
		assertFalse("no Character is named before the server answers", texts(card).contains("Character"));
		card.showCharacter(detection("character-detection-response.json"));
		assertTrue(texts(card).toString(), texts(card).containsAll(List.of("Op", "Linked device", "6f1c1a3e", "Character", "Zezima")));
		card.showCharacter(null);
		assertFalse(texts(card).contains("Character"));
	}

	@Test
	public void identificationKeepsTheAccountAndUnsupportedModeAllowsLogout()
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		Content pending = ConnectionCard.describe(connected, null, ConnectionCard.Context.IDENTIFICATION_PENDING);
		assertEquals("Op", pending.account);
		assertEquals("6f1c1a3e", pending.device);

		Content unsupported = ConnectionCard.describe(connected, null, ConnectionCard.Context.UNSUPPORTED_MODE);
		assertEquals(List.of(Action.LOG_OUT), unsupported.actions);
	}

	@Test
	public void characterActionsReflectConfirmationCapacityAndCooldown() throws Exception
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		Content confirmation = ConnectionCard.describe(connected,
			detection("character-detection-response-confirmation.json"));
		assertEquals("the website action comes first, then the check, and the session control stays",
			List.of(Action.CONFIRM_CHARACTER, Action.CHECK_CHARACTER, Action.LOG_OUT), confirmation.actions);

		Content inactive = ConnectionCard.describe(connected, detection("character-detection-response-inactive.json"));
		assertEquals("Unnamed character", inactive.character);
		assertEquals("the remedy comes first, then the check, and the session control stays",
			List.of(Action.UPGRADE, Action.MANAGE_CHARACTERS, Action.CHECK_CHARACTER, Action.LOG_OUT), inactive.actions);

		Content cooldown = ConnectionCard.describe(connected, detection("character-detection-response-cooldown.json"));
		assertEquals("Alt Operator", cooldown.character);
		assertTrue("the note names the deadline: " + cooldown.body,
			cooldown.body.contains("This slot can be reassigned on " + AccessGuide.DATE.format(Instant.ofEpochMilli(1_789_865_000_000L))));
		assertEquals(List.of(Action.UPGRADE, Action.MANAGE_CHARACTERS, Action.CHECK_CHARACTER, Action.LOG_OUT),
			cooldown.actions);

		CharacterDetection assigned = detection("character-detection-response.json");
		Content paid = ConnectionCard.describe(connected, assigned, access("paid", null, null, null, 1),
			ConnectionCard.Context.RESOLVED);
		assertNull("paid access clears the free count", paid.body);
		assertEquals(List.of(Action.LOG_OUT), paid.actions);
	}

	@Test
	public void everyConnectionActionFitsTheSidebarWidth() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			ConnectionCard card = new ConnectionCard();
			card.show(SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null));
			try
			{
				card.showCharacter(detection("character-detection-response.json"));
				for (String notice : new String[] {null, notice("payment_failed", null)})
				{
					card.showAccess(access("inactive", "no_capacity", null, notice, 3));
					card.setSize(205, card.getPreferredSize().height);
					layoutTree(card);
					assertEquals(4, buttons(card).size());
					for (javax.swing.JButton button : buttons(card))
					{
						Rectangle bounds = SwingUtilities.convertRectangle(button.getParent(), button.getBounds(), card);
						assertTrue(button.getText(), bounds.x >= 0 && bounds.x + bounds.width <= card.getWidth());
						assertTrue(button.getText(), bounds.width >= button.getPreferredSize().width);
						assertTrue(button.getText(), bounds.height > 0);
					}
				}
			}
			catch (IOException e)
			{
				throw new AssertionError(e);
			}
		});
	}

	private static void layoutTree(Container container)
	{
		container.doLayout();
		for (java.awt.Component child : container.getComponents())
		{
			if (child instanceof Container)
			{
				layoutTree((Container) child);
			}
		}
	}

	/**
	 * Every access and billing state the card can show, with the remedy it
	 * offers first; a later answer replaces what detection said.
	 */
	@Test
	public void everyAccessStateNotesItsStateAndOffersItsFirstRemedy() throws Exception
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		CharacterDetection detected = detection("character-detection-response.json");
		long deadline = 1_802_592_000_000L;
		String date = AccessGuide.DATE.format(Instant.ofEpochMilli(deadline));
		String time = AccessGuide.TIME.format(Instant.ofEpochMilli(deadline));
		Object[][] cases = {
			{access("inactive", "no_capacity", null, null, 3), "All 3 character slots are in use.", Action.UPGRADE},
			{access("inactive", "no_capacity", null, null, 1), "Your one character slot is in use.", Action.UPGRADE},
			{access("inactive", "cooldown", deadline, null, 3), "This slot can be reassigned on " + date, Action.UPGRADE},
			{access("inactive", "unassigned", null, null, 3), "A character slot is open.", Action.MANAGE_CHARACTERS},
			{access("inactive", "no_capacity", null, notice("payment_pending", null), 3), "All 3 character slots are in use. Stripe is confirming an Account payment.", Action.MANAGE_CHARACTERS},
			{access("inactive", "no_capacity", null, notice("payment_failed", null), 3), "All 3 character slots are in use. Your last Account payment did not go through", Action.FIX_PAYMENT},
			{access("inactive", "no_capacity", null, null, 7), "All 7 character slots are in use.", Action.MANAGE_CHARACTERS},
			{access("inactive", "cooldown", deadline, null, 7), "This slot can be reassigned on " + date, Action.MANAGE_CHARACTERS},
			{access("inactive", "no_capacity", null, notice("renewal_grace", deadline), 3), "by " + time, Action.FIX_PAYMENT},
			{access("free", null, null, null, 1), "99 out of 100", null},
			{access("free_exhausted", null, null, null, 1), "You used all 100 free recommendations", Action.UPGRADE},
			{access("free_exhausted", null, null, notice("payment_pending", null), 1), "Stripe is confirming your payment", null},
			{access("paid", null, null, notice("payment_pending", null), 3), "Your advice continues while Stripe confirms it.", null},
			{access("paid", null, null, notice("payment_failed", null), 3), "did not go through", Action.FIX_PAYMENT},
			{access("paid", null, null, notice("renewal_grace", deadline), 3), "Advice continues until " + time, Action.FIX_PAYMENT},
			{access("free", null, null, notice("payment_failed", null), 1), "did not go through", Action.FIX_PAYMENT},
		};
		for (Object[] c : cases)
		{
			CharacterAccess access = (CharacterAccess) c[0];
			Content content = ConnectionCard.describe(connected, detected, access, ConnectionCard.Context.RESOLVED);
			String label = access.state() + "/" + access.reason() + "/" + access.notice();
			assertTrue(label + ": " + content.body, content.body != null && content.body.contains((String) c[1]));
			List<Action> want;
			if (access.inactive())
			{
				want = c[2] == Action.FIX_PAYMENT
					? List.of(Action.FIX_PAYMENT, Action.MANAGE_CHARACTERS, Action.CHECK_CHARACTER, Action.LOG_OUT)
					: c[2] == Action.UPGRADE
						? List.of(Action.UPGRADE, Action.MANAGE_CHARACTERS, Action.CHECK_CHARACTER, Action.LOG_OUT)
						: List.of(Action.MANAGE_CHARACTERS, Action.CHECK_CHARACTER, Action.LOG_OUT);
			}
			else
			{
				want = c[2] == null ? List.of(Action.LOG_OUT) : List.of((Action) c[2], Action.LOG_OUT);
			}
			assertEquals(label, want, content.actions);
		}

		// The card's own button opens the remedy the note names.
		ConnectionCard card = new ConnectionCard();
		List<AccessGuide.Remedy> opened = new java.util.ArrayList<>();
		card.setActions(new RecordingActions()
		{
			@Override
			public void openRemedy(AccessGuide.Remedy remedy)
			{
				opened.add(remedy);
			}
		});
		card.show(connected);
		card.showCharacter(detected);
		card.showAccess(access("paid", null, null, notice("renewal_grace", deadline), 3));
		press(card, "Fix payment");
		card.showAccess(access("inactive", "cooldown", deadline, null, 3));
		press(card, "Upgrade");
		assertEquals(List.of(AccessGuide.Remedy.FIX_PAYMENT, AccessGuide.Remedy.UPGRADE), opened);
		card.showAccess(access("free", null, null, null, 1));
		assertFalse("usable access offers no remedy", buttonLabels(card).contains("Upgrade"));
	}

	/**
	 * The card asks again for the logged-in Character while it needs a
	 * website change, and drops the question once the answer is usable.
	 */
	@Test
	public void checkCharacterAsksAgainUntilTheCharacterIsUsable() throws Exception
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		ConnectionCard card = new ConnectionCard();
		int[] refreshed = {0};
		card.setActions(new RecordingActions()
		{
			@Override
			public void refreshCharacter()
			{
				refreshed[0]++;
			}
		});
		card.show(connected);
		card.showCharacter(detection("character-detection-response-confirmation.json"));
		press(card, "Check character");
		card.showCharacter(detection("character-detection-response-inactive.json"));
		press(card, "Check character");
		assertEquals(2, refreshed[0]);

		card.showCharacter(detection("character-detection-response.json"));
		assertFalse("usable access needs no check", buttonLabels(card).contains("Check character"));
		card.showAccess(access("inactive", "unassigned", null, null, 3));
		assertTrue("a later answer that ends access offers it again", buttonLabels(card).contains("Check character"));
	}

	/** An answer about another Character than the one the card names is not shown on it. */
	@Test
	public void anotherCharactersAccessNeverReachesTheCard() throws Exception
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		CharacterAccess other = new Gson().fromJson("{\"character_id\":\"someone-else\",\"display_label\":\"X\","
			+ "\"access\":\"no_capacity\",\"slot_capacity\":3,\"access_decision\":{\"state\":\"inactive\","
			+ "\"reason\":\"no_capacity\",\"reassignment_deadline_ms\":null},\"billing_notice\":null,\"allowance\":null}",
			CharacterDetection.Character.class).currentAccess();
		Content content = ConnectionCard.describe(connected, detection("character-detection-response.json"), other,
			ConnectionCard.Context.RESOLVED);
		assertEquals(null, content.body);
		assertEquals(List.of(Action.LOG_OUT), content.actions);
	}

	/** The detected fixture Character's access in one state. */
	static CharacterAccess access(String state, String reason, Long deadline, String notice, int capacity)
	{
		return new Gson().fromJson("{\"character_id\":\"3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93\",\"display_label\":\"Zezima\","
			+ "\"access\":\"active\",\"slot_capacity\":" + capacity + ",\"access_decision\":{\"state\":\"" + state + "\","
			+ "\"reason\":" + (reason == null ? "null" : "\"" + reason + "\"") + ",\"reassignment_deadline_ms\":" + deadline + "},"
			+ "\"billing_notice\":" + (notice == null ? "null" : notice) + ",\"allowance\":"
			+ ("free_exhausted".equals(state) ? "{\"uses\":100,\"limit\":100,\"window_end_ms\":1802592000000}"
				: "free".equals(state) ? "{\"uses\":99,\"limit\":100,\"window_end_ms\":1802592000000}" : "null") + "}",
			CharacterDetection.Character.class).currentAccess();
	}

	static String notice(String kind, Long deadline)
	{
		return "{\"kind\":\"" + kind + "\",\"deadline_ms\":" + deadline + "}";
	}

	@Test
	public void aCharacterIsNamedOnlyBesideTheConnectedAccount() throws Exception
	{
		CharacterDetection assigned = detection("character-detection-response.json");
		for (Phase phase : Phase.values())
		{
			if (phase == Phase.CONNECTED)
			{
				continue;
			}
			Content content = ConnectionCard.describe(
				SessionViews.bound(phase, "Op", AccountStatus.ACTIVE, DEVICE, OLD_DEVICE), assigned);
			assertNull(phase.toString(), content.character);
		}
	}

	/** Card actions that do nothing unless a test overrides one. */
	static class RecordingActions implements ConnectionCard.Actions
	{
		@Override public void connect() { }
		@Override public void cancel() { }
		@Override public void acceptDeviceChange() { }
		@Override public void keepDevice() { }
		@Override public void recheck() { }
		@Override public void logout() { }
		@Override public void startOver() { }
		@Override public void openWebsite(String path) { }
		@Override public void openRemedy(AccessGuide.Remedy remedy) { }
		@Override public void refreshCharacter() { }
	}

	private static List<javax.swing.JButton> buttons(java.awt.Container container)
	{
		List<javax.swing.JButton> out = new java.util.ArrayList<>();
		for (java.awt.Component child : container.getComponents())
		{
			if (child instanceof javax.swing.JButton && child.isVisible())
			{
				out.add((javax.swing.JButton) child);
			}
			else if (child instanceof java.awt.Container && child.isVisible())
			{
				out.addAll(buttons((java.awt.Container) child));
			}
		}
		return out;
	}

	private static List<String> buttonLabels(ConnectionCard card)
	{
		List<String> out = new java.util.ArrayList<>();
		buttons(card).forEach(button -> out.add(button.getText()));
		return out;
	}

	private static void press(ConnectionCard card, String label)
	{
		for (javax.swing.JButton button : buttons(card))
		{
			if (button.getText().equals(label))
			{
				button.doClick();
				return;
			}
		}
		throw new AssertionError("no " + label + " button: " + buttonLabels(card));
	}

	static CharacterDetection detection(String fixture) throws IOException
	{
		try (InputStream in = ConnectionCardTest.class.getResourceAsStream("/contract/" + fixture))
		{
			return new Gson().fromJson(new String(in.readAllBytes(), StandardCharsets.UTF_8), CharacterDetection.class);
		}
	}

	/** Every visible label's text on the card, HTML stripped. */
	private static List<String> texts(java.awt.Container container)
	{
		List<String> out = new java.util.ArrayList<>();
		for (java.awt.Component child : container.getComponents())
		{
			if (!child.isVisible())
			{
				continue;
			}
			if (child instanceof JLabel)
			{
				out.add(((JLabel) child).getText().replaceAll("<[^>]*>", ""));
			}
			else if (child instanceof java.awt.Container)
			{
				out.addAll(texts((java.awt.Container) child));
			}
		}
		return out;
	}

	@Test
	public void serverTextIsEscapedSoItCannotBecomeHtml()
	{
		assertEquals("&lt;html&gt;&lt;img src=x&gt; &amp; &quot;", PanelTheme.escape("<html><img src=x> & \""));
	}
}
