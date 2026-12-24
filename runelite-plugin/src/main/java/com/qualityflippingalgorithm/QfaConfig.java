package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.history.PriceHistoryRange;
import com.qualityflippingalgorithm.ui.StatsWindow;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import java.awt.event.KeyEvent;
import net.runelite.client.config.Config;
import net.runelite.client.config.ConfigGroup;
import net.runelite.client.config.ConfigItem;
import net.runelite.client.config.Keybind;

@ConfigGroup(QfaConfig.GROUP)
public interface QfaConfig extends Config
{
	/** Also the key ConfigManager writes under -- see QfaPlugin.selectStatsWindow. */
	String GROUP = "flipcopilot";

	/** Watched by QfaPlugin.onConfigChanged, which hands each new value to the Plugin session. */
	String SERVER_ORIGIN_KEY = "serverOrigin";

	/**
	 * The server to connect this RuneLite to. Empty leaves the Sidebar
	 * disconnected: every feature that reads or writes the Account needs a
	 * connected session on this origin.
	 */
	@ConfigItem(
		keyName = SERVER_ORIGIN_KEY,
		name = "Server address",
		description = "https://your-server, or http://127.0.0.1:port for development. Empty leaves the plugin disconnected",
		position = 0
	)
	default String serverOrigin()
	{
		return "";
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
		description = "Fill the suggested value in an open GE price or quantity prompt (Enter is reserved for accepting the value)",
		position = 3
	)
	default Keybind fillHotkey()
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
		return TradeHorizonTier.M480;
	}

	/**
	 * Read each tick, so a change applies on the next one. Disabling charts sends no
	 * history requests. The graph reads the public OSRS Wiki directly,
	 * with no server connection or QFA credential (ADR 0022).
	 */
	@ConfigItem(
		keyName = "enablePageCharts",
		name = "Enable page charts",
		description = "Show OSRS Wiki price history on offer pages. To use this graph with Flipping Utilities, disable Charts → Offer page charts in Flipping Utilities",
		position = 15
	)
	default boolean enablePageCharts()
	{
		return !"OFF".equals(legacyPriceHistoryMode());
	}

	/** Preserve the existing Wiki opt-out until the player chooses a checkbox value. */
	@ConfigItem(keyName = "priceHistoryMode", name = "", description = "", hidden = true)
	default String legacyPriceHistoryMode()
	{
		return "";
	}

	/** The last range chosen in the Chatbox, persisted across client restarts. */
	@ConfigItem(
		keyName = "priceHistoryRange",
		name = "Price history range",
		description = "Time range shown in the Chatbox price history graph",
		hidden = true,
		position = 16
	)
	default PriceHistoryRange priceHistoryRange()
	{
		return PriceHistoryRange.DAY;
	}
}
