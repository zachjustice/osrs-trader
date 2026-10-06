package com.flipcopilot.auth;

import net.runelite.client.util.LinkBrowser;

/** Opens a URL in the operator's own external Browser. */
public interface BrowserLauncher
{
	/** @throws RuntimeException when the Browser could not be opened */
	void open(String url);

	/** RuneLite's own helper, the only way this Plugin opens a Browser. */
	BrowserLauncher RUNELITE = LinkBrowser::browse;
}
