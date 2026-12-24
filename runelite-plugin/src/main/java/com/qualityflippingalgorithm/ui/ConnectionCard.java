package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.CharacterAccess;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.auth.PluginIdentity;
import com.qualityflippingalgorithm.auth.SessionView;
import java.awt.BorderLayout;
import java.awt.Component;
import java.awt.Dimension;
import java.awt.Toolkit;
import java.awt.datatransfer.StringSelection;
import java.util.ArrayList;
import java.util.List;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.Box;
import javax.swing.BoxLayout;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.JTextField;

/**
 * The Sidebar's setup and recovery screen. A resolved Character opens the
 * same screen from the header to see which Account and Linked device this
 * installation feeds, which Character the server resolved the logged-in game
 * character to (or that it needs confirmation on the website), what that
 * Character's access and billing need ({@link AccessGuide}), and the one
 * control that moves it on (Connect, Cancel, Reconnect, a device choice,
 * Check again, or opening the website to confirm the character or for the
 * access guide's remedies). While the Character needs a website change
 * (confirmation, or an inactive Character's assignment) it also offers Check
 * character, which asks the server again without a new login; the plugin
 * does the same when RuneLite regains focus. With no server-origin setting it
 * says so and offers nothing to press.
 *
 * None of its buttons touches the game or a Grand Exchange box; each only
 * asks the session to talk to the server or the Browser. Its text is short
 * and never shows a code, a status number or a secret. The authorization URL
 * appears only while approval is pending, in a read-only field to copy.
 */
public final class ConnectionCard extends JPanel
{
	/** What the card's buttons ask of the session. Called on the EDT; each must hand off at once. */
	public interface Actions
	{
		void connect();

		void cancel();

		void acceptDeviceChange();

		void keepDevice();

		void recheck();

		void logout();

		void startOver();

		/** Opens {@code path}, a path the server named, on the connected origin in the Browser. */
		void openWebsite(String path);

		/** Opens the website for one of the shown Character's access remedies. */
		void openRemedy(AccessGuide.Remedy remedy);

		/** Asks the server again for the logged-in Character's link and access. */
		void refreshCharacter();
	}

	enum Action
	{
		CONNECT("Connect", "Open your Browser to connect this RuneLite to your Account."),
		RECONNECT("Reconnect", "Open your Browser to connect this RuneLite again."),
		CANCEL("Cancel", "Stop this connection attempt."),
		USE_NEW_DEVICE("Use new device", "Use the new device. Work you saved under the old device stays on this computer."),
		KEEP_DEVICE("Keep old device", "Do not use the new device. Connect again later to try the old device."),
		LOG_OUT("Sign out on this device", "Sign out every RuneLite window on this installation. Your saved work stays on this computer."),
		START_OVER("Start over", "Forget this Linked device and connect this RuneLite to an Account again."),
		CHECK_AGAIN("Check again", "Ask the server again whether your Account can use the plugin."),
		CONFIRM_CHARACTER("Confirm on website",
			"Open your Browser to confirm this character on the website. Then return to RuneLite."),
		CHECK_CHARACTER("Check character",
			"Check this character after a website change or failed check. If the server asks QFA to wait, the check starts after the delay."),
		UPGRADE(AccessGuide.Remedy.UPGRADE),
		FIX_PAYMENT(AccessGuide.Remedy.FIX_PAYMENT),
		MANAGE_CHARACTERS(AccessGuide.Remedy.MANAGE);

		final String label;
		final String help;

		Action(String label, String help)
		{
			this.label = label;
			this.help = help;
		}

		Action(AccessGuide.Remedy remedy)
		{
			this(remedy.label, remedy.help);
		}

		static Action of(AccessGuide.Remedy remedy)
		{
			switch (remedy)
			{
				case UPGRADE:
					return UPGRADE;
				case FIX_PAYMENT:
					return FIX_PAYMENT;
				default:
					return MANAGE_CHARACTERS;
			}
		}
	}

	public enum Context
	{
		IDENTIFICATION_PENDING,
		CHECK_FAILED,
		UNSUPPORTED_MODE,
		RESOLVED
	}

	/** What the card shows for one snapshot. Plain text; the card escapes it. */
	static final class Content
	{
		final boolean visible;
		final String title;
		final String body;
		final String account;
		final String device;
		/** The Character row's text; null hides the row. */
		final String character;
		final String copyableUrl;
		final List<Action> actions;

