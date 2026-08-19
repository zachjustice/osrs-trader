package com.flipcopilot;

import java.awt.event.KeyEvent;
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
		keyName = "fillHotkey",
		name = "Fill hotkey",
		description = "Fill whichever GE price/quantity prompt is currently open with the suggested value",
		position = 3
	)
	default Keybind fillHotkey()
	{
		return Keybind.NOT_SET;
	}

	@ConfigItem(
		keyName = "confirmOfferHotkey",
		name = "Confirm offer hotkey",
		description = "On the 'Set up offer' screen with no price/quantity prompt open, click Confirm",
		position = 4
	)
	default Keybind confirmOfferHotkey()
	{
		return new Keybind(KeyEvent.VK_ENTER, 0);
	}

	@ConfigItem(
		keyName = "focusPriceHotkey",
		name = "Focus price hotkey",
		description = "Open the GE price prompt for manual typing, without filling a value",
		position = 5
	)
	default Keybind focusPriceHotkey()
	{
		return Keybind.NOT_SET;
	}

	@ConfigItem(
		keyName = "focusQuantityHotkey",
		name = "Focus quantity hotkey",
		description = "Open the GE quantity prompt for manual typing, without filling a value",
		position = 6
	)
	default Keybind focusQuantityHotkey()
	{
		return Keybind.NOT_SET;
	}

	@ConfigItem(
		keyName = "openWikiHotkey",
		name = "Open wiki hotkey",
		description = "Open the currently displayed item's OSRS Wiki price page in your default browser",
		position = 7
	)
	default Keybind openWikiHotkey()
	{
		return new Keybind(KeyEvent.VK_O, 0);
	}

	@ConfigItem(
		keyName = "buyHotkey",
		name = "Buy hotkey",
		description = "On the 'Set up offer' screen's Buy/Sell choice (before an item is picked), click Buy",
		position = 8
	)
	default Keybind buyHotkey()
	{
		return new Keybind(KeyEvent.VK_B, 0);
	}

	@ConfigItem(
		keyName = "sellHotkey",
		name = "Sell hotkey",
		description = "On the 'Set up offer' screen's Buy/Sell choice (before an item is picked), click Sell",
		position = 9
	)
	default Keybind sellHotkey()
	{
		return new Keybind(KeyEvent.VK_S, 0);
	}

	@ConfigItem(
		keyName = "selectPreviousSearchHotkey",
		name = "Select previous search hotkey",
		description = "On the Item Search screen, click the search-suggestion row (the plugin's candidate, or your last search)",
		position = 10
	)
	default Keybind selectPreviousSearchHotkey()
	{
		return new Keybind(KeyEvent.VK_TAB, 0);
	}
}
