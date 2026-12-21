package com.qualityflippingalgorithm.history;

import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.client.config.Config;
import net.runelite.client.config.ConfigDescriptor;
import net.runelite.client.config.ConfigItem;
import net.runelite.client.config.ConfigItemDescriptor;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.plugins.Plugin;
import net.runelite.client.plugins.PluginDescriptor;
import net.runelite.client.plugins.PluginManager;

/**
 * Detects another plugin's price graph in the Offer Setup Chatbox, so Auto
 * can yield to it. Flipping Utilities is the one supported explicitly: it
 * counts while enabled with an Offer page chart setting turned on. Its
 * settings are found by name through RuneLite's config descriptor rather
 * than a hard-coded key, and an unset value counts as on, its default. A
 * running Flipping Utilities whose chart setting cannot be found also
 * counts, because covering its chart is worse than yielding.
 */
@Singleton
public class OtherPriceGraphs
{
	static final String FLIPPING_UTILITIES = "Flipping Utilities";

	private final PluginManager pluginManager;
	private final ConfigManager configManager;

	@Inject
	public OtherPriceGraphs(PluginManager pluginManager, ConfigManager configManager)
	{
		this.pluginManager = pluginManager;
		this.configManager = configManager;
	}

	/** True when another graph claims the Chatbox. */
	public boolean showing()
	{
		for (Plugin plugin : pluginManager.getPlugins())
		{
			PluginDescriptor descriptor = plugin.getClass().getAnnotation(PluginDescriptor.class);
			if (descriptor == null || !FLIPPING_UTILITIES.equals(descriptor.name()) || !pluginManager.isPluginEnabled(plugin))
			{
				continue;
			}
			Config config = pluginManager.getPluginConfigProxy(plugin);
			if (config == null)
			{
				return true;
			}
			ConfigDescriptor settings = configManager.getConfigDescriptor(config);
			String group = settings.getGroup().value();
			List<Toggle> toggles = new ArrayList<>();
			for (ConfigItemDescriptor setting : settings.getItems())
			{
				ConfigItem item = setting.getItem();
				if (boolean.class.equals(setting.getType()))
				{
					toggles.add(new Toggle(item.keyName(), item.name(), configManager.getConfiguration(group, item.keyName())));
				}
			}
			return offerChartEnabled(toggles);
		}
		return false;
	}

	/** A boolean setting and its stored value, null when never changed. */
	static final class Toggle
	{
		final String key;
		final String name;
		@Nullable
		final String stored;

		Toggle(String key, String name, @Nullable String stored)
		{
			this.key = key;
			this.name = name;
			this.stored = stored;
		}

		boolean on()
		{
			return stored == null || Boolean.parseBoolean(stored);
		}

		boolean mentions(String word)
		{
			return key.toLowerCase(Locale.ROOT).contains(word) || name.toLowerCase(Locale.ROOT).contains(word);
		}
	}

	/**
	 * Chart settings that mention offers, or every chart setting when none
	 * does. Any of them on, or none found, means the chart may be showing.
	 */
	static boolean offerChartEnabled(List<Toggle> toggles)
	{
		List<Toggle> charts = new ArrayList<>();
		List<Toggle> offerCharts = new ArrayList<>();
		for (Toggle toggle : toggles)
		{
			if (toggle.mentions("graph") || toggle.mentions("chart"))
			{
				charts.add(toggle);
				if (toggle.mentions("offer"))
				{
					offerCharts.add(toggle);
				}
			}
		}
		List<Toggle> relevant = offerCharts.isEmpty() ? charts : offerCharts;
		return relevant.isEmpty() || relevant.stream().anyMatch(Toggle::on);
	}
}
