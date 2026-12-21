package com.qualityflippingalgorithm.auth;

/** Builds Sidebar snapshots for tests outside this package, without widening the production constructors. */
public final class SessionViews
{
	private SessionViews()
	{
	}

	public static SessionView of(SessionView.Phase phase, SessionView.Outcome outcome)
	{
		return new SessionView(phase, outcome, "https://flip.example", null, null, null, null, 1);
	}

	/** No server address is configured at all: disconnected, with no origin to connect to. */
	public static SessionView noOrigin()
	{
		return new SessionView(SessionView.Phase.DISCONNECTED, SessionView.Outcome.NONE, null, null, null, null, null,
			1);
	}

	public static SessionView invalid(String error)
	{
		return new SessionView(SessionView.Phase.INVALID_ORIGIN, SessionView.Outcome.NONE, null, error, null, null,
			null, 1);
	}

	public static SessionView awaiting(String copyableUrl)
	{
		return new SessionView(SessionView.Phase.AWAITING_BROWSER, SessionView.Outcome.NONE, "https://flip.example",
			null, copyableUrl, null, null, 1);
	}

	public static SessionView storageFailed(SessionView.Phase phase, String problem)
	{
		PluginIdentity identity = phase == SessionView.Phase.CONNECTED
			? new PluginIdentity("u-1", "Op", PluginIdentity.AccountStatus.ACTIVE, "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55")
			: null;
		return new SessionView(phase, SessionView.Outcome.STORAGE_FAILED, "https://flip.example", null, null, identity,
			null, 1, problem);
	}

	/** An in-place renewal of Account u-1 ("Op") on device A, in {@code phase} (RESUMING or UNREACHABLE). */
	public static SessionView renewing(SessionView.Phase phase, SessionView.Outcome outcome)
	{
		return new SessionView(phase, outcome, "https://flip.example", null, null,
			new PluginIdentity("u-1", "Op", PluginIdentity.AccountStatus.ACTIVE, "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55"),
			null, 1);
	}

	public static SessionView bound(SessionView.Phase phase, String displayName, PluginIdentity.AccountStatus status,
		String deviceId, String previousDeviceId)
	{
		return new SessionView(phase, SessionView.Outcome.NONE, "https://flip.example", null, null,
			new PluginIdentity("u-1", displayName, status, deviceId), previousDeviceId, 1);
	}
}
