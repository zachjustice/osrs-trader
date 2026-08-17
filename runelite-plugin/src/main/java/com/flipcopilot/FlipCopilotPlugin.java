package com.flipcopilot;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.LiveShortlist;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.highlight.GeOverviewHighlighter;
import com.flipcopilot.highlight.SellOfferHighlighter;
import com.flipcopilot.ui.FlipCopilotPanel;
import com.google.inject.Provides;
import java.io.IOException;
import java.util.List;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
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
	// Polls /api/live-shortlist. The server's own scheduler only refreshes
	// its cache every 5 minutes (flip/tradelog/web.py's
	// LIVE_SHORTLIST_INTERVAL_SECONDS), so this just needs to be fast enough
	// to feel live without hammering the local server.
	private static final int SHORTLIST_POLL_SECONDS = 12;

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

	@Inject
	private ScheduledExecutorService executor;

	private FlipCopilotPanel panel;
	private NavigationButton navButton;
	private ScheduledFuture<?> shortlistPollTask;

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
		shortlistPollTask = executor.scheduleWithFixedDelay(
			this::fetchLiveShortlist, 0, SHORTLIST_POLL_SECONDS, TimeUnit.SECONDS);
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

	private void fetchLiveShortlist()
	{
		apiClient.fetchLiveShortlist(new FlipApiClient.LiveShortlistCallback()
		{
			@Override
			public void onSuccess(LiveShortlist liveShortlist)
			{
				List<ShortlistItem> items = liveShortlist.getItems();
				SwingUtilities.invokeLater(() -> {
					if (items.isEmpty())
					{
						panel.showNoCandidates();
					}
					else
					{
						panel.showTopCandidate(items.get(0));
					}
				});
			}

			@Override
			public void onFailure(IOException e)
			{
				SwingUtilities.invokeLater(() -> panel.showShortlistUnreachable());
			}
		});
	}

	@Override
	protected void shutDown()
	{
		if (shortlistPollTask != null)
		{
			shortlistPollTask.cancel(true);
			shortlistPollTask = null;
		}
		sellOfferHighlighter.unregister(eventBus);
		geOverviewHighlighter.unregister(eventBus);
		clientToolbar.removeNavigation(navButton);
		panel = null;
	}
}
