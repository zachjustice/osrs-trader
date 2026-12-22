package com.qualityflippingalgorithm;

import javax.annotation.Nullable;
import net.runelite.api.Client;
import net.runelite.api.widgets.Widget;

/** Shared client-thread reads for the pre-placement screen. */
public final class OfferSetup
{
	private OfferSetup()
	{
	}

	@Nullable
	public static Widget visible(Client client)
	{
		Widget setup = client.getWidget(465, 26);
		return setup == null || setup.isHidden() ? null : setup;
	}

	public static boolean hasOfferType(Widget setup)
	{
		Widget type = setup.getChild(20);
		String label = type == null ? null : type.getText();
		return "Buy offer".equals(label) || "Sell offer".equals(label);
	}

	public static int item(Client client)
	{
		return client.getVarpValue(1151);
	}
}
