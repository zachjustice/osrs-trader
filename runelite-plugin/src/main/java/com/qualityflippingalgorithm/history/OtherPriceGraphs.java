package com.qualityflippingalgorithm.history;

import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.plugins.PluginManager;

/**
 * Auto yields to a running Flipping Utilities with Offer page charts on.
 * Its FlippingConfig defaults this setting to true. Read only that key so
 * an unrelated chart or quick lookup setting cannot claim the Chatbox.
 */
@Singleton
public class OtherPriceGraphs
{
	private final PluginManager pluginManager;
	private final ConfigManager configManager;

	@Inject
	public OtherPriceGraphs(PluginManager pluginManager, ConfigManager configManager)
	{
		this.pluginManager = pluginManager;
		this.configManager = configManager;
	}

	public boolean showing()
	{
		boolean active = pluginManager.getPlugins().stream().anyMatch(plugin ->
			plugin.getClass().getName().equals("com.flippingutilities.controller.FlippingPlugin")
				&& pluginManager.isPluginActive(plugin));
		return offerChartEnabled(active, configManager.getConfiguration("flipping", "offerPageChartEnabled"));
	}

	static boolean offerChartEnabled(boolean active, @Nullable String stored)
	{
		return active && !"false".equalsIgnoreCase(stored);
	}
}
