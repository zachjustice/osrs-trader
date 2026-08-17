package com.flipcopilot;

import net.runelite.client.config.Config;
import net.runelite.client.config.ConfigGroup;
import net.runelite.client.config.ConfigItem;
import net.runelite.client.config.Keybind;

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

	@ConfigItem(
		keyName = "skipHotkey",
		name = "Skip hotkey",
		description = "Advance the sidebar to the next shortlist candidate",
		position = 2
	)
	default Keybind skipHotkey()
	{
		return Keybind.NOT_SET;
	}

	@ConfigItem(
		keyName = "fillPriceHotkey",
		name = "Fill price hotkey",
		description = "Fill the open GE price prompt with the current candidate's suggested price",
		position = 3
	)
	default Keybind fillPriceHotkey()
	{
		return Keybind.NOT_SET;
	}

	@ConfigItem(
		keyName = "fillQuantityHotkey",
		name = "Fill quantity hotkey",
		description = "Fill the open GE quantity prompt with the current candidate's suggested quantity",
		position = 4
	)
	default Keybind fillQuantityHotkey()
	{
		return Keybind.NOT_SET;
	}
}
