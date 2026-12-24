package com.qualityflippingalgorithm.history;

import java.util.function.Predicate;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.plugins.PluginManager;
import net.runelite.client.ui.overlay.Overlay;
import net.runelite.client.ui.overlay.OverlayManager;

/** Detects competing offer graphs, including a Flipping Utilities chart still visible after its setting changes. */
@Singleton
public class OtherPriceGraphs
{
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

	boolean conflict()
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

	static boolean detect(boolean flipping, Overlays overlays)
	{
		// Flipping Utilities reads the setting on item load, so its last chart may still be visible.
		return flipping || overlays.anyMatch(overlay -> {
			if (offerChart(overlay))
			{
				return !overlay.getBounds().isEmpty();
			}
			String name = overlay.getClass().getSimpleName();
			return !(overlay instanceof PriceHistoryOverlay)
				&& (name.contains("Chatbox") || name.contains("Offer") || name.contains("Price"))
				&& (name.contains("Chart") || name.contains("Graph") || name.contains("PriceHistory"));
		});
	}

	static boolean offerChartEnabled(boolean active, @Nullable String stored)
	{
		return active && !"false".equalsIgnoreCase(stored);
	}
}
