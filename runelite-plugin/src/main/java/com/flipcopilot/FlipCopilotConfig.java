package com.flipcopilot;

import net.runelite.client.config.Config;
import net.runelite.client.config.ConfigGroup;
import net.runelite.client.config.ConfigItem;

@ConfigGroup("flipcopilot")
public interface FlipCopilotConfig extends Config
{
	@ConfigItem(
		keyName = "serverHost",
		name = "Server host",
		description = "Host that `flip web` is listening on",
		position = 0
	)
	default String serverHost()
	{
		return "127.0.0.1";
	}

	@ConfigItem(
		keyName = "serverPort",
		name = "Server port",
		description = "Port that `flip web` is listening on",
		position = 1
	)
	default int serverPort()
	{
		return 8000;
	}
}