		Content(boolean visible, String title, String body, String account, String device, String copyableUrl,
			List<Action> actions)
		{
			this(visible, title, body, account, device, null, copyableUrl, actions);
		}

		Content(boolean visible, String title, String body, String account, String device, String character,
			String copyableUrl, List<Action> actions)
		{
			this.visible = visible;
			this.title = title;
			this.body = body;
			this.account = account;
			this.device = device;
			this.character = character;
			this.copyableUrl = copyableUrl;
			this.actions = actions;
		}
	}

	static Content describe(SessionView view)
	{
		return describe(view, null);
	}

	/**
	 * {@code view}, plus the server's answer for the logged-in Character while
	 * connected. A Character is named only beside the Account it was resolved
	 * in, so any other phase leaves it out.
	 */
	static Content describe(SessionView view, @Nullable CharacterDetection detection)
	{
		return describe(view, detection, Context.RESOLVED);
	}

	static Content describe(SessionView view, @Nullable CharacterDetection detection, Context context)
	{
		CharacterDetection.Character character = detection == null ? null : detection.character();
		return describe(view, detection, character == null ? null : character.currentAccess(), context);
	}

	/**
	 * As {@link #describe(SessionView, CharacterDetection, Context)}, with the
	 * Character's access as the server last answered it: a later advice
	 * response can move it on from what detection said.
	 */
	static Content describe(SessionView view, @Nullable CharacterDetection detection, @Nullable CharacterAccess access,
		Context context)
	{
		Content content = describeSession(view);
		if (view.phase() != SessionView.Phase.CONNECTED)
		{
			return content;
		}
		if (context == Context.CHECK_FAILED && detection == null)
		{
			String note = "QFA could not identify this Character. Check again.";
			List<Action> actions = new ArrayList<>();
			actions.add(Action.CHECK_CHARACTER);
			actions.addAll(content.actions);
			return new Content(content.visible, "Character check failed",
				content.body == null ? note : note + " " + content.body,
				content.account, content.device, null, content.copyableUrl, actions);
		}
		if (context == Context.UNSUPPORTED_MODE || context == Context.IDENTIFICATION_PENDING || detection == null)
		{
			String note = context == Context.UNSUPPORTED_MODE
				? "This game mode has a separate economy. Log in on an ordinary world to see advice."
				: "Log in to an ordinary world and wait while this window identifies its Character.";
			String heading = context == Context.UNSUPPORTED_MODE ? "Unsupported game mode" : "Identifying character";
			String status = context == Context.RESOLVED ? null
				: context == Context.UNSUPPORTED_MODE ? "Unsupported mode" : "Identifying";
			return new Content(content.visible, heading, content.body == null ? note : note + " " + content.body,
				content.account, content.device, status, content.copyableUrl, content.actions);
		}
		CharacterDetection.Character character = detection.character();
		String note = null;
		List<Action> remedies = new ArrayList<>();
		if (CharacterDetection.CONFIRMATION_NEEDED.equals(detection.outcome()))
		{
			note = "Your Account has a Character already. Confirm this character on the website to link it, "
				+ "then return to RuneLite.";
			if (detection.websitePath() != null) remedies.add(Action.CONFIRM_CHARACTER);
			remedies.add(Action.CHECK_CHARACTER);
		}
		else if (access != null && character != null && character.characterId().equals(access.characterId()))
		{
			AccessGuide guide = AccessGuide.card(access);
			if (guide != null)
			{
				note = guide.body;
				for (AccessGuide.Remedy remedy : guide.remedies)
				{
					remedies.add(Action.of(remedy));
				}
			}
			if (access.inactive())
			{
				remedies.add(Action.CHECK_CHARACTER);
			}
		}
		if (context == Context.CHECK_FAILED && !remedies.contains(Action.CHECK_CHARACTER))
		{
			remedies.add(Action.CHECK_CHARACTER);
		}
		String body = note == null ? content.body : content.body == null ? note : content.body + " " + note;
		List<Action> actions = content.actions;
		if (!remedies.isEmpty())
		{
			actions = new ArrayList<>(remedies);
			actions.addAll(content.actions);
		}
		return new Content(content.visible, character == null ? "Confirm character" : content.title, body,
			content.account, content.device, character == null ? "Not linked" : character.displayLabel(),
			content.copyableUrl, actions);
	}

