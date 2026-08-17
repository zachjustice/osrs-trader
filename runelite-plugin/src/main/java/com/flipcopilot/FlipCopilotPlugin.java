package com.flipcopilot;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.LiveShortlist;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.fill.OfferFiller;
import com.flipcopilot.fill.OfferFocuser;
import com.flipcopilot.highlight.GeOverviewHighlighter;
import com.flipcopilot.highlight.SellOfferHighlighter;
import com.flipcopilot.ui.FlipCopilotPanel;
import com.google.inject.Provides;
import java.awt.event.KeyEvent;
import java.io.IOException;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
import javax.inject.Inject;
import javax.swing.SwingUtilities;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.input.KeyListener;
import net.runelite.client.input.KeyManager;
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
	private OfferFiller offerFiller;

	@Inject
	private OfferFocuser offerFocuser;

	@Inject
	private EventBus eventBus;

	@Inject
	private ScheduledExecutorService executor;

	@Inject
	private KeyManager keyManager;

	@Inject
	private FlipCopilotConfig config;

	private FlipCopilotPanel panel;
	private NavigationButton navButton;
	private ScheduledFuture<?> shortlistPollTask;

	// Session-only skip pointer into the latest cached shortlist -- touched
	// ONLY on the Swing EDT (every read/write below is inside a Runnable
	// passed to SwingUtilities.invokeLater), same discipline as
	// LastBuyPriceCache's client-thread-only rule, so button clicks, hotkey
	// presses, and poll results never race each other.
	private List<ShortlistItem> currentItems = Collections.emptyList();
	private Long currentRunId;
	private int candidateIndex;

	private final KeyListener hotkeyListener = new KeyListener()
	{
		@Override
		public void keyTyped(KeyEvent e)
		{
		}

		@Override
		public void keyPressed(KeyEvent e)
		{
			if (config.skipHotkey().matches(e))
			{
				skip();
			}
			else if (config.fillPriceHotkey().matches(e))
			{
				fillPrice();
			}
			else if (config.fillQuantityHotkey().matches(e))
			{
				fillQuantity();
			}
			else if (config.focusPriceHotkey().matches(e))
			{
				offerFocuser.focusPrice();
			}
			else if (config.focusQuantityHotkey().matches(e))
			{
				offerFocuser.focusQuantity();
			}
		}

		@Override
		public void keyReleased(KeyEvent e)
		{
		}
	};

	@Provides
	FlipCopilotConfig provideConfig(ConfigManager configManager)
	{
		return configManager.getConfig(FlipCopilotConfig.class);
	}

	@Override
	protected void startUp()
	{
		panel = new FlipCopilotPanel(this::skip, this::fillPrice, this::fillQuantity);

		navButton = NavigationButton.builder()
			.tooltip("Flip Copilot")
			.icon(ImageUtil.loadImageResource(getClass(), "icon.png"))
			.priority(5)
			.panel(panel)
			.build();

		clientToolbar.addNavigation(navButton);
		sellOfferHighlighter.register(eventBus);
		geOverviewHighlighter.register(eventBus);
		keyManager.registerKeyListener(hotkeyListener);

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
				Long runId = liveShortlist.getRunId();
				List<ShortlistItem> items = liveShortlist.getItems();
				SwingUtilities.invokeLater(() -> {
					// A new run_id means the server produced a fresh
					// shortlist -- the skip pointer resets to #1 even if the
					// operator had skipped further down the old one (session-
					// only skip, plans/runelite-plugin.md Commit 6).
					if (runId != null && !runId.equals(currentRunId))
					{
						candidateIndex = 0;
					}
					currentRunId = runId;
					currentItems = items;
					renderCurrentCandidate();
				});
			}

			@Override
			public void onFailure(IOException e)
			{
				SwingUtilities.invokeLater(() -> panel.showShortlistUnreachable());
			}
		});
	}

	private void skip()
	{
		SwingUtilities.invokeLater(() -> {
			if (!currentItems.isEmpty())
			{
				candidateIndex = (candidateIndex + 1) % currentItems.size();
				renderCurrentCandidate();
			}
		});
	}

	// Fills only the numeric prompt the player already has open (see
	// OfferFiller's doc comment) -- these read currentItems/candidateIndex,
	// so like skip() they're funneled through the EDT even though button
	// clicks and hotkey presses already arrive there.
	private void fillPrice()
	{
		SwingUtilities.invokeLater(() -> {
			if (!currentItems.isEmpty())
			{
				ShortlistItem item = currentItems.get(candidateIndex);
				offerFiller.fillPrice(item.getBuy(), item.getSell());
			}
		});
	}

	private void fillQuantity()
	{
		SwingUtilities.invokeLater(() -> {
			if (!currentItems.isEmpty())
			{
				ShortlistItem item = currentItems.get(candidateIndex);
				offerFiller.fillQuantity(item.getQty());
			}
		});
	}

	private void renderCurrentCandidate()
	{
		if (currentItems.isEmpty())
		{
			panel.showNoCandidates();
		}
		else
		{
			panel.showCandidate(currentItems.get(candidateIndex), candidateIndex, currentItems.size());
		}
	}

	@Override
	protected void shutDown()
	{
		if (shortlistPollTask != null)
		{
			shortlistPollTask.cancel(true);
			shortlistPollTask = null;
		}
		keyManager.unregisterKeyListener(hotkeyListener);
		sellOfferHighlighter.unregister(eventBus);
		geOverviewHighlighter.unregister(eventBus);
		clientToolbar.removeNavigation(navButton);
		currentItems = Collections.emptyList();
		currentRunId = null;
		candidateIndex = 0;
		panel = null;
	}
}
