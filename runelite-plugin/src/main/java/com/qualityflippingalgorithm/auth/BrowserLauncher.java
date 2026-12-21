package com.qualityflippingalgorithm.auth;

import net.runelite.client.util.LinkBrowser;

/** Opens a URL in the operator's own external Browser. */
public interface BrowserLauncher
{
	/**
	 * Asks the Browser to open {@code url}. RuneLite's launcher reports no
	 * failure: it opens on its own thread and, when that fails, shows its own
	 * clipboard dialog. Another launcher may throw.
	 *
	 * @throws RuntimeException when the Browser could not be opened
	 */
	void open(String url);

	/** RuneLite's own helper, the only way this Plugin opens a Browser. */
	BrowserLauncher RUNELITE = LinkBrowser::browse;
}