	private static Content describeSession(SessionView view)
	{
		switch (view.phase())
		{
			case INVALID_ORIGIN:
				return content("Server address not valid", view.originError(), view, List.of());
			case DISCONNECTED:
				if (view.origin() == null)
				{
					return content("Not connected", "Set the Server address in the plugin settings, then connect.",
						view, List.of());
				}
				return content("Not connected", outcomeOr(view,
					"Connect this RuneLite to your Account. Your Browser lets you sign in or create one."),
					view, List.of(Action.CONNECT));
			case AWAITING_BROWSER:
				if (view.copyableUrl() == null)
				{
					return new Content(true, "Connecting",
						"Preparing the secure connection. You can cancel while it starts.", null, null, null,
						List.of(Action.CANCEL));
				}
				return new Content(true, "Approve in your Browser",
					"If the Browser did not open, copy this link into it.", null, null, view.copyableUrl(),
					List.of(Action.CANCEL));
			case FINISHING:
				return content("Connecting", "Checking your Account with the server.", view, List.of(Action.CANCEL));
			case RESUMING:
				return content("Reconnecting", "Renewing the saved connection with the server.", view, List.of());
			case UNREACHABLE:
				if (view.outcome() == SessionView.Outcome.PROTOCOL_FAILED)
				{
					return content("Connection response not usable",
						"The server returned an incomplete connection response. The saved connection is kept. Check the server, then try again.",
						view, List.of(Action.CHECK_AGAIN, Action.LOG_OUT));
				}
				if (view.outcome() == SessionView.Outcome.INCOMPATIBLE_SERVER)
				{
					return content("Server refused the renewal",
						"The server did not accept the renewal request. Check the Server address in the settings. Check that the plugin and the server versions match. The saved connection is kept.",
						view, List.of(Action.CHECK_AGAIN, Action.LOG_OUT));
				}
				if (view.outcome() == SessionView.Outcome.AUTHENTICATION_FAILED)
				{
					return content("Server refused the connection",
						"The server refused the renewed connection. The saved connection is kept. The plugin waits, then tries again. You can also reconnect.",
						view, List.of(Action.CHECK_AGAIN, Action.RECONNECT, Action.LOG_OUT));
				}
				if (view.outcome() == SessionView.Outcome.STORAGE_FAILED)
				{
					return content("Saved connection not available",
						storageProblem(view) + " It is kept. Check again.", view,
						List.of(Action.CHECK_AGAIN, Action.LOG_OUT));
				}
				return content("Connection waiting",
					"The saved connection is kept. The plugin will try again. You can also check again now.", view,
					List.of(Action.CHECK_AGAIN, Action.LOG_OUT));
			case CONNECTED:
				return content("Connected", view.outcome() == SessionView.Outcome.STORAGE_FAILED
					? "Connected until RuneLite closes. " + storageProblem(view) : null, view, List.of(Action.LOG_OUT));
			case DEVICE_CHANGED:
				return content("New device",
					"The server linked this RuneLite as a new device, not as device "
						+ SessionView.shortDevice(view.previousDeviceId()) + ".",
					view, List.of(Action.USE_NEW_DEVICE, Action.KEEP_DEVICE, Action.LOG_OUT));
			case PAUSED:
				return content("Paused", pausedReason(view.accountStatus()), view,
					List.of(Action.CHECK_AGAIN, Action.RECONNECT, Action.LOG_OUT));
			case STOPPED:
				return content("Stopped", "QFA is shutting down.", view, List.of());
			case RECONNECT_REQUIRED:
			default:
				return content("Reconnect required", outcomeOr(view, "Approve this RuneLite again to continue."),
				view, List.of(Action.RECONNECT, Action.START_OVER));
		}
	}

	private static Content content(String title, String body, SessionView view, List<Action> actions)
	{
		String account = null;
		String device = null;
		if (view.deviceId() != null)
		{
			String name = view.accountName();
			account = name == null || name.isEmpty() ? "Your Account" : name;
			device = SessionView.shortDevice(view.deviceId());
		}
		return new Content(true, title, body, account, device, null, actions);
	}

	private static String pausedReason(PluginIdentity.AccountStatus status)
	{
		if (status == PluginIdentity.AccountStatus.PENDING)
		{
			return "Your Account is not verified yet. Verify it on the website, then check again.";
		}
		if (status == PluginIdentity.AccountStatus.DISABLED || status == PluginIdentity.AccountStatus.DEACTIVATED)
		{
			return "Your Account is disabled.";
		}
		return "The server refused access for this RuneLite.";
	}

	private static String storageProblem(SessionView view)
	{
		return view.storageProblem() != null ? view.storageProblem() : "The saved connection cannot be used.";
	}

