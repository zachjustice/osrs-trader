package com.flipcopilot;

import com.flipcopilot.ui.StatsWindow;
import com.flipcopilot.ui.TradeHorizonTier;
import java.awt.event.KeyEvent;
import net.runelite.client.config.Config;
import net.runelite.client.config.ConfigGroup;
import net.runelite.client.config.ConfigItem;
import net.runelite.client.config.Keybind;

@ConfigGroup(FlipCopilotConfig.GROUP)
public interface FlipCopilotConfig extends Config
{
	/** Also the key ConfigManager writes under -- see FlipCopilotPlugin.selectStatsWindow. */
	String GROUP = "flipcopilot";

	/** Watched by FlipCopilotPlugin.onConfigChanged, which hands each new value to the Plugin session. */
	String SERVER_ORIGIN_KEY = "serverOrigin";

	/**
	 * The shared server to connect this RuneLite to. Empty keeps today's local
	 * mode on Server host and Server port, unchanged; personal features move
	 * onto a connected session in later releases.
	 */
	@ConfigItem(
		keyName = SERVER_ORIGIN_KEY,
		name = "Server address",
		description = "Leave empty to use Server host and port. Otherwise https://your-server, or http://127.0.0.1:port for development",
		position = -1
	)
	default String serverOrigin()
	{
		return "";
	}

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

	/**
	 * The Stats card's last picked time range, so it survives a client
	 * restart. Hidden: the picker in the Sidebar is where this is chosen, and
	 * a second control for it in the settings panel would be one more place
	 * to disagree with the card the operator is looking at.
	 */
	@ConfigItem(
		keyName = "statsWindow",
		name = "Stats range",
		description = "Time range shown in the sidebar's Stats card",
		hidden = true,
		position = 11
	)
	default StatsWindow statsWindow()
	{
		return StatsWindow.SESSION;
	}

	@ConfigItem(
		keyName = "highlightShiftedOffers",
		name = "Highlight shifted offers",
		description = "Draw a yellow border around a GE slot when its offer's price has drifted from the model's current suggestion",
		position = 12
	)
	default boolean highlightShiftedOffers()
	{
		return true;
	}

	@ConfigItem(
		keyName = "priceShiftThresholdPct",
		name = "Price shift threshold (%)",
		description = "How far an offer's price must drift from the model's current suggestion, as a percentage, before its GE slot is highlighted",
		position = 13
	)
	default double priceShiftThresholdPct()
	{
		return 3.0;
	}

	/**
	 * The Sidebar's last picked trade-horizon tier, so it survives a client
	 * restart. Hidden for the same reason as {@link #statsWindow()}: the
	 * picker in the Sidebar is where this is chosen, and a second control for
	 * it in the settings panel would be one more place to disagree with the
	 * card the operator is looking at.
	 */
	@ConfigItem(
		keyName = "tradeHorizonTier",
		name = "Trade horizon",
		description = "How long the whole trade may take, buy and then sell",
		hidden = true,
		position = 14
	)
	default TradeHorizonTier tradeHorizonTier()
	{
		return TradeHorizonTier.M30;
	}
}
