package com.flipcopilot;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.highlight.GeOverviewHighlighter;
import com.flipcopilot.highlight.SellOfferHighlighter;
import com.flipcopilot.ui.FlipCopilotPanel;
import com.google.inject.Provides;
import java.io.IOException;
import javax.inject.Inject;
import javax.swing.SwingUtilities;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.plugins.Plugin;
import net.runelite.client.plugins.PluginDescriptor;
import net.runelite.client.ui.ClientToolbar;
import net.runelite.client.ui.NavigationButton;
import net.runelite.client.util.ImageUtil;

@PluginDescriptor(
	name = "Flip Copilot",
	description = "Live sidebar and break-even highlighting for the osrs-trader flip strategy",
	tags = {"grand exchange", "flipping", "trading"}
)
public class FlipCopilotPlugin extends Plugin
{
	@Inject
	private ClientToolbar clientToolbar;

	@Inject
	private FlipApiClient apiClient;

	@Inject
	private TaxConfigCache taxConfigCache;

	@Inject
	private SellOfferHighlighter sellOfferHighlighter;

	@Inject
	private GeOverviewHighlighter geOverviewHighlighter;

	@Inject
	private EventBus eventBus;

	private FlipCopilotPanel panel;
	private NavigationButton navButton;

	@Provides
	FlipCopilotConfig provideConfig(ConfigManager configManager)
	{
		return configManager.getConfig(FlipCopilotConfig.class);
	}

	@Override
	protected void startUp()
	{
		panel = new FlipCopilotPanel();

		navButton = NavigationButton.builder()
			.tooltip("Flip Copilot")
			.icon(ImageUtil.loadImageResource(getClass(), "icon.png"))
			.priority(5)
			.panel(panel)
			.build();

		clientToolbar.addNavigation(navButton);
		sellOfferHighlighter.register(eventBus);
		geOverviewHighlighter.register(eventBus);

		fetchTaxConfig();
	}

	private void fetchTaxConfig()
	{
		apiClient.fetchTaxConfig(new FlipApiClient.TaxConfigCallback()
		{
			@Override
			public void onSuccess(TaxConfig taxConfig)
			{
				taxConfigCache.set(taxConfig);
				SwingUtilities.invokeLater(() -> panel.showTaxRate(taxConfig.getTaxRate()));
			}

			@Override
			public void onFailure(IOException e)
			{
				SwingUtilities.invokeLater(() -> panel.showServerUnreachable());
			}
		});
	}

	@Override
	protected void shutDown()
	{
		sellOfferHighlighter.unregister(eventBus);
		geOverviewHighlighter.unregister(eventBus);
		clientToolbar.removeNavigation(navButton);
		panel = null;
	}
}