	private static String outcomeOr(SessionView view, String otherwise)
	{
		switch (view.outcome())
		{
			case DENIED:
				return "You denied the request in your Browser.";
			case TIMED_OUT:
				return "The Browser approval timed out.";
			case CANCELLED:
				return "You cancelled the connection.";
			case FAILED:
				return "The connection did not complete. Try again.";
			case IDENTITY_REJECTED:
				return "The server's Account details were not usable. Try again.";
			case EXPIRED:
				return "Your connection expired.";
			case SIGNED_OUT:
				return "The server ended this connection.";
			case DEVICE_KEPT:
				return "This RuneLite kept its old device.";
			case LOGGED_OUT:
				return "You logged out.";
			case LOGOUT_UNCONFIRMED:
				return "You logged out on this computer. The server did not confirm it. Revoke this Linked device under Devices on the website.";
			case STORAGE_FAILED:
				return storageProblem(view);
			case RECOVERY_INTERRUPTED:
				return "Recovery of the interrupted renewal is no longer possible. It can last up to 24 hours. Reconnect.";
			default:
				return otherwise;
		}
	}

	private final JLabel title = new JLabel();
	private final JLabel body = new JLabel();
	private final StatRow account = StatRow.of("Account", "The plugin works for this website Account.");
	private final StatRow device = StatRow.of("Linked device",
		"The server knows this RuneLite by this device ID. The plugin shows the first part of the ID only.");
	private final StatRow characterRow = StatRow.of("Character",
		"The plugin works for this game character. The server links the first character you log in with to your Account.");
	private final JTextField url = new JTextField();
	private final JButton copy;
	private final JPanel urlRow = new JPanel(new BorderLayout(4, 0));
	private final JPanel buttons = new JPanel();
	private Actions actions;
	private SessionView view;
	@Nullable
	private CharacterDetection detection;
	@Nullable
	private CharacterAccess access;
	private Context context = Context.RESOLVED;

	public ConnectionCard()
	{
		setLayout(new BoxLayout(this, BoxLayout.Y_AXIS));
		setBackground(PanelTheme.CARD);
		setBorder(PanelTheme.card());
		setAlignmentX(Component.LEFT_ALIGNMENT);

		title.setFont(PanelTheme.CONTROL);
		title.setForeground(PanelTheme.TEXT);
		title.setBorder(PanelTheme.pad(1, 0, 5, 0));
		title.setToolTipText(PanelTheme.tooltip(
			"This card shows the connection between this RuneLite and your website Account."));
		body.setFont(PanelTheme.BODY);
		body.setForeground(PanelTheme.DIM);

		url.setEditable(false);
		url.setFont(PanelTheme.SMALL);
		url.setForeground(PanelTheme.TEXT);
		url.setBackground(PanelTheme.RAISED);
		url.setBorder(BorderFactory.createCompoundBorder(BorderFactory.createLineBorder(PanelTheme.EDGE),
			PanelTheme.pad(3, 3, 3, 3)));
		url.setToolTipText(PanelTheme.tooltip("Open this link in your Browser to approve the connection."));
		copy = PanelTheme.button("Copy", "Copy the link. Then paste it into your Browser.");
		copy.addActionListener(e -> Toolkit.getDefaultToolkit().getSystemClipboard()
			.setContents(new StringSelection(url.getText()), null));
		urlRow.setOpaque(false);
		urlRow.add(url, BorderLayout.CENTER);
		urlRow.add(copy, BorderLayout.EAST);

		buttons.setLayout(new BoxLayout(buttons, BoxLayout.Y_AXIS));
		buttons.setOpaque(false);

		add(holder(title));
		add(holder(body));
		add(Box.createVerticalStrut(4));
		add(account);
		add(device);
		add(characterRow);
		add(holder(urlRow));
		add(Box.createVerticalStrut(6));
		add(holder(buttons));
		setVisible(false);
	}

	/** Where the buttons go; until set, they do nothing. EDT only. */
	public void setActions(Actions actions)
	{
		this.actions = actions;
	}

	/** Draws {@code view}. EDT only. */
	public void show(SessionView view)
	{
		// Only an in-place renewal retains access to the current Character.
		// Account names are display text and do not identify this binding.
		String binding = view.displayBinding();
		if (binding == null || (this.view != null && !binding.equals(this.view.displayBinding())))
		{
			detection = null;
			access = null;
			if (checkFailed())
			{
				context = Context.RESOLVED;
			}
		}
		this.view = view;
		render();
	}

