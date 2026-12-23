package com.flippingutilities.ui.widgets;

import java.awt.Graphics2D;
import net.runelite.client.ui.overlay.Overlay;
import net.runelite.client.ui.overlay.OverlayLayer;

/** Offline stand-in with the upstream class name and drawing layer. */
public final class OfferGraphChartOverlay extends Overlay
{
	public OfferGraphChartOverlay()
	{
		setLayer(OverlayLayer.ABOVE_WIDGETS);
	}

	@Override
	public java.awt.Dimension render(Graphics2D graphics)
	{
		graphics.setColor(java.awt.Color.RED);
		graphics.fillRect(5, 343, 509, 165);
		return null;
	}
}
