package com.qualityflippingalgorithm.highlight;

import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import java.util.Arrays;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.events.GameTick;
import net.runelite.api.widgets.Widget;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;

/**
 * Recolors each active sell offer's already-set price on the main GE
 * screen's 8-slot overview, against the item's last recorded buy price.
 * Purely informational -- the price can't be edited from this view.
 *
 * Slot data comes from the typed {@code Client.getGrandExchangeOffers()}
 * API (itemId/price/state per slot, indexed 0-7), not text-scraping. Only
 * the *widget* to recolor is looked up by id: group 465's children 7-14 are
 * the eight slot containers (slot i -> child 7+i), each with the price text
 * at static child 25 (live-verified against a running client via
 * GeWidgetDebugLogger's dump, e.g. "465,8 idx=25 ... text=\"33 coins\"").
 */
@Singleton
public class GeOverviewHighlighter
{
	private static final int GE_GROUP = 465;
	private static final int SLOT_CHILD_BASE = 7;
	private static final int SLOT_COUNT = 8;
	private static final int SLOT_PRICE_CHILD = 25;

	private final Client client;
	private final LastBuyPriceCache lastBuyPriceCache;
	private final TaxConfigCache taxConfigCache;

	// Lazily-captured default text color per slot, so "no highlight" means
	// "back to whatever the game normally draws", not a guessed constant.
	// Cleared whenever the GE Overview closes, since widget instances (and
	// their colors) are recreated on next open.
	private final Integer[] defaultTextColor = new Integer[SLOT_COUNT];

	@Inject
	public GeOverviewHighlighter(Client client, LastBuyPriceCache lastBuyPriceCache, TaxConfigCache taxConfigCache)
	{
		this.client = client;
		this.lastBuyPriceCache = lastBuyPriceCache;
		this.taxConfigCache = taxConfigCache;
	}

	public void register(EventBus eventBus)
	{
		eventBus.register(this);
	}

	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
	}

	@Subscribe
	public void onGameTick(GameTick event)
	{
		if (client.getWidget(GE_GROUP, 0) == null)
		{
			// GE closed -- next open gets fresh widget instances with their
			// own default colors, so drop the stale cache.
			Arrays.fill(defaultTextColor, null);
			return;
		}

		GrandExchangeOffer[] offers = client.getGrandExchangeOffers();
		TaxConfig taxConfig = taxConfigCache.get();
		for (int slot = 0; slot < SLOT_COUNT && slot < offers.length; slot++)
		{
			recolorSlot(slot, offers[slot], taxConfig);
		}
	}

	private void recolorSlot(int slot, @Nullable GrandExchangeOffer offer, @Nullable TaxConfig taxConfig)
	{
		Widget priceWidget = slotPriceWidget(slot);
		if (priceWidget == null)
		{
			return;
		}
		if (defaultTextColor[slot] == null)
		{
			defaultTextColor[slot] = priceWidget.getTextColor();
		}

		if (offer == null || !isSellOffer(offer.getState()) || taxConfig == null)
		{
			priceWidget.setTextColor(defaultTextColor[slot]);
			return;
		}

		Long lastBuyPrice = lastBuyPriceCache.get(offer.getItemId());
		if (lastBuyPrice == null)
		{
			priceWidget.setTextColor(defaultTextColor[slot]);
			return;
		}

		long breakEvenPrice = BreakEven.breakEvenPrice(lastBuyPrice, offer.getItemId(), taxConfig);
		long price = offer.getPrice();
		if (price > breakEvenPrice)
		{
			priceWidget.setTextColor(SellOfferHighlighter.HIGHLIGHT_BLUE.getRGB());
		}
		else if (price < breakEvenPrice)
		{
			priceWidget.setTextColor(SellOfferHighlighter.HIGHLIGHT_RED.getRGB());
		}
		else
		{
			priceWidget.setTextColor(SellOfferHighlighter.HIGHLIGHT_BREAK_EVEN.getRGB());
		}
	}

	private static boolean isSellOffer(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.SELLING || state == GrandExchangeOfferState.SOLD;
	}

	@Nullable
	private Widget slotPriceWidget(int slot)
	{
		Widget slotContainer = client.getWidget(GE_GROUP, SLOT_CHILD_BASE + slot);
		return slotContainer != null ? slotContainer.getChild(SLOT_PRICE_CHILD) : null;
	}
}