	@Nullable
	CharacterDetection.Character character()
	{
		return view != null && view.canRetainDisplay() && detection != null ? detection.character() : null;
	}

	SessionView session()
	{
		return view;
	}

	/** Names the logged-in Character the server resolved, or none. EDT only. */
	public void showCharacter(@Nullable CharacterDetection detection)
	{
		if (view != null && !view.canRetainDisplay())
		{
			return;
		}
		this.detection = detection;
		CharacterDetection.Character character = detection == null ? null : detection.character();
		this.access = character == null ? null : character.currentAccess();
		if (detection != null || checkFailed())
		{
			context = Context.RESOLVED;
		}
		if (view != null)
		{
			render();
		}
	}

	/** The shown Character's access changed on a later answer. EDT only. */
	public void showAccess(@Nullable CharacterAccess access)
	{
		this.access = access;
		if (view != null)
		{
			render();
		}
	}

	boolean checkFailed()
	{
		return context == Context.CHECK_FAILED;
	}

	public void showGameContext(Context context)
	{
		this.context = context;
		if (context == Context.IDENTIFICATION_PENDING || context == Context.UNSUPPORTED_MODE)
		{
			detection = null;
			access = null;
		}
		if (view != null)
		{
			render();
		}
	}

	private void render()
	{
		Content content = describe(view, detection, access, context);
		setVisible(content.visible);
		if (!content.visible)
		{
			return;
		}
		title.setText(PanelTheme.wrapped(content.title));
		body.setText(content.body == null ? "" : PanelTheme.wrapped(content.body));
		body.setToolTipText(content.body == null ? null : PanelTheme.tooltip(PanelTheme.escape(content.body)));
		body.setVisible(content.body != null);
		account.setVisible(content.account != null);
		device.setVisible(content.device != null);
		account.setIdentity(content.account == null ? "" : content.account);
		device.set(content.device == null ? "" : html(content.device));
		characterRow.setVisible(content.character != null);
		characterRow.setIdentity(content.character == null ? "" : content.character);
		urlRow.setVisible(content.copyableUrl != null);
		url.setText(content.copyableUrl == null ? "" : content.copyableUrl);
		url.setCaretPosition(0);

		buttons.removeAll();
		for (Action action : content.actions)
		{
			if (buttons.getComponentCount() > 0)
			{
				buttons.add(Box.createVerticalStrut(6));
			}
			JButton button = PanelTheme.button(action.label, action.help);
			button.addActionListener(e -> run(action));
			buttons.add(button);
		}
		buttons.setVisible(!content.actions.isEmpty());
		revalidate();
		repaint();
	}

	private void run(Action action)
	{
		if (actions == null)
		{
			return;
		}
		switch (action)
		{
			case CONNECT:
			case RECONNECT:
				actions.connect();
				break;
			case CANCEL:
				actions.cancel();
				break;
			case USE_NEW_DEVICE:
				actions.acceptDeviceChange();
				break;
			case KEEP_DEVICE:
				actions.keepDevice();
				break;
			case CHECK_AGAIN:
				actions.recheck();
				break;
			case LOG_OUT:
				actions.logout();
				break;
			case START_OVER:
				actions.startOver();
				break;
			case CONFIRM_CHARACTER:
				CharacterDetection shown = detection;
				if (shown != null && shown.websitePath() != null)
				{
					actions.openWebsite(shown.websitePath());
				}
				break;
			case CHECK_CHARACTER:
				actions.refreshCharacter();
				break;
			case UPGRADE:
				actions.openRemedy(AccessGuide.Remedy.UPGRADE);
				break;
			case FIX_PAYMENT:
				actions.openRemedy(AccessGuide.Remedy.FIX_PAYMENT);
				break;
			case MANAGE_CHARACTERS:
				actions.openRemedy(AccessGuide.Remedy.MANAGE);
				break;
		}
	}

	private static String html(String text)
	{
		return "<html>" + PanelTheme.escape(text) + "</html>";
	}

	private static JPanel holder(Component child)
	{
		JPanel holder = new JPanel(new BorderLayout())
		{
			@Override
			public Dimension getMaximumSize()
			{
				return new Dimension(Integer.MAX_VALUE, getPreferredSize().height);
			}
		};
		holder.setOpaque(false);
		holder.setAlignmentX(Component.LEFT_ALIGNMENT);
		holder.add(child, BorderLayout.CENTER);
		return holder;
	}
}
