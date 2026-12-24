package com.qualityflippingalgorithm.auth;

/**
 * One immutable snapshot of the Plugin session for the Sidebar. It carries no
 * credential; {@link #copyableUrl()} is the authorization URL the operator may
 * copy while approval is pending, and {@link #toString()} leaves it out.
 */
public final class SessionView
{
	public enum Phase
	{
		/** The server-origin setting is not an accepted origin; Connect is unavailable. */
		INVALID_ORIGIN,
		/**
		 * No Plugin session. With no server-origin setting at all ({@link #origin()} is null) Connect is
		 * unavailable; otherwise this installation was never linked to the origin.
		 */
		DISCONNECTED,
		/** The Browser is open on the authorization page; Cancel and the copyable URL apply. */
		AWAITING_BROWSER,
		/** The Browser approved; the Plugin is exchanging the code and checking {@code /api/me}. */
		FINISHING,
		/**
		 * A saved connection is being renewed and checked with {@code /api/me}; no Browser is involved.
		 * An in-place renewal still names the binding it verified ({@link #renewing()}).
		 */
		RESUMING,
		/**
		 * A saved connection is kept, but the server gave no usable answer, another RuneLite held it,
		 * or the file could not be read or written; checking again retries without the Browser, and
		 * resumes an interrupted renewal under its saved request. An in-place renewal still names the
		 * binding it verified ({@link #renewing()}).
		 */
		UNREACHABLE,
		/** Bound to {@link #accountName()} and {@link #deviceId()}; personal requests may run. */
		CONNECTED,
		/** The server answered for a different Linked device than this installation's; nothing is bound yet. */
		DEVICE_CHANGED,
		/** The Account is pending or disabled, or the server refused a personal request (403). */
		PAUSED,
		/** This installation was linked before, but has no live credential: one Browser approval reconnects it. */
		RECONNECT_REQUIRED,
		/** The plugin shut down: terminal, with no binding; late callbacks and actions change nothing. */
		STOPPED,
	}

	/** How the last attempt or session ended, shown beside the resting phase. */
	public enum Outcome
	{
		NONE,
		/** The operator refused in the Browser. */
		DENIED,
		/** No Browser answer within the deadline. */
		TIMED_OUT,
		/** The operator cancelled. */
		CANCELLED,
		/** The attempt failed for another reason (listener, exchange, server or network). */
		FAILED,
		/** {@code /api/me} answered, but not with a complete Plugin identity. */
		IDENTITY_REJECTED,
		/** The credential reached its fixed lifetime. */
		EXPIRED,
		/** The server refused the credential (401): revoked, expired or unknown. */
		SIGNED_OUT,
		/** The operator kept this installation's Linked device instead of a new one. */
		DEVICE_KEPT,
		/**
		 * The operator logged out, here or in another RuneLite of this installation;
		 * the server was asked to end the connection.
		 */
		LOGGED_OUT,
		/**
		 * The operator logged out locally, but the server never confirmed remote
		 * revocation: copied credentials may still work until the Linked device is
		 * revoked on the website.
		 */
		LOGOUT_UNCONFIRMED,
		/** The connection could not be saved or read privately; {@link #storageProblem()} says why. */
		STORAGE_FAILED,
		/**
		 * The server refused a resumed interrupted renewal; recovery is no longer
		 * possible, whether its maximum window ended or access was revoked sooner.
		 */
		RECOVERY_INTERRUPTED,
		/** A renewed bearer received an unusable identity answer; the saved connection is kept. */
		PROTOCOL_FAILED,
		/**
		 * The refresh was refused with a client error other than {@code invalid_grant}: the server address
		 * or the server's version does not fit this plugin. The saved connection and its pending request are kept.
		 */
		INCOMPATIBLE_SERVER,
		/**
		 * The bearer a renewal just verified was refused too. The saved connection is kept; personal
		 * traffic waits, and the next check waits a growing backoff.
		 */
		AUTHENTICATION_FAILED,
	}

	private final Phase phase;
	private final Outcome outcome;
	private final String origin;
	private final String originError;
	private final String copyableUrl;
	private final PluginIdentity identity;
	private final String previousDeviceId;
	private final long generation;
	private final String storageProblem;

