package com.flipcopilot.ui;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.api.CharacterDetection;
import com.flipcopilot.auth.PluginIdentity.AccountStatus;
import com.flipcopilot.auth.SessionView;
import com.flipcopilot.auth.SessionView.Outcome;
import com.flipcopilot.auth.SessionView.Phase;
import com.flipcopilot.auth.SessionViews;
import com.flipcopilot.ui.ConnectionCard.Action;
import com.flipcopilot.ui.ConnectionCard.Content;
import com.google.gson.Gson;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import javax.swing.JLabel;
import javax.swing.JPanel;
import org.junit.Test;

/** What the Sidebar's session card says and offers in each state. */
public class ConnectionCardTest
{
	private static final String DEVICE = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";
	private static final String OLD_DEVICE = "0b9e5d1c-3f2a-4c7d-8e61-5a4b3c2d1e0f";

	@Test
	public void noServerAddressShowsDisconnectedWithNothingToPress()
	{
		Content content = ConnectionCard.describe(SessionViews.noOrigin());
		assertTrue(content.visible);
		assertEquals("Not connected", content.title);
		assertTrue(content.body, content.body.contains("Server address"));
		assertTrue("Connect cannot work without an origin", content.actions.isEmpty());
	}

	@Test
	public void disconnectedOffersConnect()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.DISCONNECTED, Outcome.NONE));
		assertEquals("Not connected", content.title);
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
	public void pendingApprovalWithoutAUrlSaysItIsStartingAndOffersCancel()
	{
		Content content = ConnectionCard.describe(SessionViews.awaiting(null));
		assertEquals("Connecting", content.title);
		assertTrue(content.body, content.body.contains("Preparing"));
		assertNull(content.copyableUrl);
		assertEquals(List.of(Action.CANCEL), content.actions);
	}

	@Test
	public void resumingNeedsNoBrowserAndOffersNoAction()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.RESUMING, Outcome.NONE));
		assertEquals("Reconnecting", content.title);
		assertEquals(List.of(), content.actions);
		assertNull(content.copyableUrl);
	}

	@Test
	public void anUnreachableSavedConnectionOffersCheckAgainBeforeTheBrowser()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.UNREACHABLE, Outcome.NONE));
		assertEquals("Connection waiting", content.title);
		assertEquals(List.of(Action.CHECK_AGAIN, Action.LOG_OUT), content.actions);
		assertTrue(content.body.contains("kept"));
	}

	@Test
	public void aProtocolFailureExplainsTheSavedConnectionIsStillRecoverable()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.UNREACHABLE, Outcome.PROTOCOL_FAILED));
		assertEquals("Connection response not usable", content.title);
		assertTrue(content.body.contains("incomplete connection response"));
		assertTrue(content.body.contains("kept"));
		assertEquals(List.of(Action.CHECK_AGAIN, Action.LOG_OUT), content.actions);
	}

	@Test
	public void anIncompatibleServerAsksToCheckTheAddressAndVersions()
	{
		Content content = ConnectionCard.describe(SessionViews.of(Phase.UNREACHABLE, Outcome.INCOMPATIBLE_SERVER));
		assertEquals("Server refused the renewal", content.title);
		assertTrue(content.body, content.body.contains("Server address") && content.body.contains("versions"));
		assertTrue(content.body, content.body.contains("kept"));
		assertEquals(List.of(Action.CHECK_AGAIN, Action.LOG_OUT), content.actions);
	}

	@Test
	public void aRefusedRenewalKeepsTheAccountOnScreenAndOffersReconnect()
	{
		Content content = ConnectionCard.describe(SessionViews.renewing(Phase.UNREACHABLE, Outcome.AUTHENTICATION_FAILED));
		assertEquals("Server refused the connection", content.title);
		assertTrue(content.body, content.body.contains("kept"));
		assertEquals("Op", content.account);
		assertEquals(List.of(Action.CHECK_AGAIN, Action.RECONNECT, Action.LOG_OUT), content.actions);
	}

	@Test
	public void anInterruptedRecoveryRefusalIsToldApartFromATemporaryFailure()
	{
		Content refused = ConnectionCard.describe(SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.RECOVERY_INTERRUPTED));
		assertEquals("Reconnect required", refused.title);
		assertTrue(refused.body, refused.body.contains("no longer possible"));
		assertTrue(refused.body, refused.body.contains("up to 24 hours"));
		assertFalse(refused.body, refused.body.contains("time has passed"));
		assertEquals(List.of(Action.RECONNECT), refused.actions);

		Content unreachable = ConnectionCard.describe(SessionViews.of(Phase.UNREACHABLE, Outcome.NONE));
		assertFalse(unreachable.body.contains("24 hours"));
		assertEquals(List.of(Action.CHECK_AGAIN, Action.LOG_OUT), unreachable.actions);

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
		assertEquals(List.of(Action.RECONNECT), reconnect.actions);
		Content connected = ConnectionCard.describe(SessionViews.storageFailed(Phase.CONNECTED, problem));
		assertEquals("Connected", connected.title);
		assertTrue(connected.body, connected.body.startsWith("Connected until RuneLite closes."));
		assertEquals(List.of(Action.LOG_OUT), connected.actions);
		Content unexplained = ConnectionCard.describe(SessionViews.storageFailed(Phase.RECONNECT_REQUIRED, null));
		assertFalse(unexplained.body, unexplained.body.contains("null"));
	}

	@Test
	public void connectedShowsTheAccountAndLinkedDevice()
	{
		Content content = ConnectionCard.describe(
			SessionViews.bound(Phase.CONNECTED, "Op Alpha", AccountStatus.ACTIVE, DEVICE, null));
		assertEquals("Connected", content.title);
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
			assertEquals("Reconnect required", content.title);
			assertEquals(List.of(Action.RECONNECT), content.actions);
		}
	}

	@Test
	public void loggedOutOffersReconnectAndAnUnconfirmedLogoutPointsToTheWebsite()
	{
		Content done = ConnectionCard.describe(SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.LOGGED_OUT));
		assertEquals(List.of(Action.RECONNECT), done.actions);
		Content unconfirmed = ConnectionCard.describe(
			SessionViews.of(Phase.RECONNECT_REQUIRED, Outcome.LOGOUT_UNCONFIRMED));
		assertTrue(unconfirmed.body, unconfirmed.body.contains("on this computer"));
		assertTrue(unconfirmed.body, unconfirmed.body.contains("did not confirm"));
		assertTrue(unconfirmed.body, unconfirmed.body.contains("Revoke this Linked device under Devices on the website"));
		assertNotEquals(done.body, unconfirmed.body);
	}

	@Test
	public void aBoundSessionOffersLogOut()
	{
		assertTrue(ConnectionCard.describe(
			SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null)).actions
			.contains(Action.LOG_OUT));
	}

	@Test
	public void deniedTimedOutAndCancelledReadDistinctly()
	{
		Set<String> bodies = new HashSet<>();
		for (Outcome outcome : new Outcome[] {Outcome.DENIED, Outcome.TIMED_OUT, Outcome.CANCELLED, Outcome.FAILED,
			Outcome.IDENTITY_REJECTED})
		{
			bodies.add(ConnectionCard.describe(SessionViews.of(Phase.DISCONNECTED, outcome)).body);
		}
		assertEquals(5, bodies.size());
	}

	@Test
	public void textIsConciseAndCarriesNoCodes()
	{
		for (Phase phase : Phase.values())
		{
			for (Outcome outcome : Outcome.values())
			{
				SessionView view = phase == Phase.INVALID_ORIGIN
					? SessionViews.invalid("Use an https:// server address.")
					: SessionViews.bound(phase, "Op", AccountStatus.ACTIVE, DEVICE, OLD_DEVICE);
				if (phase == Phase.DISCONNECTED || phase == Phase.RECONNECT_REQUIRED)
				{
					view = SessionViews.of(phase, outcome);
				}
				Content content = ConnectionCard.describe(view);
				String text = content.title + " " + (content.body == null ? "" : content.body);
				assertTrue(phase + "/" + outcome + ": " + text, text.length() < 140);
				assertFalse(text, text.matches(".*\\b(401|403|429|500|access_denied|invalid_grant|token)\\b.*"));
			}
		}
	}

	@Test
	public void everyDisplayedBodyHasATooltipOnTheRenderedLabel()
	{
		ConnectionCard card = new ConnectionCard();
		JLabel body = (JLabel) ((JPanel) card.getComponent(1)).getComponent(0);
		for (Phase phase : Phase.values())
		{
			for (Outcome outcome : Outcome.values())
			{
				SessionView view = phase == Phase.INVALID_ORIGIN
					? SessionViews.invalid("Use an https:// server address.")
					: SessionViews.bound(phase, "Op", AccountStatus.ACTIVE, DEVICE, OLD_DEVICE);
				if (phase == Phase.DISCONNECTED || phase == Phase.RECONNECT_REQUIRED)
				{
					view = SessionViews.of(phase, outcome);
				}
				Content content = ConnectionCard.describe(view);
				card.show(view);
				if (content.visible && content.body != null)
				{
					assertTrue(phase + "/" + outcome, body.isVisible());
					assertEquals(phase + "/" + outcome,
						PanelTheme.tooltip(ConnectionCard.escape(content.body)), body.getToolTipText());
				}
				else if (content.visible)
				{
					assertFalse(phase + "/" + outcome, body.isVisible());
					assertNull(phase + "/" + outcome, body.getToolTipText());
				}
			}
		}
	}

	@Test
	public void aConnectedCardNamesTheAccountTheDeviceAndTheAssignedCharacter() throws Exception
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		Content content = ConnectionCard.describe(connected, detection("character-detection-response.json"));
		assertEquals("Op", content.account);
		assertEquals("6f1c1a3e", content.device);
		assertEquals("Zezima", content.character);
		assertNull("usable access asks nothing of the operator", content.body);

		ConnectionCard card = new ConnectionCard();
		card.show(connected);
		assertFalse("no Character is named before the server answers", texts(card).contains("Character"));
		card.showCharacter(detection("character-detection-response.json"));
		assertTrue(texts(card).toString(), texts(card).containsAll(List.of("Op", "Linked device", "6f1c1a3e", "Character", "Zezima")));
		card.showCharacter(null);
		assertFalse(texts(card).contains("Character"));
	}

	@Test
	public void pendingAndUnsupportedGameContextsKeepTheAccountAndDeviceVisible()
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		Content pending = ConnectionCard.describe(connected, null, ConnectionCard.Context.IDENTIFICATION_PENDING);
		assertEquals("Op", pending.account);
		assertEquals("6f1c1a3e", pending.device);
		assertEquals("Identifying", pending.character);
		assertTrue(pending.body.contains("Log in"));

		Content unsupported = ConnectionCard.describe(connected, null, ConnectionCard.Context.UNSUPPORTED_MODE);
		assertEquals("Unsupported mode", unsupported.character);
		assertTrue(unsupported.body.contains("ordinary world"));
		assertEquals(List.of(Action.LOG_OUT), unsupported.actions);
	}

	@Test
	public void deviceSignOutActionIsExplicit()
	{
		assertEquals("Sign out on this device", Action.LOG_OUT.label);
	}

	@Test
	public void anUnlinkedCharacterSaysConfirmationIsNeededAndAnInactiveOneWhy() throws Exception
	{
		SessionView connected = SessionViews.bound(Phase.CONNECTED, "Op", AccountStatus.ACTIVE, DEVICE, null);
		Content confirmation = ConnectionCard.describe(connected,
			detection("character-detection-response-confirmation.json"));
		assertEquals("Not linked", confirmation.character);
		assertTrue(confirmation.body, confirmation.body.contains("Confirm this character on the website"));
		assertEquals("the website action comes first and the session control stays",
			List.of(Action.CONFIRM_CHARACTER, Action.LOG_OUT), confirmation.actions);

		Content inactive = ConnectionCard.describe(connected, detection("character-detection-response-inactive.json"));
		assertEquals("Unnamed character", inactive.character);
		assertTrue(inactive.body, inactive.body.contains("no free Character slot"));
		assertEquals("the Character changes no session control", List.of(Action.LOG_OUT), inactive.actions);

		Content cooldown = ConnectionCard.describe(connected, detection("character-detection-response-cooldown.json"));
		assertEquals("Alt Operator", cooldown.character);
		assertTrue("the note names the deadline: " + cooldown.body,
			cooldown.body.contains("A purchased Character slot is in its reassignment cooldown until")
				&& cooldown.body.contains("2026"));
		assertEquals(List.of(Action.LOG_OUT), cooldown.actions);

		CharacterDetection occupiedCooldown = new Gson().fromJson(
			"{\"outcome\":\"inactive\",\"character\":{\"access\":\"no_capacity\","
				+ "\"reassignment_deadline_ms\":1802592000000}}", CharacterDetection.class);
		Content occupied = ConnectionCard.describe(connected, occupiedCooldown);
		assertTrue("an occupied slot still names the deadline: " + occupied.body,
			occupied.body.contains("no free Character slot")
				&& occupied.body.contains("reassignment cooldown until")
				&& occupied.body.contains("2027"));
	}

	@Test
	public void aCharacterIsNamedOnlyBesideTheConnectedAccount() throws Exception
	{
		CharacterDetection assigned = detection("character-detection-response.json");
		for (Phase phase : Phase.values())
		{
			if (phase == Phase.CONNECTED || phase == Phase.INVALID_ORIGIN)
			{
				continue;
			}
			Content content = ConnectionCard.describe(
				SessionViews.bound(phase, "Op", AccountStatus.ACTIVE, DEVICE, OLD_DEVICE), assigned);
			assertNull(phase.toString(), content.character);
		}
	}

	private static CharacterDetection detection(String fixture) throws IOException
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
		assertEquals("&lt;html&gt;&lt;img src=x&gt; &amp; &quot;", ConnectionCard.escape("<html><img src=x> & \""));
	}
}
