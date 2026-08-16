package com.flipcopilot;

import net.runelite.client.RuneLite;
import net.runelite.client.externalplugins.ExternalPluginManager;

/**
 * Launches a full dev RuneLite client with FlipCopilotPlugin sideloaded, for
 * manual in-client testing. Run via `./gradlew runClient`.
 */
public class FlipCopilotPluginTest
{
	public static void main(String[] args) throws Exception
	{
		ExternalPluginManager.loadBuiltin(FlipCopilotPlugin.class);
		RuneLite.main(args);
	}
}