	SessionView(Phase phase, Outcome outcome, String origin, String originError, String copyableUrl,
		PluginIdentity identity, String previousDeviceId, long generation)
	{
		this(phase, outcome, origin, originError, copyableUrl, identity, previousDeviceId, generation, null);
	}

	SessionView(Phase phase, Outcome outcome, String origin, String originError, String copyableUrl,
		PluginIdentity identity, String previousDeviceId, long generation, String storageProblem)
	{
		this.storageProblem = storageProblem;
		this.phase = phase;
		this.outcome = outcome;
		this.origin = origin;
		this.originError = originError;
		this.copyableUrl = copyableUrl;
		this.identity = identity;
		this.previousDeviceId = previousDeviceId;
		this.generation = generation;
	}

	public Phase phase()
	{
		return phase;
	}

	public Outcome outcome()
	{
		return outcome;
	}

	/** The normalized origin for display, or null with no setting or an invalid one. */
	public String origin()
	{
		return origin;
	}

	/** Why the setting was refused, on {@link Phase#INVALID_ORIGIN} only. Plain words, no input echoed. */
	public String originError()
	{
		return originError;
	}

	/** The authorization URL, on {@link Phase#AWAITING_BROWSER} only. */
	public String copyableUrl()
	{
		return copyableUrl;
	}

	/**
	 * The Account display name (plain text, possibly blank) when bound, paused, renewing in place, or
	 * offered as a device change.
	 */
	public String accountName()
	{
		return identity == null ? null : identity.displayName();
	}

	/**
	 * The Account's opaque ID when bound, paused, renewing in place, or offered as a device change; two
	 * Accounts can share a display name.
	 */
	public String accountId()
	{
		return identity == null ? null : identity.userId();
	}

	public PluginIdentity.AccountStatus accountStatus()
	{
		return identity == null ? null : identity.status();
	}

	/** The verified Linked device ID, or the server's new one on {@link Phase#DEVICE_CHANGED}. */
	public String deviceId()
	{
		return identity == null ? null : identity.deviceId();
	}

	/**
	 * True while the saved connection is renewed in place ({@link Phase#RESUMING} or
	 * {@link Phase#UNREACHABLE}) for the Account and Linked device this snapshot still names: the
	 * binding holds and local work goes on, but no personal request goes out until it is
	 * {@link Phase#CONNECTED} again. A startup resume names no one and is not renewing.
	 */
	public boolean renewing()
	{
		return (phase == Phase.RESUMING || phase == Phase.UNREACHABLE) && identity != null;
	}

	/** Only a connection or an in-place renewal may keep a previously authorized display. */
	public boolean canRetainDisplay()
	{
		return phase == Phase.CONNECTED || renewing();
	}

	/** The Account and Linked device allowed to keep a personal display, or null. */
	public String displayBinding()
	{
		return canRetainDisplay() && identity != null ? displayBinding(origin, identity) : null;
	}

	/** A request and its cached figures share the same canonical origin, Account and device. */
	public static String displayBinding(SessionAuthorization auth)
	{
		return displayBinding(auth.origin().toString(), auth.identity());
	}

	private static String displayBinding(String origin, PluginIdentity identity)
	{
		return origin + "|" + identity.userId() + "|" + identity.deviceId();
	}

	/** This installation's remembered Linked device ID, on {@link Phase#DEVICE_CHANGED} only. */
	public String previousDeviceId()
	{
		return previousDeviceId;
	}

	/** What to do about the saved connection, on {@link Outcome#STORAGE_FAILED} only. Fixed text; no path or secret. */
	public String storageProblem()
	{
		return storageProblem;
	}

	/** The session generation this snapshot was taken at. */
	public long generation()
	{
		return generation;
	}

	/** A short form of a Linked device ID for display: its first eight characters. */
	public static String shortDevice(String deviceId)
	{
		return deviceId == null ? "" : deviceId.substring(0, Math.min(8, deviceId.length()));
	}

	@Override
	public String toString()
	{
		return "SessionView{phase=" + phase + ", outcome=" + outcome + ", origin=" + origin + ", identity=" + identity
			+ ", generation=" + generation + "}";
	}
}
