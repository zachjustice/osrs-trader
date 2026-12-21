package com.qualityflippingalgorithm.highlight;

import com.qualityflippingalgorithm.QfaConfig;
import com.qualityflippingalgorithm.api.ItemQuote;
import java.awt.Color;
import java.awt.Dimension;
import java.awt.Graphics2D;
import java.awt.Rectangle;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.widgets.Widget;
import net.runelite.client.ui.overlay.Overlay;
import net.runelite.client.ui.overlay.OverlayLayer;
import net.runelite.client.ui.overlay.OverlayPosition;

/**
 * Draws a yellow border around any GE Overview slot whose active offer's
 * price has drifted too far from what the flip model would suggest for that
 * item right now, so the operator can spot a stale price without reading
 * the numbers. This is the plugin's first RuneLite {@link Overlay} --
 * everywhere else, highlighting is done by mutating a widget's own text
 * color (see {@link GeOverviewHighlighter}, {@link SellOfferHighlighter});
 * a drawn border needs a real overlay instead.
 *
 * Slot widget ids match {@link GeOverviewHighlighter}: group 465's children
 * 7-14 are the eight slot containers (slot i -> child 7+i).
 */
@Singleton
public class ShiftedOfferOverlay extends Overlay
{
	private static final int GE_GROUP = 465;
	private static final int SLOT_CHILD_BASE = 7;
	private static final int SLOT_COUNT = 8;

	private static final Color BORDER_COLOR = Color.YELLOW;
	private static final int BORDER_THICKNESS = 2;
	private static final int BORDER_INSET = 1;

	private final Client client;
	private final QuoteCache quoteCache;
	private final QfaConfig config;

	@Inject
	public ShiftedOfferOverlay(Client client, QuoteCache quoteCache, QfaConfig config)
	{
		this.client = client;
		this.quoteCache = quoteCache;
		this.config = config;
		setPosition(OverlayPosition.DYNAMIC);
		setLayer(OverlayLayer.ABOVE_WIDGETS);
	}

	@Override
	public Dimension render(Graphics2D graphics)
	{
		if (!config.highlightShiftedOffers() || client.getWidget(GE_GROUP, 0) == null)
		{
			return null;
		}

		GrandExchangeOffer[] offers = client.getGrandExchangeOffers();
		for (int slot = 0; slot < SLOT_COUNT && slot < offers.length; slot++)
		{
			if (isShifted(offers[slot]))
			{
				drawSlotBorder(graphics, slot);
			}
		}
		return null;
	}

	private boolean isShifted(@Nullable GrandExchangeOffer offer)
	{
		if (offer == null)
		{
			return false;
		}
		GrandExchangeOfferState state = offer.getState();
		if (state != GrandExchangeOfferState.BUYING && state != GrandExchangeOfferState.SELLING)
		{
			return false;
		}

		ItemQuote quote = quoteCache.get(offer.getItemId());
		if (quote == null || !quote.hasQuote())
		{
			return false;
		}

		Integer suggested = state == GrandExchangeOfferState.BUYING ? quote.getBuy() : quote.getSell();
		if (suggested == null || suggested == 0)
		{
			return false;
		}

		double gap = Math.abs(offer.getPrice() - suggested) / (double) suggested;
		return gap >= config.priceShiftThresholdPct() / 100.0;
	}

	private void drawSlotBorder(Graphics2D graphics, int slot)
	{
		Widget slotContainer = client.getWidget(GE_GROUP, SLOT_CHILD_BASE + slot);
		if (slotContainer == null || slotContainer.isHidden())
		{
			return;
		}

		Rectangle bounds = slotContainer.getBounds();
		graphics.setColor(BORDER_COLOR);
		graphics.setStroke(new java.awt.BasicStroke(BORDER_THICKNESS));
		graphics.drawRect(
			bounds.x + BORDER_INSET,
			bounds.y + BORDER_INSET,
			bounds.width - 2 * BORDER_INSET,
			bounds.height - 2 * BORDER_INSET);
	}
}
