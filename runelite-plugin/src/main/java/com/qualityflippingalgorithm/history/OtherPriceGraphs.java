package com.qualityflippingalgorithm.history;

import java.awt.Rectangle;
import java.util.function.Predicate;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.plugins.PluginManager;
import net.runelite.client.ui.overlay.Overlay;
import net.runelite.client.ui.overlay.OverlayLayer;
import net.runelite.client.ui.overlay.OverlayManager;
import net.runelite.client.ui.overlay.OverlayPosition;

/**
 * Auto yields to a running Flipping Utilities with Offer page charts on
 * or a chart still drawn for the current item.
 * Its FlippingConfig defaults this setting to true. Read only that key so
 * an unrelated chart or quick lookup setting cannot claim the Chatbox.
 * Only Flipping Utilities has known listener ordering. Treat other likely
 * offer graphs conservatively because MouseManager cannot inspect priority.
 */
@Singleton
public class OtherPriceGraphs
{
	enum Conflict { NONE, FLIPPING_UTILITIES, UNSAFE }

	private final OverlayManager overlays;
	private final PluginManager pluginManager;
	private final ConfigManager configManager;

	@Inject
	public OtherPriceGraphs(PluginManager pluginManager, ConfigManager configManager, OverlayManager overlays)
	{
		this.overlays = overlays;
		this.pluginManager = pluginManager;
		this.configManager = configManager;
	}

	Conflict conflict()
	{
		boolean active = pluginManager.getPlugins().stream().anyMatch(plugin ->
			plugin.getClass().getName().equals("com.flippingutilities.controller.FlippingPlugin")
				&& pluginManager.isPluginActive(plugin));
		return detect(offerChartEnabled(active, configManager.getConfiguration("flipping", "offerPageChartEnabled")),
			overlays::anyMatch);
	}

	interface Overlays
	{
		boolean anyMatch(Predicate<Overlay> predicate);
	}

	private static boolean offerChart(Overlay overlay)
	{
		return overlay.getClass().getName().equals("com.flippingutilities.ui.widgets.OfferGraphChartOverlay");
	}

	static Conflict detect(boolean flipping, Overlays overlays)
	{
		// Flipping Utilities reads the setting on item load. RuneLite clears
		// its bounds when the chart stops returning a rendered size.
		boolean claimed = flipping || overlays.anyMatch(overlay -> offerChart(overlay) && !overlay.getBounds().isEmpty());
		if (overlays.anyMatch(overlay -> {
			if (offerChart(overlay))
			{
				return claimed
					&& (overlay.getLayer() != OverlayLayer.ABOVE_WIDGETS
						|| overlay.getPosition() != OverlayPosition.DYNAMIC
						|| overlay.getPriority() >= PriceHistoryOverlay.GRAPH_PRIORITY);
			}
			String name = overlay.getClass().getSimpleName();
			return !(overlay instanceof PriceHistoryOverlay)
				&& (name.contains("Chatbox") || name.contains("Offer") || name.contains("Price"))
				&& (name.contains("Chart") || name.contains("Graph") || name.contains("PriceHistory"));
		}))
		{
			return Conflict.UNSAFE;
		}
		return claimed ? Conflict.FLIPPING_UTILITIES : Conflict.NONE;
	}

	static Rectangle flippingUtilitiesCoverage(Rectangle area)
	{
		// The chart starts 5px down, draws up to 210px including padding,
		// then strokes the bottom edge. Cover its price targets too.
		int chartHeight = Math.min(area.height + OfferScreen.CHAT_BUTTONS_HEIGHT, 210);
		return new Rectangle(area.x, area.y, area.width, Math.max(area.height, chartHeight + 6));
	}

	static boolean offerChartEnabled(boolean active, @Nullable String stored)
	{
		return active && !"false".equalsIgnoreCase(stored);
	}
}
